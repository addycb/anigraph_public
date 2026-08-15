package daily

// RunOnce drives the full pipeline for a given date. Called both by
// the scheduler (admin/pipeline/scheduler.go pattern) and by the
// cmd/daily-rabbithole CLI for manual smoke runs.
//
// Stage sequence:
//   0) Refresh daily_hook_cache for the date.
//   1) Run the agent loop → FinishedArtifact.
//   2) Download any committed clip files not already cached.
//   3) Look up titles/years + local_paths for the picks (reel needs them).
//   4) Render the reel + poster.
//   5) Persist daily_artifact row.
//   6) GC unused clip files (only keep today's picks).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/sakugabooru"

	"github.com/jackc/pgx/v5/pgxpool"
)

// runMu serializes RunOnce within a single process. The scheduler
// and the manual CLI binary both call RunOnce; without this, a
// scheduler tick coinciding with a backfill run would race on file
// writes and DB upserts for the same date. Cross-process protection
// is out of scope — operators are expected not to run the CLI
// against a production DB while the scheduler is active.
var runMu sync.Mutex

var runLogger = logging.Component("daily_run")

// agentMaxAttempts bounds stage-1 retries. 2 is a cushion for transient
// Gradient flakiness without tripling token spend on a fully-failing
// day (the shared llama3.3-70b daily bucket is the binding constraint).
const agentMaxAttempts = 2

// Options controls one RunOnce invocation.
type Options struct {
	Date  time.Time // UTC date for the artifact (defaults to today UTC).
	Force bool      // Overwrite an existing artifact for the date.
}

// RunOnce is the single entrypoint for the whole feature.
func RunOnce(ctx context.Context, pool *pgxpool.Pool, opts Options) error {
	runMu.Lock()
	defer runMu.Unlock()

	if opts.Date.IsZero() {
		opts.Date = time.Now().UTC().Truncate(24 * time.Hour)
	}
	dateStr := opts.Date.UTC().Format("2006-01-02")

	if !opts.Force {
		var existing string
		err := pool.QueryRow(ctx, `
			SELECT reel_path FROM daily_artifact WHERE date = $1 AND kind = 'rabbit_hole'
		`, dateStr).Scan(&existing)
		if err == nil {
			runLogger.Info("artifact already exists; skipping (use --force to overwrite)", "date", dateStr, "reel", existing)
			// Daily is already done for today, so release any bulk-job
			// reserve held on the shared llama3.3-70b daily bucket.
			gradient.MarkDailyRunComplete()
			return nil
		}
	}

	gc := gradient.NewClient()
	if !gc.Configured() {
		return errors.New("gradient client not configured (DO_GRADIENT_KEY)")
	}
	dl := sakugabooru.NewDownloader(pool)

	// Stage 0: hooks.
	runLogger.Info("stage 0: refreshing hooks", "date", dateStr)
	hooksComp := NewHooksComputer(pool)
	bundle, err := hooksComp.Refresh(ctx, opts.Date)
	if err != nil {
		return fmt.Errorf("hooks refresh: %w", err)
	}

	// Stage 0.5: pick the artifact kind based on hook data + rotation.
	kind, kindReason, err := pickKind(ctx, pool, bundle, opts.Date)
	if err != nil {
		return fmt.Errorf("pick kind: %w", err)
	}
	runLogger.Info("kind selected", "kind", kind, "reason", kindReason)

	// Stage 1: agent. Retried up to agentMaxAttempts times: a fresh agent
	// (new state + new transcript) per attempt. This is a backstop for
	// genuinely transient failures (Gradient timeout/429 blips, a model
	// turn that produces no usable artifact). The dominant historical
	// failure — skipping commit_thesis — is now prevented structurally
	// inside Run via tool_choice forcing, so attempt 1 should normally
	// succeed; the retry only fires on real flakiness. Only stage 1 is
	// retried: hooks (stage 0) and kind (stage 0.5) ran once, and
	// render/persist run once after a successful agent attempt.
	runLogger.Info("stage 1: running agent", "date", dateStr, "kind", kind, "model", gradient.ModelKimiK26)
	var res *RunResult
	for attempt := 1; attempt <= agentMaxAttempts; attempt++ {
		agent := NewAgent(pool, gc, dl)
		res, err = agent.Run(ctx, opts.Date, kind)
		if err == nil {
			if attempt > 1 {
				runLogger.Info("agent succeeded on retry", "attempt", attempt)
			}
			break
		}
		runLogger.Warn("agent attempt failed", "attempt", attempt, "max_attempts", agentMaxAttempts, "error", err)
		if ctx.Err() != nil {
			// Outer deadline/cancel — further attempts can't succeed.
			break
		}
	}
	if err != nil {
		return fmt.Errorf("agent run (after %d attempts): %w", agentMaxAttempts, err)
	}
	runLogger.Info("agent finished",
		"tool_calls", res.State.ToolCalls,
		"describe_calls", res.State.DescribeCalls,
		"revisions", res.State.Revisions,
		"duration_ms", res.Duration.Milliseconds())

	// Stage 1.5: adversarial prose judge. Catches spoilers / overclaims /
	// interpretations-as-fact in the thesis paragraph and applies the
	// judge's tone-preserving rewrites in place. Strictly non-fatal: on
	// any failure the original prose is returned unchanged.
	runLogger.Info("stage 1.5: judging prose", "date", dateStr)
	original := res.Final.ThesisParagraph
	revised, flags := judgeAndReviseProse(ctx, gc, opts.Date, kind, original)
	res.Final.ThesisParagraph = revised
	runLogger.Info("prose judged", "flags", len(flags), "prose_changed", revised != original)

	// Stage 2: render + persist. Branch by kind. Reel kind also has
	// stage 2.5 (ensure committed clips local) and stage 5 (GC).
	switch kind {
	case KindRabbitHole:
		if err := runRabbitHoleRender(ctx, pool, dl, opts.Date, res); err != nil {
			return err
		}
	case KindPair, KindPath:
		if err := runCardRender(ctx, pool, opts.Date, kind, res); err != nil {
			return err
		}
	}

	runLogger.Info("daily artifact complete", "date", dateStr, "kind", kind)
	// Daily's llama3.3-70b consumption (agent deep-dive review summaries +
	// prose judge) is finished; release any bulk-job reserve on that bucket
	// so the bulk summarize job can use the remaining daily budget. Re-arms
	// automatically at the next UTC midnight.
	gradient.MarkDailyRunComplete()
	return nil
}

