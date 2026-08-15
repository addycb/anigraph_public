package main

// Bulk-import CF model embeddings from CSV files into Postgres.
//
// Reads the CSV output from the Python training pipeline and loads into:
//   - cf_user_index, cf_item_index
//   - cf_user_embedding, cf_item_embedding
//   - cf_cluster_recommendation
//
// Usage:
//
//	cd backend && DATABASE_URL=postgres://anigraph:pass@localhost:5432/anigraph \
//	  CF_OUTPUT_DIR=../pipeline/recsys/output \
//	  go run ./cmd/import-cf-embeddings

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type modelFiles struct {
	userEmbeddings string
	itemEmbeddings string
	clusterRecs    string
	itemRecs       string
}

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is required")
		os.Exit(1)
	}
	outputDir := os.Getenv("CF_OUTPUT_DIR")
	if outputDir == "" {
		outputDir = os.Getenv("ULTRAGCN_OUTPUT_DIR") // backward compat
	}
	if outputDir == "" {
		outputDir = "output"
	}
	cfModel := os.Getenv("CF_MODEL")
	if cfModel == "" {
		cfModel = "auto"
	}
	selectedModel, paths, err := resolveModelFiles(outputDir, cfModel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve model files: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "CF model: %s\n", selectedModel)
	fmt.Fprintf(os.Stderr, "  user embeddings: %s\n", displayPath(paths.userEmbeddings))
	fmt.Fprintf(os.Stderr, "  item embeddings: %s\n", paths.itemEmbeddings)
	fmt.Fprintf(os.Stderr, "  cluster recs: %s\n", paths.clusterRecs)
	fmt.Fprintf(os.Stderr, "  item recs: %s\n", displayPath(paths.itemRecs))

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	// Get next model version
	var modelVersion int
	err = pool.QueryRow(ctx, `SELECT COALESCE(MAX(model_version), 0) + 1 FROM cf_item_embedding`).Scan(&modelVersion)
	if err != nil {
		fmt.Fprintf(os.Stderr, "query model_version: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "Model version: %d\n", modelVersion)

	tx, err := pool.Begin(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "begin tx: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			fmt.Fprintf(os.Stderr, "rollback tx: %v\n", rollbackErr)
		}
	}()

	// Clear old data
	for _, table := range []string{
		"cf_cluster_recommendation",
		"cf_item_recommendation",
		"cf_item_embedding",
		"cf_user_embedding",
		"cf_item_index",
		"cf_user_index",
	} {
		if _, err := tx.Exec(ctx, "DELETE FROM "+table); err != nil {
			fmt.Fprintf(os.Stderr, "delete %s: %v\n", table, err)
			os.Exit(1)
		}
	}

	// Import user index
	n, err := importUserIndex(ctx, tx, outputDir+"/user_index.csv")
	if err != nil {
		fmt.Fprintf(os.Stderr, "import user_index: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "cf_user_index: %d rows\n", n)

	// Import item index
	n, err = importItemIndex(ctx, tx, outputDir+"/item_index.csv")
	if err != nil {
		fmt.Fprintf(os.Stderr, "import item_index: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "cf_item_index: %d rows\n", n)

	// Import user embeddings when present. Item-only models can still be served
	// through list/favorites fold-in using cf_item_embedding.
	if paths.userEmbeddings != "" {
		n, err = importUserEmbeddings(ctx, tx, paths.userEmbeddings, modelVersion)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import user_embeddings: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "cf_user_embedding: %d rows\n", n)
	} else {
		fmt.Fprintln(os.Stderr, "cf_user_embedding: skipped (no user embeddings file found)")
	}

	// Import item embeddings
	n, err = importItemEmbeddings(ctx, tx, paths.itemEmbeddings, modelVersion)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import item_embeddings: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "cf_item_embedding: %d rows\n", n)

	// Import cluster recommendations
	n, err = importClusterRecs(ctx, tx, paths.clusterRecs, modelVersion)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import cluster_recommendations: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "cf_cluster_recommendation: %d rows\n", n)

	if paths.itemRecs != "" {
		n, err = importItemRecs(ctx, tx, paths.itemRecs, modelVersion)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import item_recommendations: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "cf_item_recommendation: %d rows\n", n)
	} else {
		fmt.Fprintln(os.Stderr, "cf_item_recommendation: skipped (no item recommendations file found)")
	}

	if err := tx.Commit(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "commit: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "Import complete.")

	// Enqueue cf_fold_in jobs for linked users who no longer have an embedding
	// (provisional embeddings were wiped by the import, trained embeddings only
	// exist for users in the training set).
	tag, err := pool.Exec(ctx, `
		INSERT INTO user_refresh_job (job_type, user_id, scope_key, generation, status, requested_at)
		SELECT 'cf_fold_in', ual.user_id, '', 1, 'pending', CURRENT_TIMESTAMP
		FROM user_anilist_link ual
		WHERE NOT EXISTS (
			SELECT 1 FROM cf_user_embedding ce
			WHERE ce.anilist_user_id = ual.anilist_user_id
		)
		ON CONFLICT (job_type, user_id, scope_key) DO UPDATE SET
			generation = user_refresh_job.generation + 1,
			status = 'pending',
			requested_at = CURRENT_TIMESTAMP,
			started_at = NULL,
			completed_at = NULL,
			error = NULL`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: failed to enqueue fold-in jobs: %v\n", err)
	} else {
		fmt.Fprintf(os.Stderr, "Enqueued cf_fold_in for %d linked users missing embeddings.\n", tag.RowsAffected())
	}
}

func resolveModelFiles(outputDir, requestedModel string) (string, modelFiles, error) {
	switch requestedModel {
	case "auto":
		if itemPath, ok := resolvePath(outputDir, "item_embeddings.csv"); ok {
			clusterPath, clusterOK := resolvePath(outputDir, "cluster_recommendations.csv")
			if !clusterOK {
				return "", modelFiles{}, fmt.Errorf("item_embeddings.csv found but cluster_recommendations.csv missing in %s", outputDir)
			}
			userPath, _ := resolvePath(outputDir, "user_embeddings.csv")
			return "default", modelFiles{
				userEmbeddings: userPath,
				itemEmbeddings: itemPath,
				clusterRecs:    clusterPath,
				itemRecs:       "",
			}, nil
		}
		if itemPath, ok := resolvePath(outputDir, "ease_item_embeddings.csv"); ok {
			clusterPath, clusterOK := resolvePath(outputDir, "ease_cluster_recommendations.csv")
			if !clusterOK {
				return "", modelFiles{}, fmt.Errorf("ease_item_embeddings.csv found but ease_cluster_recommendations.csv missing in %s", outputDir)
			}
			userPath, _ := resolvePath(outputDir, "ease_user_embeddings.csv")
			itemRecPath, _ := resolvePath(outputDir, "ease_item_recommendations.csv")
			return "ease", modelFiles{
				userEmbeddings: userPath,
				itemEmbeddings: itemPath,
				clusterRecs:    clusterPath,
				itemRecs:       itemRecPath,
			}, nil
		}
		return "", modelFiles{}, fmt.Errorf("no recognized CF export files found in %s", outputDir)
	case "default", "ultragcn":
		itemPath, err := resolveRequiredPath(outputDir, "item_embeddings.csv")
		if err != nil {
			return "", modelFiles{}, err
		}
		clusterPath, err := resolveRequiredPath(outputDir, "cluster_recommendations.csv")
		if err != nil {
			return "", modelFiles{}, err
		}
		userPath, _ := resolveOptionalPath(outputDir, "user_embeddings.csv")
		return "default", modelFiles{
			userEmbeddings: userPath,
			itemEmbeddings: itemPath,
			clusterRecs:    clusterPath,
			itemRecs:       "",
		}, nil
	case "ease":
		itemPath, err := resolveRequiredPath(outputDir, "ease_item_embeddings.csv")
		if err != nil {
			return "", modelFiles{}, err
		}
		clusterPath, err := resolveRequiredPath(outputDir, "ease_cluster_recommendations.csv")
		if err != nil {
			return "", modelFiles{}, err
		}
		userPath, _ := resolveOptionalPath(outputDir, "ease_user_embeddings.csv")
		itemRecPath, _ := resolveOptionalPath(outputDir, "ease_item_recommendations.csv")
		return "ease", modelFiles{
			userEmbeddings: userPath,
			itemEmbeddings: itemPath,
			clusterRecs:    clusterPath,
			itemRecs:       itemRecPath,
		}, nil
	default:
		itemPath, err := resolveRequiredPath(outputDir, requestedModel+"_item_embeddings.csv")
		if err != nil {
			return "", modelFiles{}, fmt.Errorf("unsupported CF_MODEL %q: %w", requestedModel, err)
		}
		clusterPath, err := resolveRequiredPath(outputDir, requestedModel+"_cluster_recommendations.csv")
		if err != nil {
			return "", modelFiles{}, fmt.Errorf("unsupported CF_MODEL %q: %w", requestedModel, err)
		}
		userPath, _ := resolveOptionalPath(outputDir, requestedModel+"_user_embeddings.csv")
		itemRecPath, _ := resolveOptionalPath(outputDir, requestedModel+"_item_recommendations.csv")
		return requestedModel, modelFiles{
			userEmbeddings: userPath,
			itemEmbeddings: itemPath,
			clusterRecs:    clusterPath,
			itemRecs:       itemRecPath,
		}, nil
	}
}

func displayPath(path string) string {
	if path == "" {
		return "(none)"
	}
	return path
}

func resolveRequiredPath(outputDir string, candidates ...string) (string, error) {
	if path, ok := resolvePath(outputDir, candidates...); ok {
		return path, nil
	}
	return "", fmt.Errorf("none of %v found in %s", candidates, outputDir)
}

func resolveOptionalPath(outputDir string, candidates ...string) (string, bool) {
	return resolvePath(outputDir, candidates...)
}

func resolvePath(outputDir string, candidates ...string) (string, bool) {
	for _, name := range candidates {
		path := filepath.Join(outputDir, name)
		if _, err := os.Stat(path); err == nil {
			return path, true
		}
	}
	return "", false
}

func openCSV(path string) (*csv.Reader, *os.File, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, nil, err
	}
	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		if closeErr := f.Close(); closeErr != nil {
			return nil, nil, nil, fmt.Errorf("read header: %w; close file: %v", err, closeErr)
		}
		return nil, nil, nil, err
	}
	return r, f, header, nil
}

