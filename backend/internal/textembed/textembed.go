// Package textembed builds and persists dense "vibes" embeddings for the
// catalog. Each anime is embedded from a text blob (title + HTML-stripped
// description + genres + tags) via OpenAI text-embedding-3-large; the
// vectors land in anime_text_embedding (Postgres is the source of truth).
//
// The backfill is exposed as an admin endpoint (internal/api/admin/
// textembedadmin). It is:
//   - resumable: rows that already have an embedding are skipped unless
//     Force is set, so a stopped run just picks up where it left off;
//   - gracefully stoppable: it checks ctx between batches and returns the
//     partial result with context.Canceled, committing every completed
//     batch before exiting.
package textembed

import (
	"context"
	"fmt"
	"hash/fnv"
	"html"
	"regexp"
	"strings"
	"time"

	"anigraph/backend/internal/bulkjob"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/openai"

	"github.com/jackc/pgx/v5/pgxpool"
)

var logger = logging.Component("textembed")

const (
	// DefaultDims is text-embedding-3-large's native dimensionality. The
	// catalog (~159k items) fits Elasticsearch's dense_vector kNN at this
	// size; drop to 1536 via Options.Dims (Matryoshka) to halve storage.
	DefaultDims = 3072

	// DefaultBatchSize is how many blobs are sent per OpenAI request. OpenAI
	// allows up to 2048 inputs; smaller batches give finer-grained stop
	// granularity and bound the per-request payload. With ~94 avg tokens/item
	// this is well under the per-request token ceiling.
	DefaultBatchSize = 256

	// DefaultModelVersion tags rows so a later re-embed with a new model can
	// be distinguished from the current generation.
	DefaultModelVersion = 1

	// maxBlobRunes caps each blob below the model's 8191-token input limit.
	// At the ~4 chars/token English ratio, 28k runes ≈ 7k tokens, leaving
	// headroom for token-denser text (some catalog descriptions run hot).
	maxBlobRunes = 28000
)

// Options controls a backfill run. Zero values fall back to the Default*
// constants where it makes sense.
type Options struct {
	Limit        int    // stop after N candidates (0 = no limit)
	Force        bool   // re-embed rows that already have an embedding
	BatchSize    int    // inputs per OpenAI request (0 = DefaultBatchSize)
	Dims         int    // requested embedding dims (0 = DefaultDims)
	Model        string // OpenAI embedding model ("" = openai.DefaultEmbeddingModel)
	ModelVersion int    // stored model_version tag (0 = DefaultModelVersion)
}

func (o Options) withDefaults() Options {
	if o.BatchSize < 1 {
		o.BatchSize = DefaultBatchSize
	}
	if o.Dims < 1 {
		o.Dims = DefaultDims
	}
	if o.Model == "" {
		o.Model = string(openai.DefaultEmbeddingModel)
	}
	if o.ModelVersion < 1 {
		o.ModelVersion = DefaultModelVersion
	}
	return o
}

// Result aliases the shared bulk-job result so the admin endpoint reports
// the same shape as the other catalog jobs.
type Result = bulkjob.Result

// Progress aliases the shared live-counter so the admin status endpoint can
// hold a reference and read Snapshot() mid-run.
type Progress = bulkjob.Progress

// Embedder produces one vector per input string. *openai.Client satisfies
// it; tests inject a stub so the backfill loop can be exercised against a
// real database without making (paid) embedding calls.
type Embedder interface {
	Embed(ctx context.Context, inputs []string, model string, dims int) ([][]float32, error)
}

type candidate struct {
	id   int
	blob string
	hash int64
}

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

// buildBlob assembles the per-anime text blob: title, HTML-stripped
// description, genres, then tags. Returns "" when there is nothing to
// embed (the caller skips such rows).
func buildBlob(title, description string, genres, tags []string) string {
	var b strings.Builder
	if title = strings.TrimSpace(title); title != "" {
		b.WriteString(title)
		b.WriteByte('\n')
	}
	if description != "" {
		clean := html.UnescapeString(htmlTagRe.ReplaceAllString(description, " "))
		if clean = strings.Join(strings.Fields(clean), " "); clean != "" {
			b.WriteString(clean)
			b.WriteByte('\n')
		}
	}
	if len(genres) > 0 {
		b.WriteString(strings.Join(genres, ", "))
		b.WriteByte('\n')
	}
	if len(tags) > 0 {
		b.WriteString(strings.Join(tags, ", "))
	}
	return truncateRunes(strings.TrimSpace(b.String()), maxBlobRunes)
}

// truncateRunes caps s at max runes (not bytes), so multibyte titles never
// split a code point.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func hashBlob(blob string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(blob))
	return int64(h.Sum64()) // wrap to signed for BIGINT storage
}

