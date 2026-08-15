// Manual entrypoint for the Daily Rabbit Hole pipeline.
//
//	daily-rabbithole                          # today (UTC), skip if exists
//	daily-rabbithole --date 2026-05-17        # specific date
//	daily-rabbithole --date 2026-05-17 --force  # overwrite
//
// The scheduler invokes internal/daily.RunOnce directly; this binary
// exists for smoke runs, backfills, and CI tests.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"anigraph/backend/internal/daily"
	"anigraph/backend/internal/db"
)

func main() {
	var (
		dateFlag  = flag.String("date", "", "UTC date as YYYY-MM-DD (default: today)")
		forceFlag = flag.Bool("force", false, "overwrite an existing artifact for the date")
	)
	flag.Parse()

	logger := slog.Default()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	opts := daily.Options{Force: *forceFlag}
	if *dateFlag != "" {
		t, err := time.Parse("2006-01-02", *dateFlag)
		if err != nil {
			logger.Error("invalid --date", "value", *dateFlag, "error", err)
			os.Exit(2)
		}
		opts.Date = t.UTC()
	}

	pool, err := db.NewPostgresPool(ctx)
	if err != nil {
		logger.Error("connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := daily.RunOnce(ctx, pool, opts); err != nil {
		logger.Error("daily rabbit hole failed", "error", err)
		os.Exit(1)
	}
}
