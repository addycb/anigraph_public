// Bulk job that walks every anime with reviews and writes a synthesized
// review summary to anime_review_summary. The core summarization logic
// lives in internal/reviewsummary; this binary is just flag parsing and
// a call to reviewsummary.RunBulk. The same RunBulk powers the admin
// HTTP endpoint (POST /api/admin/summarize-reviews).
//
// Usage:
//
//	summarize-reviews                              # full catalog, default flags
//	summarize-reviews --limit 100                  # smoke run
//	summarize-reviews --anime-id 12345 --force     # one specific anime
//	summarize-reviews --concurrency 4              # parallel; default 2
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"anigraph/backend/internal/db"
	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/reviewsummary"
)

func main() {
	var (
		limitFlag       = flag.Int("limit", 0, "stop after summarizing N anime (0 = all)")
		animeIDFlag     = flag.Int("anime-id", 0, "summarize only this anime_id")
		forceFlag       = flag.Bool("force", false, "ignore --skip-if-newer-than")
		skipNewerFlag   = flag.Duration("skip-if-newer-than", reviewsummary.DefaultSkipNewer, "skip anime whose summary is fresher than this")
		minReviewsFlag  = flag.Int("min-reviews", reviewsummary.DefaultMinReviews, "require at least N reviews to summarize")
		perQuartileFlag = flag.Int("reviews-per-quartile", reviewsummary.DefaultPerQuartile, "longest N reviews per score quartile; total cap = 4 × this")
		concurrencyFlag = flag.Int("concurrency", reviewsummary.DefaultConcurrency, "parallel Gradient requests")
		modelFlag       = flag.String("model", reviewsummary.DefaultModel, "Gradient model UUID")
	)
	flag.Parse()

	logger := slog.Default()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPostgresPool(ctx)
	if err != nil {
		logger.Error("postgres connect", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	// Reserve a daily-budget cushion on the shared llama3.3-70b bucket so
	// this bulk job doesn't starve the daily-rabbithole run's on-demand
	// review summaries. See reviewsummary.DailyReserve.
	gc := gradient.NewClientWithReserve(reviewsummary.DailyReserve())
	if !gc.Configured() {
		logger.Error("DO_GRADIENT_KEY not set")
		os.Exit(1)
	}

	res, err := reviewsummary.RunBulk(ctx, pool, gc, reviewsummary.BulkOptions{
		AnimeID:     *animeIDFlag,
		Limit:       *limitFlag,
		Force:       *forceFlag,
		SkipNewer:   *skipNewerFlag,
		MinReviews:  *minReviewsFlag,
		PerQuartile: *perQuartileFlag,
		Concurrency: *concurrencyFlag,
		Model:       *modelFlag,
	}, logger, nil)
	if err != nil {
		logger.Error("bulk run", "error", err)
		os.Exit(1)
	}
	if res.Failed > 0 {
		os.Exit(2)
	}
}