func closeFile(f *os.File, retErr *error) {
	if f == nil {
		return
	}
	if closeErr := f.Close(); closeErr != nil && *retErr == nil {
		*retErr = closeErr
	}
}

func importUserIndex(ctx context.Context, tx pgx.Tx, path string) (n int64, err error) {
	r, f, _, err := openCSV(path)
	if err != nil {
		return 0, err
	}
	defer closeFile(f, &err)

	var rows [][]any
	for lineNum := 2; ; lineNum++ { // line 1 is header (already skipped)
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		uid, err := strconv.Atoi(record[0])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anilist_user_id %q: %w", path, lineNum, record[0], err)
		}
		idx, err := strconv.Atoi(record[1])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse train_idx %q: %w", path, lineNum, record[1], err)
		}
		rows = append(rows, []any{uid, idx})
	}

	n, err = tx.CopyFrom(ctx,
		pgx.Identifier{"cf_user_index"},
		[]string{"anilist_user_id", "train_idx"},
		pgx.CopyFromRows(rows),
	)
	return n, err
}

func importItemIndex(ctx context.Context, tx pgx.Tx, path string) (n int64, err error) {
	r, f, _, err := openCSV(path)
	if err != nil {
		return 0, err
	}
	defer closeFile(f, &err)

	var rows [][]any
	for lineNum := 2; ; lineNum++ {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		mediaID, err := strconv.Atoi(record[0])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anilist_media_id %q: %w", path, lineNum, record[0], err)
		}
		animeID, err := strconv.Atoi(record[1])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anime_id %q: %w", path, lineNum, record[1], err)
		}
		idx, err := strconv.Atoi(record[2])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse train_idx %q: %w", path, lineNum, record[2], err)
		}
		rows = append(rows, []any{mediaID, animeID, idx})
	}

	n, err = tx.CopyFrom(ctx,
		pgx.Identifier{"cf_item_index"},
		[]string{"anilist_media_id", "anime_id", "train_idx"},
		pgx.CopyFromRows(rows),
	)
	return n, err
}

