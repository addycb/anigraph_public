package synopsis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"anigraph/backend/internal/bulkjob"
	"anigraph/backend/internal/gradient"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	DefaultConcurrency = 2
	DefaultSkipNewer   = 60 * 24 * time.Hour
)

// BulkOptions controls a catalog-wide synopsis run. Zero values fall back
// to the Default* constants where it makes sense.
type BulkOptions struct {
	AnimeID     int           // synopsize only this anime_id (0 = all candidates)
	Limit       int           // stop after N (0 = no limit)
	Force       bool          // ignore SkipNewer
	SkipNewer   time.Duration // skip rows fresher than this (0 = DefaultSkipNewer)
	Concurrency int           // parallel Gradient requests (0 = DefaultConcurrency)
	Model       string        // Gradient model ("" = DefaultModel)
}

func (o BulkOptions) withDefaults() BulkOptions {
	if o.SkipNewer == 0 {
		o.SkipNewer = DefaultSkipNewer
	}
	if o.Concurrency < 1 {
		o.Concurrency = DefaultConcurrency
	}
	if o.Model == "" {
		o.Model = DefaultModel
	}
	return o
}

// Bulk progress/result bookkeeping is shared with reviewsummary; the
// canonical types live in internal/bulkjob. Aliased here so existing
// callers (cmd/synopsize, the admin endpoint) keep referring to
// synopsis.BulkResult / synopsis.Progress unchanged.
type (
	BulkResult       = bulkjob.Result
	Progress         = bulkjob.Progress
	ProgressSnapshot = bulkjob.Snapshot
)

// PickCandidates returns the anime IDs to synopsize. We only target anime
// that already have a cached review summary, since the synopsis is most
// valuable when it can draw on reviewer signal; this also keeps the run
// bounded to the curated set rather than the entire catalog.
func PickCandidates(ctx context.Context, pool *pgxpool.Pool, opts BulkOptions) ([]int, error) {
	opts = opts.withDefaults()
	if opts.AnimeID > 0 {
		return []int{opts.AnimeID}, nil
	}
	q := `
		SELECT a.id
		FROM anime a
		JOIN anime_review_summary rs ON rs.anime_id = a.id
		LEFT JOIN anime_synopsis s ON s.anime_id = a.id`
	args := []any{}
	if !opts.Force {
		q += ` WHERE s.anime_id IS NULL OR s.generated_at < NOW() - $1::interval`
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

// RunBulk picks candidates and synopsizes them in parallel, upserting each
// result. Honors ctx cancellation. Shared by cmd/synopsize and the admin
// HTTP endpoint.
func RunBulk(ctx context.Context, pool *pgxpool.Pool, gc *gradient.Client, opts BulkOptions, logger *slog.Logger, prog *Progress) (BulkResult, error) {
	opts = opts.withDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("job", "synopsize")
	if prog == nil {
		prog = &Progress{}
	}

	ids, err := PickCandidates(ctx, pool, opts)
	if err != nil {
		return BulkResult{}, fmt.Errorf("pick candidates: %w", err)
	}
	logger.Info("starting synopsis run", "candidates", len(ids), "model", opts.Model, "concurrency", opts.Concurrency)

	t0 := time.Now()
	sem := make(chan struct{}, opts.Concurrency)
	var wg sync.WaitGroup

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
				logger.Info("window summary", "window", "5m",
					"ok", dOK, "failed", cur.Failed-prev.Failed,
					"rate_limited", cur.RateLimited-prev.RateLimited,
					"total_done", cur.OK+cur.Failed, "ok_per_min", float64(dOK)/5.0)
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
			res, err := Generate(ctx, pool, gc, id, Options{Model: opts.Model})
			if err != nil {
				var rl *retry.RateLimitError
				rateLimited := errors.As(err, &rl)
				prog.RecordFail(rateLimited)
				if !errors.Is(err, ErrNoFacts) {
					animeLog.Warn("anime failed", "error", err, "rate_limited", rateLimited)
				}
				return
			}
			if err := Upsert(ctx, pool, id, res.Synopsis, opts.Model, res.UsedReviews); err != nil {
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
