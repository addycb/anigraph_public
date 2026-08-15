package textembed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ESIndexName is the Elasticsearch index the vibes vectors are written into
// — the same index the search API queries.
const ESIndexName = "anime"

// IndexToES copies the dense vectors from anime_text_embedding into the ES
// anime index (field text_embedding) so the search API can run kNN. It
// streams rows in batches (bounded memory) and is idempotent — safe to
// re-run after every backfill. Docs are updated by anilist_id (the anime
// index's _id); an anime missing from the index is counted as a failure and
// skipped (it isn't searchable anyway). Respects ctx between batches.
func IndexToES(ctx context.Context, pool *pgxpool.Pool, es *elasticsearch.Client, batchSize int) (Result, error) {
	if batchSize < 1 {
		batchSize = DefaultBatchSize
	}
	t0 := time.Now()
	var res Result

	dims, err := uniformDims(ctx, pool)
	if err != nil {
		return finalize(&res, t0), err
	}
	if dims == 0 {
		return finalize(&res, t0), nil // nothing embedded yet
	}
	if err := ensureESMapping(es, dims); err != nil {
		return finalize(&res, t0), fmt.Errorf("ensure mapping: %w", err)
	}

	rows, err := pool.Query(ctx, `
		SELECT a.anilist_id, te.embedding
		FROM anime_text_embedding te
		JOIN anime a ON a.id = te.anime_id
		WHERE a.anilist_id IS NOT NULL
		ORDER BY a.anilist_id`)
	if err != nil {
		return finalize(&res, t0), err
	}
	defer rows.Close()

	type pair struct {
		id  int
		vec []float32
	}
	batch := make([]pair, 0, batchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		var buf bytes.Buffer
		for _, p := range batch {
			meta, _ := json.Marshal(map[string]any{"update": map[string]any{"_index": ESIndexName, "_id": strconv.Itoa(p.id)}})
			doc, _ := json.Marshal(map[string]any{"doc": map[string]any{"text_embedding": p.vec}})
			buf.Write(meta)
			buf.WriteByte('\n')
			buf.Write(doc)
			buf.WriteByte('\n')
		}
		bulkRes, err := es.Bulk(strings.NewReader(buf.String()), es.Bulk.WithContext(context.WithoutCancel(ctx)))
		if err != nil {
			res.Failed += len(batch)
			return err
		}
		defer func() { _ = bulkRes.Body.Close() }()
		var parsed struct {
			Items []struct {
				Update struct {
					Status int             `json:"status"`
					Error  json.RawMessage `json:"error"`
				} `json:"update"`
			} `json:"items"`
		}
		if err := json.NewDecoder(bulkRes.Body).Decode(&parsed); err != nil {
			res.Failed += len(batch)
			return err
		}
		for _, it := range parsed.Items {
			if it.Update.Error != nil || it.Update.Status >= 300 {
				res.Failed++
			} else {
				res.OK++
			}
		}
		return nil
	}

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return finalize(&res, t0), err
		}
		var p pair
		if err := rows.Scan(&p.id, &p.vec); err != nil {
			return finalize(&res, t0), err
		}
		res.Candidates++
		batch = append(batch, p)
		if len(batch) >= batchSize {
			if err := flush(); err != nil {
				logger.Error("bulk index batch failed", "error", err)
			}
			batch = batch[:0]
		}
	}
	if err := rows.Err(); err != nil {
		return finalize(&res, t0), err
	}
	if err := flush(); err != nil {
		logger.Error("bulk index final batch failed", "error", err)
	}
	return finalize(&res, t0), nil
}

// uniformDims returns the single embedding dimensionality stored in
// anime_text_embedding, 0 when the table is empty, or an error if rows were
// written with more than one dimensionality (kNN needs one fixed size — the
// fix is to re-embed everything at one model/dims).
func uniformDims(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var distinct, maxDims int
	if err := pool.QueryRow(ctx,
		`SELECT count(DISTINCT dims), COALESCE(max(dims), 0) FROM anime_text_embedding`).
		Scan(&distinct, &maxDims); err != nil {
		return 0, err
	}
	if distinct > 1 {
		return 0, fmt.Errorf("anime_text_embedding has %d distinct dims; re-embed at a single model/dims before indexing", distinct)
	}
	return maxDims, nil
}

// ensureESMapping adds the text_embedding dense_vector field to the anime
// index if absent. Idempotent: PUT mapping with the same definition is a
// no-op; a conflicting dims is rejected by ES (which is what we want).
func ensureESMapping(es *elasticsearch.Client, dims int) error {
	body, _ := json.Marshal(map[string]any{"properties": map[string]any{
		"text_embedding": map[string]any{"type": "dense_vector", "dims": dims, "index": true, "similarity": "cosine"},
	}})
	res, err := es.Indices.PutMapping([]string{ESIndexName}, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.IsError() {
		return fmt.Errorf("%s", res.String())
	}
	return nil
}