// runRabbitHoleRender is the original reel path: download committed
// clips, render the mp4, persist, GC.
func runRabbitHoleRender(ctx context.Context, pool *pgxpool.Pool, dl *sakugabooru.Downloader, date time.Time, res *RunResult) error {
	picks := []ReelPick{}
	usedPostIDs := []int{}
	for _, p := range res.Final.Picks {
		clip, err := dl.EnsureLocal(ctx, p.ClipPostID)
		if err != nil {
			return fmt.Errorf("ensure clip %d: %w", p.ClipPostID, err)
		}
		title, year, err := fetchAnimeDisplay(ctx, pool, p.AnimeID)
		if err != nil {
			return fmt.Errorf("fetch anime %d: %w", p.AnimeID, err)
		}
		ext := ""
		if dot := strings.LastIndex(clip.LocalPath, "."); dot > 0 {
			ext = strings.ToLower(clip.LocalPath[dot+1:])
		}
		picks = append(picks, ReelPick{
			AnimeID:    p.AnimeID,
			AnimeTitle: title,
			AnimeYear:  year,
			LocalPath:  clip.LocalPath,
			ClipExt:    ext,
			Bridge:     p.BridgeSentence,
			ClipPostID: p.ClipPostID,
		})
		usedPostIDs = append(usedPostIDs, p.ClipPostID)
	}
	if err := dl.MarkUsed(ctx, usedPostIDs); err != nil {
		runLogger.Warn("mark_used failed", "error", err)
	}

	renderer := NewRenderer(pool)
	outputs, err := renderer.Render(ctx, date, ReelInputs{
		Audience: res.Final.Audience,
		Thesis:   res.Final.ThesisParagraph,
		Title:    res.Final.Title,
		Picks:    picks,
	})
	if err != nil {
		return fmt.Errorf("render reel: %w", err)
	}
	if err := renderer.PersistArtifact(ctx, date, res.Final, res.State, outputs); err != nil {
		return fmt.Errorf("persist artifact: %w", err)
	}

	deleted, kept, err := NewGC(pool).Sweep(ctx, usedPostIDs)
	if err != nil {
		runLogger.Warn("gc sweep failed", "error", err)
	} else {
		runLogger.Info("gc done", "deleted", deleted, "kept", kept)
	}
	runLogger.Info("reel rendered", "reel", outputs.ReelPath, "poster", outputs.PosterPath)
	return nil
}

