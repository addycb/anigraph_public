package main

// Precompute top-20 similar anime by description vector cosine similarity.
//
// Loads all description vectors from description_vector, converts sparse JSONB
// vectors to dense form, computes pairwise cosine similarity, keeps top 20 per
// anime, and writes results into anime_similar_description.
//
// Usage:
//
//	cd backend && DATABASE_URL=postgres://anigraph:pass@localhost:4832/anigraph go run ./cmd/compute-similar-descriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"
)

const topK = 18

type animeVector struct {
	animeID int
	dense   []float64
	norm    float64
}

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is required")
		os.Exit(1)
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	// Load all sparse vectors.
	rows, err := pool.Query(ctx, `
		SELECT a.anilist_id, dv.vector
		FROM description_vector dv
		JOIN anime a ON dv.anime_id = a.id
		WHERE dv.vector IS NOT NULL`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "query: %v\n", err)
		os.Exit(1)
	}
	defer rows.Close()

	type sparseEntry struct {
		anilistID int
		vec       map[string]float64
	}
	var entries []sparseEntry
	termSet := make(map[string]struct{})

	for rows.Next() {
		var anilistID int
		var vecJSON []byte
		if err := rows.Scan(&anilistID, &vecJSON); err != nil {
			fmt.Fprintf(os.Stderr, "scan: %v\n", err)
			continue
		}
		var vec map[string]float64
		if err := json.Unmarshal(vecJSON, &vec); err != nil {
			fmt.Fprintf(os.Stderr, "unmarshal: %v\n", err)
			continue
		}
		entries = append(entries, sparseEntry{anilistID: anilistID, vec: vec})
		for k := range vec {
			termSet[k] = struct{}{}
		}
	}
	rows.Close()

	fmt.Fprintf(os.Stderr, "Loaded %d description vectors with %d unique terms\n", len(entries), len(termSet))
	if len(entries) < 2 {
		fmt.Fprintln(os.Stderr, "Not enough vectors to compute similarities")
		os.Exit(0)
	}

	// Build term index.
	terms := make([]string, 0, len(termSet))
	for t := range termSet {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	termIdx := make(map[string]int, len(terms))
	for i, t := range terms {
		termIdx[t] = i
	}

	// Build dense vectors and precompute norms.
	dims := len(terms)
	items := make([]animeVector, len(entries))
	// Also build anilistID -> anime.id map for inserts.
	anilistToDBID := make(map[int]int, len(entries))

	for i, e := range entries {
		dense := make([]float64, dims)
		for k, v := range e.vec {
			if idx, ok := termIdx[k]; ok {
				dense[idx] = v
			}
		}
		items[i] = animeVector{
			animeID: e.anilistID,
			dense:   dense,
			norm:    vecNorm(dense),
		}
	}

	// Load anilistID -> anime.id mapping.
	idRows, err := pool.Query(ctx, `SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`,
		func() []int {
			ids := make([]int, len(items))
			for i, it := range items {
				ids[i] = it.animeID
			}
			return ids
		}())
	if err != nil {
		fmt.Fprintf(os.Stderr, "query anime ids: %v\n", err)
		os.Exit(1)
	}
	for idRows.Next() {
		var anilistID, dbID int
		_ = idRows.Scan(&anilistID, &dbID)
		anilistToDBID[anilistID] = dbID
	}
	idRows.Close()

	// Clear existing data.
	_, err = pool.Exec(ctx, `TRUNCATE anime_similar_description`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "truncate: %v\n", err)
		os.Exit(1)
	}

	// Compute pairwise similarities and insert top-K.
	type simPair struct {
		anilistID int
		sim       float64
	}

	total := 0
	for i, a := range items {
		if (i+1)%500 == 0 {
			fmt.Fprintf(os.Stderr, "Processing %d/%d...\n", i+1, len(items))
		}

		if a.norm == 0 {
			continue
		}

		sims := make([]simPair, 0, len(items)-1)
		for j, b := range items {
			if i == j || b.norm == 0 {
				continue
			}
			sim := dot(a.dense, b.dense) / (a.norm * b.norm)
			if sim > 0 {
				sims = append(sims, simPair{anilistID: b.animeID, sim: sim})
			}
		}

		sort.Slice(sims, func(x, y int) bool {
			return sims[x].sim > sims[y].sim
		})

		limit := topK
		if len(sims) < limit {
			limit = len(sims)
		}

		srcDBID, ok := anilistToDBID[a.animeID]
		if !ok {
			continue
		}

		for rank, s := range sims[:limit] {
			dstDBID, ok := anilistToDBID[s.anilistID]
			if !ok {
				continue
			}
			_, err := pool.Exec(ctx, `
				INSERT INTO anime_similar_description (anime_id, similar_anime_id, similarity, rank)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (anime_id, similar_anime_id) DO NOTHING`,
				srcDBID, dstDBID, math.Round(s.sim*1000000)/1000000, rank+1)
			if err != nil {
				fmt.Fprintf(os.Stderr, "insert: %v\n", err)
			}
			total++
		}
	}

	fmt.Fprintf(os.Stderr, "Done: inserted %d similarity pairs for %d anime\n", total, len(items))
}

func vecNorm(v []float64) float64 {
	var sum float64
	for _, x := range v {
		sum += x * x
	}
	return math.Sqrt(sum)
}

func dot(a, b []float64) float64 {
	var sum float64
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}
