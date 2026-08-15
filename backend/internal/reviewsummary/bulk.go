package reviewsummary

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"anigraph/backend/internal/bulkjob"
	"anigraph/backend/internal/gradient"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Bulk-run defaults (mirrors the historical CLI flag defaults).
const (
	DefaultMinReviews  = 3
	DefaultConcurrency = 2
	DefaultSkipNewer   = 60 * 24 * time.Hour
)

// DefaultDailyReserve is the per-model daily-token-budget cushion the bulk
// summarization client leaves untouched (see gradient.NewClientWithReserve).
// The bulk job shares llama3.3-70b's daily bucket with the daily-rabbithole
// run, whose deep-dives lazily summarize reviews via Ensure on the same
// model. Without a reserve the bulk job drains the whole bucket within an
// hour of the UTC-midnight reset, so by the time the daily run fires (16:00
// UTC) its Ensure calls park until the next midnight and blow the run's
// timeout.
//
// 1M tokens covers even a pathological daily run — the agent's 20-tool-call
// hard cap, all spent on uncached deep-dive summaries (~17k tokens each, or
// ~34k with a JSON parse-retry) — with margin, while still leaving 5M/day
// for the bulk job. The pathological case only arises during initial
// backfill when few summaries are cached; in steady state daily's deep-dives
// hit the cache and cost ~0 llama. Override with
// SUMMARIZE_DAILY_RESERVE_TOKENS.
const DefaultDailyReserve = 1_000_000

// DailyReserve returns the bulk client's daily-budget reserve, honoring the
// SUMMARIZE_DAILY_RESERVE_TOKENS env override (a non-negative integer token
// count) and falling back to DefaultDailyReserve.
func DailyReserve() int {
	if v := strings.TrimSpace(os.Getenv("SUMMARIZE_DAILY_RESERVE_TOKENS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return DefaultDailyReserve
}

// BulkOptions controls a catalog-wide summarization run. Zero values
// fall back to the Default* constants where it makes sense.
type BulkOptions struct {
	AnimeID     int           // summarize only this anime_id (0 = all candidates)
	Limit       int           // stop after N (0 = no limit)
	Force       bool          // ignore SkipNewer
	SkipNewer   time.Duration // skip rows fresher than this (0 = DefaultSkipNewer)
	MinReviews  int           // require >= N reviews (0 = DefaultMinReviews)
	PerQuartile int           // longest N reviews per score quartile (0 = DefaultPerQuartile)
	Concurrency int           // parallel Gradient requests (0 = DefaultConcurrency)
	Model       string        // Gradient model ("" = DefaultModel)
}

func (o BulkOptions) withDefaults() BulkOptions {
	if o.SkipNewer == 0 {
		o.SkipNewer = DefaultSkipNewer
	}
	if o.MinReviews == 0 {
		o.MinReviews = DefaultMinReviews
	}
	if o.PerQuartile == 0 {
		o.PerQuartile = DefaultPerQuartile
	}
	if o.Concurrency < 1 {
		o.Concurrency = DefaultConcurrency
	}
	if o.Model == "" {
		o.Model = DefaultModel
	}
	return o
}

// Bulk progress/result bookkeeping is shared with synopsis; the canonical
// types live in internal/bulkjob. Aliased here so existing callers
// (cmd/summarize-reviews, the admin endpoint) keep referring to
// reviewsummary.BulkResult / reviewsummary.Progress unchanged.
type (
	BulkResult       = bulkjob.Result
	Progress         = bulkjob.Progress
	ProgressSnapshot = bulkjob.Snapshot
)

// PickCandidates returns the anime IDs to summarize, honoring the
// AnimeID / Limit / Force / SkipNewer / MinReviews options.
func PickCandidates(ctx context.Context, pool *pgxpool.Pool, opts BulkOptions) ([]int, error) {
	opts = opts.withDefaults()
	if opts.AnimeID > 0 {
		return []int{opts.AnimeID}, nil
	}
	q := `
		SELECT a.id
		FROM anime a
		JOIN (
			SELECT anime_id, COUNT(*) AS n
			FROM anime_review
			WHERE COALESCE(review_text, '') <> ''
			GROUP BY anime_id
			HAVING COUNT(*) >= $1
		) r ON r.anime_id = a.id
		LEFT JOIN anime_review_summary s ON s.anime_id = a.id`
	args := []any{opts.MinReviews}
	if !opts.Force {
		q += ` WHERE s.anime_id IS NULL OR s.generated_at < NOW() - $2::interval`
		args = append(args, fmt.Sprintf("%d seconds", int(opts.SkipNewer.Seconds())))
	}
	q += ` ORDER BY a.popularity DESC NULLS LAST, a.id`
	if opts.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", opts.Limit)
	}
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RunBulk picks candidates and summarizes them in parallel, upserting
// each result. Honors ctx cancellation (stops launching new work).
// Used by both cmd/summarize-reviews and the admin HTTP endpoint.
func RunBulk(ctx context.Context, pool *pgxpool.Pool, gc *gradient.Client, opts BulkOptions, logger *slog.Logger, prog *Progress) (BulkResult, error) {
	opts = opts.withDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("job", "summarize-reviews")
	if prog == nil {
		prog = &Progress{}
	}

	ids, err := PickCandidates(ctx, pool, opts)
	if err != nil {
		return BulkResult{}, fmt.Errorf("pick candidates: %w", err)
	}
	logger.Info("starting summarization", "candidates", len(ids), "model", opts.Model, "concurrency", opts.Concurrency)

	t0 := time.Now()
	sem := make(chan struct{}, opts.Concurrency)
	var wg sync.WaitGroup

	// Periodic window summary: every 5 minutes, log throughput and
	// rate-limit pressure since the previous tick. Gives an at-a-glance
	// "is the run healthy or throttled" signal without grepping
	// per-call logs.
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		var prev ProgressSnapshot
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				cur := prog.Snapshot()
				dOK := cur.OK - prev.OK
				logger.Info("window summary",
					"window", "5m",
					"ok", dOK,
					"failed", cur.Failed-prev.Failed,
					"rate_limited", cur.RateLimited-prev.RateLimited,
					"total_done", cur.OK+cur.Failed,
					"ok_per_min", float64(dOK)/5.0,
				)
				prev = cur
			}
		}
	}()