// runCardRender handles the pair/path kinds: fetch poster URLs,
// composite a single JPG, persist (no GC since no clips were
// downloaded by these kinds — but we still call GC with the committed
// clip set, which is empty, to clean up anything left over from a
// prior failed run).
func runCardRender(ctx context.Context, pool *pgxpool.Pool, date time.Time, kind ArtifactKind, res *RunResult) error {
	picks := make([]CardPick, 0, len(res.Final.Picks))
	for _, p := range res.Final.Picks {
		title, year, err := fetchAnimeDisplay(ctx, pool, p.AnimeID)
		if err != nil {
			return fmt.Errorf("fetch anime %d: %w", p.AnimeID, err)
		}
		picks = append(picks, CardPick{
			AnimeID:    p.AnimeID,
			AnimeTitle: title,
			AnimeYear:  year,
			PosterURL:  FetchCoverURL(ctx, pool, p.AnimeID),
			Bridge:     p.BridgeSentence,
		})
	}

	cr := NewCardRenderer(pool)
	outputs, err := cr.Render(ctx, date, CardInputs{
		Kind:     kind,
		Title:    res.Final.Title,
		Audience: res.Final.Audience,
		Thesis:   res.Final.ThesisParagraph,
		Picks:    picks,
	})
	if err != nil {
		return fmt.Errorf("render card: %w", err)
	}
	if err := cr.PersistArtifact(ctx, date, kind, res.Final, res.State, outputs); err != nil {
		return fmt.Errorf("persist artifact: %w", err)
	}

	// Pair/path days download no sakuga clips, so yesterday's reel
	// clips (if any) are now orphans. Wipe them.
	if deleted, err := NewGC(pool).SweepAll(ctx); err != nil {
		runLogger.Warn("sweep_all failed", "error", err)
	} else if deleted > 0 {
		runLogger.Info("swept orphan clips", "count", deleted)
	}

	runLogger.Info("card rendered", "poster", outputs.PosterPath)
	return nil
}

// resolveAnilistIDs maps internal anime.id → anime.anilist_id for the
// given set. Returns a map; missing IDs (orphan picks, etc.) are
// absent. Used by PersistArtifact to translate picks into the
// AniList-id space the rest of the app uses for URLs and lookups.
func resolveAnilistIDs(ctx context.Context, pool *pgxpool.Pool, internalIDs []int) map[int]int {
	if len(internalIDs) == 0 {
		return map[int]int{}
	}
	rows, err := pool.Query(ctx, `SELECT id, anilist_id FROM anime WHERE id = ANY($1)`, internalIDs)
	if err != nil {
		return map[int]int{}
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var id, anilist int
		if err := rows.Scan(&id, &anilist); err == nil && anilist > 0 {
			out[id] = anilist
		}
	}
	return out
}

// fetchAnimeDisplay returns the display title + year, used for reel
// burn-in.
func fetchAnimeDisplay(ctx context.Context, pool *pgxpool.Pool, animeID int) (string, *int, error) {
	var title string
	var year *int
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(title_english, title_romaji, title),
		       EXTRACT(YEAR FROM start_date)::int
		FROM anime WHERE id = $1
	`, animeID).Scan(&title, &year)
	return title, year, err
}
