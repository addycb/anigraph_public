// CLI for the synopsis generator. Two modes:
//
// Single-anime (smoke testing — prints to stdout, optionally persists):
//
//	synopsize --anilist-id 1                 # generate + print, no DB write
//	synopsize --anime-id 1234 --save         # generate, print, and persist
//	synopsize --anilist-id 1 --show-prompt   # also dump the model prompt
//	synopsize --anilist-id 1 --no-scrub --no-length-guard  # ablate features
//
// Bulk (catalog-wide, persists every result — shares synopsis.RunBulk
// with the admin endpoint POST /api/admin/synopsize):
//
//	synopsize --bulk                  # all candidates with a review summary
//	synopsize --bulk --limit 100      # smoke run
//	synopsize --bulk --concurrency 8  # parallel; default 2
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"anigraph/backend/internal/db"
	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/synopsis"

	"github.com/jackc/pgx/v5"
)

func main() {
	var (
		anilistID     = flag.Int("anilist-id", 0, "AniList ID of anime to synopsize")
		animeID       = flag.Int("anime-id", 0, "internal anime.id (alternative to --anilist-id)")
		model         = flag.String("model", synopsis.DefaultModel, "Gradient model slug")
		save          = flag.Bool("save", false, "persist the result to anime_synopsis (single-anime mode)")
		showPrompt    = flag.Bool("show-prompt", false, "print the user prompt sent to the model")
		noScrub       = flag.Bool("no-scrub", false, "skip stripping banned vocab from review signal")
		noLengthGuard = flag.Bool("no-length-guard", false, "skip the corrective length-fix pass")

		bulk        = flag.Bool("bulk", false, "run a catalog-wide bulk job (persists every result)")
		limit       = flag.Int("limit", 0, "bulk: stop after N anime (0 = all)")
		force       = flag.Bool("force", false, "bulk: ignore skip-if-newer freshness check")
		concurrency = flag.Int("concurrency", synopsis.DefaultConcurrency, "bulk: parallel Gradient requests")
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

	gc := gradient.NewClient()
	if !gc.Configured() {
		logger.Error("DO_GRADIENT_KEY not set")
		os.Exit(1)
	}

	if *bulk {
		res, err := synopsis.RunBulk(ctx, pool, gc, synopsis.BulkOptions{
			AnimeID:     *animeID,
			Limit:       *limit,
			Force:       *force,
			Concurrency: *concurrency,
			Model:       *model,
		}, logger, nil)
		if err != nil {
			logger.Error("bulk run", "error", err)
			os.Exit(1)
		}
		if res.Failed > 0 {
			os.Exit(2)
		}
		return
	}

	if *anilistID == 0 && *animeID == 0 {
		fmt.Fprintln(os.Stderr, "must pass --anilist-id or --anime-id (or --bulk)")
		os.Exit(2)
	}

	id := *animeID
	if id == 0 {
		err := pool.QueryRow(ctx, `SELECT id FROM anime WHERE anilist_id = $1`, *anilistID).Scan(&id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fmt.Fprintf(os.Stderr, "no anime with anilist_id=%d\n", *anilistID)
				os.Exit(1)
			}
			logger.Error("lookup anilist id", "error", err)
			os.Exit(1)
		}
	}

	res, err := synopsis.Generate(ctx, pool, gc, id, synopsis.Options{
		Model:         *model,
		NoScrub:       *noScrub,
		NoLengthGuard: *noLengthGuard,
	})
	if err != nil {
		logger.Error("generate", "error", err)
		os.Exit(1)
	}

	fmt.Printf("=== %s ", res.Facts.Title)
	if res.Facts.SeasonYear > 0 {
		fmt.Printf("(%d) ", res.Facts.SeasonYear)
	}
	fmt.Printf("[%s, %d ep] ===\n", res.Facts.Format, res.Facts.Episodes)
	if len(res.Facts.Genres) > 0 {
		fmt.Printf("Genres: %v\n", res.Facts.Genres)
	}
	fmt.Printf("Model: %s  UsedReviews: %v\n\n", *model, res.UsedReviews)

	if *showPrompt {
		fmt.Printf("--- PROMPT TO MODEL ---\n%s\n--- END PROMPT ---\n\n", res.Prompt)
	}

	fmt.Printf("HOOK (%d words):\n  %s\n\n", synopsis.WordCount(res.Synopsis.Hook), res.Synopsis.Hook)
	fmt.Printf("CARD (%d words):\n  %s\n\n", synopsis.WordCount(res.Synopsis.Card), res.Synopsis.Card)
	fmt.Printf("PAGE (%d words):\n  %s\n", synopsis.WordCount(res.Synopsis.Page), res.Synopsis.Page)

	if *save {
		if err := synopsis.Upsert(ctx, pool, id, res.Synopsis, *model, res.UsedReviews); err != nil {
			logger.Error("save", "error", err)
			os.Exit(1)
		}
		fmt.Printf("\n[saved to anime_synopsis for anime_id=%d]\n", id)
	}
}