// RunBackfill embeds every catalog anime that lacks an embedding (or all of
// them when opts.Force) and upserts the vectors into anime_text_embedding.
// It commits after each batch and checks ctx between batches: on
// cancellation it returns the partial Result with context.Canceled, so the
// admin Stop endpoint yields a clean pause that a later run resumes from.
func RunBackfill(ctx context.Context, pool *pgxpool.Pool, emb Embedder, opts Options, prog *Progress) (Result, error) {
	opts = opts.withDefaults()
	if emb == nil {
		return Result{}, fmt.Errorf("nil embedder")
	}

	t0 := time.Now()
	var res Result
	cursor := 0 // id-keyset pagination; advances past the highest id seen

	for {
		if err := ctx.Err(); err != nil {
			return finalize(&res, t0), err
		}
		remaining := opts.BatchSize
		if opts.Limit > 0 {
			if left := opts.Limit - res.Candidates; left <= 0 {
				break
			} else if left < remaining {
				remaining = left
			}
		}

		cands, nextCursor, err := fetchCandidates(ctx, pool, opts.Force, cursor, remaining)
		if err != nil {
			return finalize(&res, t0), fmt.Errorf("fetch candidates: %w", err)
		}
		if len(cands) == 0 {
			break
		}
		cursor = nextCursor
		res.Candidates += len(cands)

		// Empty blobs can't be embedded (OpenAI rejects empty input) and carry
		// no signal, so drop them — counted as candidates but neither ok nor
		// failed.
		batch := cands[:0]
		inputs := make([]string, 0, len(cands))
		for _, c := range cands {
			if c.blob == "" {
				continue
			}
			batch = append(batch, c)
			inputs = append(inputs, c.blob)
		}
		if len(batch) == 0 {
			continue
		}

		vectors, err := emb.Embed(ctx, inputs, opts.Model, opts.Dims)
		if err != nil {
			// Whole-batch failure (e.g. exhausted retries). Record each as a
			// failure and stop if the context was cancelled mid-call; otherwise
			// move on so one bad batch doesn't abort the whole catalog.
			rl := strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "rate")
			for range batch {
				res.Failed++
				if prog != nil {
					prog.RecordFail(rl)
				}
			}
			logger.Error("batch embed failed", "count", len(batch), "error", err)
			if ctx.Err() != nil {
				return finalize(&res, t0), ctx.Err()
			}
			continue
		}

		if err := upsertBatch(ctx, pool, batch, vectors, opts); err != nil {
			return finalize(&res, t0), fmt.Errorf("upsert batch: %w", err)
		}
		res.OK += len(batch)
		if prog != nil {
			for range batch {
				prog.RecordOK()
			}
		}
	}

	return finalize(&res, t0), nil
}

func finalize(res *Result, t0 time.Time) Result {
	res.Elapsed = time.Since(t0)
	res.ElapsedMS = res.Elapsed.Milliseconds()
	return *res
}

// fetchCandidates returns up to limit anime (ids > cursor) needing an
// embedding, with their blobs prebuilt, plus the highest id seen for the
// next page. When force is false, rows already present in
// anime_text_embedding are skipped via the LEFT JOIN.
func fetchCandidates(ctx context.Context, pool *pgxpool.Pool, force bool, cursor, limit int) ([]candidate, int, error) {
	rows, err := pool.Query(ctx, `
		SELECT a.id,
		       COALESCE(a.title_english, a.title_romaji, a.title, ''),
		       COALESCE(a.description, ''),
		       COALESCE(a.genre_names, '{}'),
		       COALESCE(a.tag_names, '{}')
		FROM anime a
		LEFT JOIN anime_text_embedding te ON te.anime_id = a.id
		WHERE a.id > $1 AND ($2 OR te.anime_id IS NULL)
		ORDER BY a.id
		LIMIT $3`, cursor, force, limit)
	if err != nil {
		return nil, cursor, err
	}
	defer rows.Close()

	var out []candidate
	next := cursor
	for rows.Next() {
		var (
			id           int
			title, descr string
			genres, tags []string
		)
		if err := rows.Scan(&id, &title, &descr, &genres, &tags); err != nil {
			return nil, cursor, err
		}
		blob := buildBlob(title, descr, genres, tags)
		out = append(out, candidate{id: id, blob: blob, hash: hashBlob(blob)})
		if id > next {
			next = id
		}
	}
	return out, next, rows.Err()
}

// upsertBatch writes one batch of embeddings in a single transaction so a
// stop mid-flight never leaves a half-written batch. It runs on a
// cancellation-detached context so a stop requested while this batch is
// committing still finishes the write (the loop then observes the cancel
// between batches and exits) — making the Stop endpoint's "the current
// batch will finish and commit" guarantee real.
func upsertBatch(ctx context.Context, pool *pgxpool.Pool, batch []candidate, vectors [][]float32, opts Options) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for i, c := range batch {
		vec := vectors[i]
		if _, err := tx.Exec(ctx, `
			INSERT INTO anime_text_embedding
			       (anime_id, embedding, dims, model, model_version, content_hash, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW())
			ON CONFLICT (anime_id) DO UPDATE SET
			       embedding     = EXCLUDED.embedding,
			       dims          = EXCLUDED.dims,
			       model         = EXCLUDED.model,
			       model_version = EXCLUDED.model_version,
			       content_hash  = EXCLUDED.content_hash,
			       updated_at    = NOW()`,
			c.id, vec, len(vec), opts.Model, opts.ModelVersion, c.hash); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