loop:
	for _, animeID := range ids {
		select {
		case <-ctx.Done():
			logger.Info("interrupted; stopping")
			break loop
		default:
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(id int) {
			defer wg.Done()
			defer func() { <-sem }()
			animeLog := logger.With("anime_id", id)
			sum, n, err := Summarize(ctx, pool, gc, id, opts.Model, opts.PerQuartile, animeLog)
			if err != nil {
				var rl *retry.RateLimitError
				rateLimited := errors.As(err, &rl)
				prog.RecordFail(rateLimited)
				if err != ErrNoReviews {
					animeLog.Warn("anime failed", "error", err, "rate_limited", rateLimited)
				}
				return
			}
			if err := Upsert(ctx, pool, id, sum, opts.Model, n); err != nil {
				prog.RecordFail(false)
				animeLog.Warn("upsert failed", "error", err)
				return
			}
			prog.RecordOK()
			snap := prog.Snapshot()
			if total := snap.OK + snap.Failed; total%25 == 0 {
				logger.Info("progress", "done", total, "ok", snap.OK, "failed", snap.Failed, "rate_limited", snap.RateLimited, "elapsed", time.Since(t0).Round(time.Second))
			}
		}(animeID)
	}
	wg.Wait()
	close(stop)

	elapsed := time.Since(t0)
	final := prog.Snapshot()
	logger.Info("done", "ok", final.OK, "failed", final.Failed, "rate_limited", final.RateLimited, "elapsed", elapsed.Round(time.Second))
	return BulkResult{
		Candidates:  len(ids),
		OK:          final.OK,
		Failed:      final.Failed,
		RateLimited: final.RateLimited,
		Elapsed:     elapsed,
		ElapsedMS:   elapsed.Milliseconds(),
	}, nil
}