func importUserEmbeddings(ctx context.Context, tx pgx.Tx, path string, modelVersion int) (n int64, err error) {
	r, f, header, err := openCSV(path)
	if err != nil {
		return 0, err
	}
	defer closeFile(f, &err)
	embeddingDim := len(header) - 1
	if embeddingDim <= 0 {
		return 0, fmt.Errorf("%s: expected at least one embedding column, got header %v", path, header)
	}

	var rows [][]any
	for lineNum := 2; ; lineNum++ {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		uid, err := strconv.Atoi(record[0])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anilist_user_id %q: %w", path, lineNum, record[0], err)
		}
		if len(record) != len(header) {
			return 0, fmt.Errorf("%s:%d: expected %d columns, got %d", path, lineNum, len(header), len(record))
		}
		emb := make([]float32, embeddingDim)
		for i := 0; i < embeddingDim; i++ {
			v, err := strconv.ParseFloat(record[1+i], 32)
			if err != nil {
				return 0, fmt.Errorf("%s:%d: parse d%d %q: %w", path, lineNum, i, record[1+i], err)
			}
			emb[i] = float32(v)
		}
		rows = append(rows, []any{uid, emb, modelVersion})
	}

	n, err = tx.CopyFrom(ctx,
		pgx.Identifier{"cf_user_embedding"},
		[]string{"anilist_user_id", "embedding", "model_version"},
		pgx.CopyFromRows(rows),
	)
	return n, err
}

