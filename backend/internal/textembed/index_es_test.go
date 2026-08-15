package textembed

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestIndexToES_DB verifies the ES side end-to-end against the live local
// stack: it inserts synthetic vectors for real anime, runs IndexToES (which
// adds the mapping field and bulk-updates the docs), then issues a kNN query
// and asserts the nearest doc is the expected one. Gated on both:
//
//	TEXTEMBED_TEST_DB='postgres://anigraph:anigraph@localhost:5432/anigraph' \
//	TEXTEMBED_TEST_ES='http://localhost:9200' \
//	  go test ./internal/textembed/ -run TestIndexToES_DB -v
func TestIndexToES_DB(t *testing.T) {
	dsn := os.Getenv("TEXTEMBED_TEST_DB")
	esURL := os.Getenv("TEXTEMBED_TEST_ES")
	if dsn == "" || esURL == "" {
		t.Skip("set TEXTEMBED_TEST_DB and TEXTEMBED_TEST_ES to run the ES index test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pg connect: %v", err)
	}
	t.Cleanup(pool.Close)
	es, err := elasticsearch.NewClient(elasticsearch.Config{Addresses: []string{esURL}})
	if err != nil {
		t.Fatalf("es connect: %v", err)
	}

	// Use anime that are known to be in the ES "anime" index (its _id is the
	// anilist_id). 1/5/6 = Cowboy Bebop / the movie / Trigun.
	anilistIDs := []int{1, 5, 6}
	idMap := map[int]int{} // anilist_id -> anime.id
	rows, err := pool.Query(ctx, `SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`, anilistIDs)
	if err != nil {
		t.Fatalf("map ids: %v", err)
	}
	for rows.Next() {
		var al, id int
		if err := rows.Scan(&al, &id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		idMap[al] = id
	}
	rows.Close()
	if len(idMap) != len(anilistIDs) {
		t.Fatalf("expected %d anime in DB, got %d", len(anilistIDs), len(idMap))
	}

	// Give each anime a distinct (near one-hot) unit vector, so a kNN query
	// with one anime's own vector must return that anime first.
	mustExec(t, pool, "DELETE FROM anime_text_embedding WHERE anime_id = ANY($1)", values(idMap))
	t.Cleanup(func() { mustExec(t, pool, "DELETE FROM anime_text_embedding WHERE anime_id = ANY($1)", values(idMap)) })
	vecOf := map[int][]float32{}
	pos := 0
	for _, al := range anilistIDs {
		v := make([]float32, DefaultDims)
		v[pos] = 1
		pos++
		vecOf[al] = v
		mustExec(t, pool, `INSERT INTO anime_text_embedding (anime_id, embedding, dims, model, content_hash)
			VALUES ($1,$2,$3,'test',0)`, idMap[al], v, DefaultDims)
	}

	res, err := IndexToES(ctx, pool, es, 10)
	if err != nil {
		t.Fatalf("IndexToES: %v", err)
	}
	if res.OK < len(anilistIDs) {
		t.Fatalf("IndexToES OK=%d failed=%d, want >= %d updated", res.OK, res.Failed, len(anilistIDs))
	}

	// Make the updates searchable.
	refresh, err := es.Indices.Refresh(es.Indices.Refresh.WithIndex(ESIndexName))
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	_ = refresh.Body.Close()

	// kNN with anime 1's own vector must rank anime 1 (anilist _id "1") first.
	target := anilistIDs[0]
	body, _ := json.Marshal(map[string]any{
		"knn":  map[string]any{"field": "text_embedding", "query_vector": vecOf[target], "k": 3, "num_candidates": 50},
		"size": 3,
	})
	sr, err := es.Search(es.Search.WithIndex(ESIndexName), es.Search.WithBody(bytes.NewReader(body)))
	if err != nil {
		t.Fatalf("knn search: %v", err)
	}
	defer func() { _ = sr.Body.Close() }()
	var parsed struct {
		Hits struct {
			Hits []struct {
				ID string `json:"_id"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(sr.Body).Decode(&parsed); err != nil {
		t.Fatalf("decode knn: %v", err)
	}
	if len(parsed.Hits.Hits) == 0 {
		t.Fatalf("kNN returned no hits")
	}
	if got := parsed.Hits.Hits[0].ID; got != strconv.Itoa(target) {
		t.Fatalf("nearest doc _id = %q, want %q", got, strconv.Itoa(target))
	}
	t.Logf("kNN nearest = anilist_id %s (correct); IndexToES OK=%d", parsed.Hits.Hits[0].ID, res.OK)
}

func values(m map[int]int) []int {
	out := make([]int, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
