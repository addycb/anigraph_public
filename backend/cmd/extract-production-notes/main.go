// Bulk job that walks every anime with non-empty
// wikipedia_production_html and writes a clean prose extract to
// anime_production_notes.
//
// Usage:
//
//	extract-production-notes                       # full catalog
//	extract-production-notes --limit 50            # smoke
//	extract-production-notes --anime-id 123 --force
//	extract-production-notes --skip-if-newer-than 720h   # 30d default
//
// No LLM, no Gradient — pure HTML parsing. Fast enough that the full
// catalog runs in minutes; no concurrency tuning required.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"anigraph/backend/internal/db"
	"anigraph/backend/internal/htmlextract"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	var (
		limitFlag     = flag.Int("limit", 0, "stop after N anime (0 = all)")
		animeIDFlag   = flag.Int("anime-id", 0, "extract just this anime_id")
		forceFlag     = flag.Bool("force", false, "ignore --skip-if-newer-than")
		skipNewerFlag = flag.Duration("skip-if-newer-than", 30*24*time.Hour, "skip if existing extract is fresher than this")
		minLenFlag    = flag.Int("min-html-len", 500, "skip anime whose source HTML is shorter than this (likely a stub)")
	)
	flag.Parse()

	logger := slog.Default().With("job", "extract-production-notes")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPostgresPool(ctx)
	if err != nil {
		logger.Error("postgres connect", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	ids, err := pickCandidates(ctx, pool, *animeIDFlag, *limitFlag, *minLenFlag, *forceFlag, *skipNewerFlag)
	if err != nil {
		logger.Error("pick candidates", "error", err)
		os.Exit(1)
	}
	logger.Info("starting extraction", "candidates", len(ids))

	t0 := time.Now()
	var ok, fail, empty int
loop:
	for i, animeID := range ids {
		select {
		case <-ctx.Done():
			logger.Info("interrupted; stopping")
			break loop
		default:
		}
		n, isEmpty, err := extractOne(ctx, pool, animeID)
		if err != nil {
			fail++
			logger.Warn("anime failed", "anime_id", animeID, "error", err)
			continue
		}
		if isEmpty {
			empty++
		} else {
			ok++
		}
		_ = n
		if (i+1)%500 == 0 {
			logger.Info("progress",
				"done", i+1, "ok", ok, "empty", empty, "failed", fail,
				"elapsed", time.Since(t0).Round(time.Second))
		}
	}

	logger.Info("done",
		"ok", ok, "empty", empty, "failed", fail,
		"elapsed", time.Since(t0).Round(time.Second))
	if fail > 0 {
		os.Exit(2)
	}
}

// pickCandidates returns anime IDs that need (re)extraction.
func pickCandidates(ctx context.Context, pool *pgxpool.Pool, oneID, limit, minLen int, force bool, skipNewer time.Duration) ([]int, error) {
	if oneID > 0 {
		return []int{oneID}, nil
	}
	q := `
		SELECT a.id
		FROM anime a
		LEFT JOIN anime_production_notes n ON n.anime_id = a.id
		WHERE a.wikipedia_production_html IS NOT NULL
		  AND LENGTH(a.wikipedia_production_html) >= $1`
	args := []any{minLen}
	if !force {
		q += ` AND (n.anime_id IS NULL OR n.extracted_at < NOW() - $2::interval)`
		args = append(args, fmt.Sprintf("%d seconds", int(skipNewer.Seconds())))
	}
	q += ` ORDER BY a.popularity DESC NULLS LAST, a.id`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// extractOne reads one row, parses, upserts. Returns the byte length
// of clean text and whether the extraction produced empty output
// (e.g., HTML was all nav/refs).
func extractOne(ctx context.Context, pool *pgxpool.Pool, animeID int) (n int, empty bool, err error) {
	var src string
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(wikipedia_production_html, '') FROM anime WHERE id = $1
	`, animeID).Scan(&src); err != nil {
		return 0, false, err
	}
	if src == "" {
		// Should be filtered by pickCandidates, but be defensive.
		return 0, true, nil
	}

	res := htmlextract.Wikipedia(src)
	if res.Text == "" {
		// We still persist a row so the resumability check skips it
		// next time. Empty text + n_sections=0 signals "nothing usable".
		_, err := pool.Exec(ctx, `
			INSERT INTO anime_production_notes
				(anime_id, text, n_sections, source_html_length)
			VALUES ($1, '', 0, $2)
			ON CONFLICT (anime_id) DO UPDATE SET
				text = '',
				n_sections = 0,
				source_html_length = EXCLUDED.source_html_length,
				extracted_at = NOW()
		`, animeID, len(src))
		return 0, true, err
	}

	_, err = pool.Exec(ctx, `
		INSERT INTO anime_production_notes
			(anime_id, text, n_sections, source_html_length)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (anime_id) DO UPDATE SET
			text = EXCLUDED.text,
			n_sections = EXCLUDED.n_sections,
			source_html_length = EXCLUDED.source_html_length,
			extracted_at = NOW()
	`, animeID, res.Text, res.NSections, len(src))
	return len(res.Text), false, err
}