func importItemEmbeddings(ctx context.Context, tx pgx.Tx, path string, modelVersion int) (n int64, err error) {
	r, f, header, err := openCSV(path)
	if err != nil {
		return 0, err
	}
	defer closeFile(f, &err)
	embeddingDim := len(header) - 2
	if embeddingDim <= 0 {
		return 0, fmt.Errorf("%s: expected at least one embedding column, got header %v", path, header)
	}

	var rows [][]any
	for lineNum := 2; ; lineNum++ {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		if len(record) != len(header) {
			return 0, fmt.Errorf("%s:%d: expected %d columns, got %d", path, lineNum, len(header), len(record))
		}
		animeID, err := strconv.Atoi(record[0])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anime_id %q: %w", path, lineNum, record[0], err)
		}
		clusterID, err := strconv.Atoi(record[1])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse cluster_id %q: %w", path, lineNum, record[1], err)
		}
		emb := make([]float32, embeddingDim)
		for i := 0; i < embeddingDim; i++ {
			v, err := strconv.ParseFloat(record[2+i], 32)
			if err != nil {
				return 0, fmt.Errorf("%s:%d: parse d%d %q: %w", path, lineNum, i, record[2+i], err)
			}
			emb[i] = float32(v)
		}
		rows = append(rows, []any{animeID, emb, clusterID, modelVersion})
	}

	n, err = tx.CopyFrom(ctx,
		pgx.Identifier{"cf_item_embedding"},
		[]string{"anime_id", "embedding", "cluster_id", "model_version"},
		pgx.CopyFromRows(rows),
	)
	return n, err
}

func importClusterRecs(ctx context.Context, tx pgx.Tx, path string, modelVersion int) (n int64, err error) {
	r, f, _, err := openCSV(path)
	if err != nil {
		return 0, err
	}
	defer closeFile(f, &err)

	var rows [][]any
	for lineNum := 2; ; lineNum++ {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		clusterID, err := strconv.Atoi(record[0])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse cluster_id %q: %w", path, lineNum, record[0], err)
		}
		animeID, err := strconv.Atoi(record[1])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anime_id %q: %w", path, lineNum, record[1], err)
		}
		score, err := strconv.ParseFloat(record[2], 32)
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse score %q: %w", path, lineNum, record[2], err)
		}
		rank, err := strconv.Atoi(record[3])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse rank %q: %w", path, lineNum, record[3], err)
		}
		isBridge := len(record) > 4 && record[4] == "true"
		rows = append(rows, []any{clusterID, animeID, float32(score), rank, isBridge, modelVersion})
	}

	n, err = tx.CopyFrom(ctx,
		pgx.Identifier{"cf_cluster_recommendation"},
		[]string{"cluster_id", "anime_id", "score", "rank", "is_bridge", "model_version"},
		pgx.CopyFromRows(rows),
	)
	return n, err
}

func importItemRecs(ctx context.Context, tx pgx.Tx, path string, modelVersion int) (n int64, err error) {
	r, f, _, err := openCSV(path)
	if err != nil {
		return 0, err
	}
	defer closeFile(f, &err)

	var rows [][]any
	for lineNum := 2; ; lineNum++ {
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		animeID, err := strconv.Atoi(record[0])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse anime_id %q: %w", path, lineNum, record[0], err)
		}
		recAnimeID, err := strconv.Atoi(record[1])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse recommended_anime_id %q: %w", path, lineNum, record[1], err)
		}
		score, err := strconv.ParseFloat(record[2], 32)
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse score %q: %w", path, lineNum, record[2], err)
		}
		rank, err := strconv.Atoi(record[3])
		if err != nil {
			return 0, fmt.Errorf("%s:%d: parse rank %q: %w", path, lineNum, record[3], err)
		}
		rows = append(rows, []any{animeID, recAnimeID, float32(score), rank, modelVersion})
	}

	n, err = tx.CopyFrom(ctx,
		pgx.Identifier{"cf_item_recommendation"},
		[]string{"anime_id", "recommended_anime_id", "score", "rank", "model_version"},
		pgx.CopyFromRows(rows),
	)
	return n, err
}
