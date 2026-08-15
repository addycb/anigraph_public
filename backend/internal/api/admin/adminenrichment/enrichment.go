package adminenrichment

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	gosync "sync"
	"sync/atomic"
	"time"

	"anigraph/backend/internal/logging"

	pb "anigraph/backend/gen/anigraph/v1"
	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/csvutil"
	"anigraph/backend/internal/enrichment"
	"anigraph/backend/internal/sakugabooru"
	studioSvc "anigraph/backend/internal/studio"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"
	"anigraph/backend/pkg/wikidata"
)

var logger = logging.Component("admin_enrichment")

func newJobLogger(ctx context.Context, job string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{"job", job, "run_id", runID}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// Handler holds dependencies for enrichment admin endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates an enrichment admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

// enrichmentActive guards concurrent enrichment invocations.
var enrichmentActive atomic.Bool

// EnrichWikidata enriches anime with Wikidata QIDs via the enrichment service.
func (h *Handler) EnrichWikidata(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	force := r.URL.Query().Get("force") == "true"

	if !enrichmentActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "Wikidata enrichment is already running. Check server logs for progress.",
		})
		return
	}

	whereClause := "WHERE wikidata_qid IS NULL AND (wikidata_searched_at IS NULL OR wikidata_searched_at < NOW() - INTERVAL '30 days')"
	if force {
		whereClause = "WHERE 1=1"
	}

	rows, err := h.PG.Query(ctx, fmt.Sprintf(`
		SELECT anilist_id,
			COALESCE(mal_id::text, '') AS mal_id,
			COALESCE(title_english, '') AS title_english,
			COALESCE(title_romaji, '') AS title_romaji,
			COALESCE(season_year::text, '') AS season_year,
			COALESCE(type, '') AS type,
			COALESCE(format, '') AS format
		FROM anime %s ORDER BY anilist_id`, whereClause))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	type animeRow struct {
		AnilistID  int32
		MalID      string
		TitleEng   string
		TitleRom   string
		SeasonYear string
		Type       string
		Format     string
	}

	var anime []animeRow
	for rows.Next() {
		var a animeRow
		if err := rows.Scan(&a.AnilistID, &a.MalID, &a.TitleEng, &a.TitleRom, &a.SeasonYear, &a.Type, &a.Format); err != nil {
			continue
		}
		anime = append(anime, a)
	}

	total := len(anime)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      "All anime already have Wikidata QIDs.",
			"updatedCount": 0,
			"animeCount":   0,
			"durationMs":   0,
		})
		return
	}

	startedAt := time.Now().Format(time.RFC3339)
	jobLogger, runID := newJobLogger(ctx, "enrich_wikidata")
	jobLogger.Info("started", "anime_count", total, "force", force)

	// Fire-and-forget: run enrichment in background.
	go func() {
		defer enrichmentActive.Store(false)
		bgCtx := context.Background()
		runStartedAt := time.Now()

		directEntries := make([]enrichment.WikidataEntry, len(anime))
		for i, a := range anime {
			malID, _ := strconv.ParseInt(a.MalID, 10, 32)
			sy, _ := strconv.ParseInt(a.SeasonYear, 10, 32)
			directEntries[i] = enrichment.WikidataEntry{
				AnilistID:    a.AnilistID,
				MalID:        int32(malID),
				TitleEnglish: a.TitleEng,
				TitleRomaji:  a.TitleRom,
				SeasonYear:   int32(sy),
				Type:         a.Type,
				Format:       a.Format,
			}
		}

		// Streaming mode: the binary emits per-anime rows incrementally — one
		// from Phase 1/2/3 (qid+method, no extras), then one from Phase 4 (with
		// extras). We flush in batches every 200 rows or 5s so progress is
		// durable mid-run; the streaming Apply uses COALESCE so the second emit
		// fills extras without clobbering qid/method from the first.
		const (
			flushBatchSize = 200
			flushInterval  = 5 * time.Second
		)
		var (
			pendingMu    gosync.Mutex
			pending      []shared.WikidataResult
			lastFlush    = time.Now()
			totalApplied int
		)
		flush := func() {
			pendingMu.Lock()
			if len(pending) == 0 {
				pendingMu.Unlock()
				return
			}
			batch := pending
			pending = nil
			lastFlush = time.Now()
			pendingMu.Unlock()
			h.ApplyWikidataResultsStreaming(bgCtx, jobLogger, batch, force)
			totalApplied += len(batch)
		}

		err := h.EnrichmentSvc.RunEnrichWikidata(bgCtx, directEntries, func(r enrichment.WikidataResultDirect) {
			pendingMu.Lock()
			pending = append(pending, shared.WikidataResult{
				AnilistID:           r.AnilistID,
				WikidataQID:         r.WikidataQID,
				Method:              r.Method,
				WikipediaEn:         r.WikipediaEn,
				WikipediaJa:         r.WikipediaJa,
				LivechartID:         r.LivechartID,
				NotifyID:            r.NotifyID,
				TvdbID:              r.TvdbID,
				TmdbMovieID:         r.TmdbMovieID,
				TmdbTvID:            r.TmdbTvID,
				TvmazeID:            r.TvmazeID,
				MywaifulistID:       r.MywaifulistID,
				UnconsentingMediaID: r.UnconsentingMediaID,
				MalID:               r.MalID,
				AnnID:               r.AnnID,
				AnimeplanetSlug:     r.AnimeplanetSlug,
			})
			shouldFlush := len(pending) >= flushBatchSize || time.Since(lastFlush) >= flushInterval
			pendingMu.Unlock()
			if shouldFlush {
				flush()
			}
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}
		flush()
		jobLogger.Info("completed", "updated_count", totalApplied, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Wikidata enrichment started for %d anime%s. Monitor server logs for progress.", total, ifStr(force, " (force re-enrich ALL)", "")),
		"animeCount": total,
		"force":      force,
		"runId":      runID,
		"startedAt":  startedAt,
	})
}

// ApplyWikidataResults applies resolved Wikidata results to the database.
func (h *Handler) ApplyWikidataResults(ctx context.Context, jobLogger *slog.Logger, results []shared.WikidataResult, force bool) {
	resolved := make([]shared.WikidataResult, 0, len(results))
	var notFoundIDs []int32
	for _, r := range results {
		if r.WikidataQID != "" && r.Method != "not_found" {
			resolved = append(resolved, r)
		} else {
			notFoundIDs = append(notFoundIDs, r.AnilistID)
		}
	}

	if len(resolved) > 0 {
		ids := make([]int32, len(resolved))
		qids := make([]string, len(resolved))
		wpEn := make([]string, len(resolved))
		wpJa := make([]string, len(resolved))
		lc := make([]string, len(resolved))
		nt := make([]string, len(resolved))
		tvdb := make([]string, len(resolved))
		tmdbM := make([]string, len(resolved))
		tmdbT := make([]string, len(resolved))
		tvmz := make([]string, len(resolved))
		mywf := make([]string, len(resolved))
		ucm := make([]string, len(resolved))
		malIDs := make([]int32, len(resolved))
		annIDs := make([]int32, len(resolved))
		apSlugs := make([]string, len(resolved))

		for i, r := range resolved {
			ids[i] = r.AnilistID
			qids[i] = r.WikidataQID
			wpEn[i] = r.WikipediaEn
			wpJa[i] = r.WikipediaJa
			lc[i] = r.LivechartID
			nt[i] = r.NotifyID
			tvdb[i] = r.TvdbID
			tmdbM[i] = r.TmdbMovieID
			tmdbT[i] = r.TmdbTvID
			tvmz[i] = r.TvmazeID
			mywf[i] = r.MywaifulistID
			ucm[i] = r.UnconsentingMediaID
			malIDs[i] = r.MalID
			annID, _ := strconv.Atoi(r.AnnID)
			annIDs[i] = int32(annID)
			apSlugs[i] = r.AnimeplanetSlug
		}

		forceClause := ""
		if !force {
			forceClause = "AND anime.wikidata_qid IS NULL"
		}

		_, err := h.PG.Exec(ctx, fmt.Sprintf(`UPDATE anime SET
			wikidata_qid = data.wikidata_qid,
			wikipedia_en = NULLIF(data.wikipedia_en, ''),
			wikipedia_ja = NULLIF(data.wikipedia_ja, ''),
			livechart_id = NULLIF(data.livechart_id, ''),
			notify_id = NULLIF(data.notify_id, ''),
			tvdb_id = NULLIF(data.tvdb_id, ''),
			tmdb_movie_id = NULLIF(data.tmdb_movie_id, ''),
			tmdb_tv_id = NULLIF(data.tmdb_tv_id, ''),
			tvmaze_id = NULLIF(data.tvmaze_id, ''),
			mywaifulist_id = NULLIF(data.mywaifulist_id, ''),
			unconsenting_media_id = NULLIF(data.unconsenting_media_id, ''),
			mal_id = CASE WHEN data.mal_id > 0 THEN COALESCE(anime.mal_id, data.mal_id) ELSE anime.mal_id END,
			ann_id = COALESCE(anime.ann_id, NULLIF(data.ann_id, 0)),
			animeplanet_slug = COALESCE(anime.animeplanet_slug, NULLIF(data.animeplanet_slug, ''))
		FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::text[]) AS wikidata_qid,
			unnest($3::text[]) AS wikipedia_en, unnest($4::text[]) AS wikipedia_ja,
			unnest($5::text[]) AS livechart_id, unnest($6::text[]) AS notify_id,
			unnest($7::text[]) AS tvdb_id, unnest($8::text[]) AS tmdb_movie_id,
			unnest($9::text[]) AS tmdb_tv_id, unnest($10::text[]) AS tvmaze_id,
			unnest($11::text[]) AS mywaifulist_id, unnest($12::text[]) AS unconsenting_media_id,
			unnest($13::int[]) AS mal_id,
			unnest($14::int[]) AS ann_id, unnest($15::text[]) AS animeplanet_slug
		) AS data WHERE anime.anilist_id = data.anilist_id %s`, forceClause),
			ids, qids, wpEn, wpJa, lc, nt, tvdb, tmdbM, tmdbT, tvmz, mywf, ucm, malIDs, annIDs, apSlugs)
		if err != nil {
			jobLogger.Error("bulk update failed", "error", err)
		}
	}

	if len(notFoundIDs) > 0 {
		if _, err := h.PG.Exec(ctx, "UPDATE anime SET wikidata_searched_at = NOW() WHERE anilist_id = ANY($1::int[])", notFoundIDs); err != nil {
			jobLogger.Error("not-found stamp failed", "error", err)
		} else {
			jobLogger.Info("stamped cooldown for unresolved anime", "anime_count", len(notFoundIDs))
		}
	}
}

// ApplyWikidataResultsStreaming applies one batch of streamed results. Unlike
// ApplyWikidataResults, this version:
//
//   - Drops the `wikidata_qid IS NULL` guard. The binary emits each anime
//     twice in streaming mode (once with QID-only after Phase 1/2/3, once with
//     QID+extras after Phase 4); the second emit must be allowed to fill in
//     wikipedia/livechart/etc. on a row whose QID was set by an earlier batch.
//
//   - Uses COALESCE-preserving SQL on every column so the QID-only first emit
//     followed by the extras second emit doesn't NULL-out the wiki columns
//     (and so prior-run data is preserved when force=false).
//
// Behavior:
//   - force=false: keep existing column values; only fill empties.
//   - force=true:  prefer the streamed values, fall back to existing.
//
// wikidata_searched_at is stamped on every touched row so resolved anime also
// get the cooldown bookkeeping.
func (h *Handler) ApplyWikidataResultsStreaming(ctx context.Context, jobLogger *slog.Logger, results []shared.WikidataResult, force bool) {
	resolved := make([]shared.WikidataResult, 0, len(results))
	var notFoundIDs []int32
	for _, r := range results {
		if r.WikidataQID != "" && r.Method != "not_found" {
			resolved = append(resolved, r)
		} else {
			notFoundIDs = append(notFoundIDs, r.AnilistID)
		}
	}

	if len(resolved) > 0 {
		ids := make([]int32, len(resolved))
		qids := make([]string, len(resolved))
		wpEn := make([]string, len(resolved))
		wpJa := make([]string, len(resolved))
		lc := make([]string, len(resolved))
		nt := make([]string, len(resolved))
		tvdb := make([]string, len(resolved))
		tmdbM := make([]string, len(resolved))
		tmdbT := make([]string, len(resolved))
		tvmz := make([]string, len(resolved))
		mywf := make([]string, len(resolved))
		ucm := make([]string, len(resolved))
		malIDs := make([]int32, len(resolved))
		annIDs := make([]int32, len(resolved))
		apSlugs := make([]string, len(resolved))
		for i, r := range resolved {
			ids[i] = r.AnilistID
			qids[i] = r.WikidataQID
			wpEn[i] = r.WikipediaEn
			wpJa[i] = r.WikipediaJa
			lc[i] = r.LivechartID
			nt[i] = r.NotifyID
			tvdb[i] = r.TvdbID
			tmdbM[i] = r.TmdbMovieID
			tmdbT[i] = r.TmdbTvID
			tvmz[i] = r.TvmazeID
			mywf[i] = r.MywaifulistID
			ucm[i] = r.UnconsentingMediaID
			malIDs[i] = r.MalID
			annID, _ := strconv.Atoi(r.AnnID)
			annIDs[i] = int32(annID)
			apSlugs[i] = r.AnimeplanetSlug
		}

		// Templates: prefer-existing (force=false) vs prefer-new (force=true).
		coalesce := func(col string) string {
			if force {
				return fmt.Sprintf("%s = COALESCE(NULLIF(data.%s, ''), anime.%s)", col, col, col)
			}
			return fmt.Sprintf("%s = COALESCE(anime.%s, NULLIF(data.%s, ''))", col, col, col)
		}
		setClauses := strings.Join([]string{
			coalesce("wikidata_qid"),
			coalesce("wikipedia_en"),
			coalesce("wikipedia_ja"),
			coalesce("livechart_id"),
			coalesce("notify_id"),
			coalesce("tvdb_id"),
			coalesce("tmdb_movie_id"),
			coalesce("tmdb_tv_id"),
			coalesce("tvmaze_id"),
			coalesce("mywaifulist_id"),
			coalesce("unconsenting_media_id"),
			"mal_id = CASE WHEN data.mal_id > 0 THEN COALESCE(anime.mal_id, data.mal_id) ELSE anime.mal_id END",
			"ann_id = COALESCE(anime.ann_id, NULLIF(data.ann_id, 0))",
			coalesce("animeplanet_slug"),
			"wikidata_searched_at = NOW()",
		}, ",\n\t\t\t")

		_, err := h.PG.Exec(ctx, fmt.Sprintf(`UPDATE anime SET
			%s
		FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::text[]) AS wikidata_qid,
			unnest($3::text[]) AS wikipedia_en, unnest($4::text[]) AS wikipedia_ja,
			unnest($5::text[]) AS livechart_id, unnest($6::text[]) AS notify_id,
			unnest($7::text[]) AS tvdb_id, unnest($8::text[]) AS tmdb_movie_id,
			unnest($9::text[]) AS tmdb_tv_id, unnest($10::text[]) AS tvmaze_id,
			unnest($11::text[]) AS mywaifulist_id, unnest($12::text[]) AS unconsenting_media_id,
			unnest($13::int[]) AS mal_id,
			unnest($14::int[]) AS ann_id, unnest($15::text[]) AS animeplanet_slug
		) AS data WHERE anime.anilist_id = data.anilist_id`, setClauses),
			ids, qids, wpEn, wpJa, lc, nt, tvdb, tmdbM, tmdbT, tvmz, mywf, ucm, malIDs, annIDs, apSlugs)
		if err != nil {
			jobLogger.Error("streaming bulk update failed", "error", err, "batch_size", len(resolved))
		}
	}

	if len(notFoundIDs) > 0 {
		if _, err := h.PG.Exec(ctx, "UPDATE anime SET wikidata_searched_at = NOW() WHERE anilist_id = ANY($1::int[])", notFoundIDs); err != nil {
			jobLogger.Error("streaming not-found stamp failed", "error", err)
		}
	}
	jobLogger.Info("streaming batch applied", "resolved", len(resolved), "not_found", len(notFoundIDs))
}

// BackfillWikidataProps backfills missing Wikidata properties for anime with QIDs.
func (h *Handler) BackfillWikidataProps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	force := r.URL.Query().Get("force") == "true"
	onlyMissing := r.URL.Query().Get("only-missing")

	whereClause := `WHERE wikidata_qid IS NOT NULL AND wikidata_qid != ''
		AND (wikipedia_en IS NULL OR livechart_id IS NULL)`
	switch {
	case force:
		whereClause = `WHERE wikidata_qid IS NOT NULL AND wikidata_qid != ''`
	case onlyMissing == "animeplanet":
		whereClause = `WHERE wikidata_qid IS NOT NULL AND wikidata_qid != ''
			AND (animeplanet_slug IS NULL OR animeplanet_slug = '')`
	case onlyMissing == "ann":
		whereClause = `WHERE wikidata_qid IS NOT NULL AND wikidata_qid != ''
			AND ann_id IS NULL`
	}

	rows, err := h.PG.Query(ctx, fmt.Sprintf(
		`SELECT anilist_id, wikidata_qid FROM anime %s ORDER BY anilist_id`, whereClause))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var ids []int32
	var qids []string
	for rows.Next() {
		var id int32
		var qid string
		if err := rows.Scan(&id, &qid); err == nil {
			ids = append(ids, id)
			qids = append(qids, qid)
		}
	}

	total := len(ids)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": "No anime need backfilling.", "animeCount": 0, "durationMs": 0})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "backfill_wikidata_props")
	jobLogger.Info("started", "anime_count", total, "force", force, "only_missing", onlyMissing)

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()

		directEntries := make([]enrichment.WikidataPropsEntry, total)
		for i := range ids {
			directEntries[i] = enrichment.WikidataPropsEntry{
				AnilistID:   ids[i],
				WikidataQID: qids[i],
			}
		}

		var resolved []shared.WikidataResult
		err := h.EnrichmentSvc.RunBackfillWikidataProps(bgCtx, directEntries, func(r enrichment.WikidataResultDirect) {
			resolved = append(resolved, shared.WikidataResult{
				AnilistID:           r.AnilistID,
				WikidataQID:         r.WikidataQID,
				WikipediaEn:         r.WikipediaEn,
				WikipediaJa:         r.WikipediaJa,
				LivechartID:         r.LivechartID,
				NotifyID:            r.NotifyID,
				TvdbID:              r.TvdbID,
				TmdbMovieID:         r.TmdbMovieID,
				TmdbTvID:            r.TmdbTvID,
				TvmazeID:            r.TvmazeID,
				MywaifulistID:       r.MywaifulistID,
				UnconsentingMediaID: r.UnconsentingMediaID,
				AnnID:               r.AnnID,
				AnimeplanetSlug:     r.AnimeplanetSlug,
			})
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}

		if len(resolved) > 0 {
			h.ApplyWikidataResults(bgCtx, jobLogger, resolved, force)
		}
		jobLogger.Info("completed", "updated_count", len(resolved), "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Backfill started for %d anime. Monitor server logs.", total),
		"animeCount": total,
		"runId":      runID,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// WikipediaProduction scrapes Wikipedia production HTML for anime.
func (h *Handler) WikipediaProduction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx,
		`SELECT anilist_id, wikipedia_en FROM anime
		 WHERE wikipedia_en IS NOT NULL AND wikipedia_en != ''
		   AND wikipedia_production_html IS NULL
		 ORDER BY anilist_id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var entries []*pb.WikipediaInput
	for rows.Next() {
		var anilistID int32
		var wpURL string
		if err := rows.Scan(&anilistID, &wpURL); err != nil {
			continue
		}
		entries = append(entries, &pb.WikipediaInput{AnilistId: anilistID, WikipediaEn: wpURL})
	}

	total := len(entries)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      "All anime already have Wikipedia production HTML.",
			"updatedCount": 0,
			"animeCount":   0,
			"durationMs":   0,
		})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "wikipedia_production")
	jobLogger.Info("started", "anime_count", total)

	// Build direct entries for the enrichment service (bypass Connect).
	directEntries := make([]struct {
		AnilistID   int32
		WikipediaEn string
	}, len(entries))
	for i, e := range entries {
		directEntries[i] = struct {
			AnilistID   int32
			WikipediaEn string
		}{
			AnilistID:   e.AnilistId,
			WikipediaEn: e.WikipediaEn,
		}
	}

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()
		updated := 0
		err := h.EnrichmentSvc.RunWikipediaProduction(bgCtx, directEntries, func(anilistID int32, html string) {
			if _, err := h.PG.Exec(bgCtx,
				`UPDATE anime SET wikipedia_production_html = $1 WHERE anilist_id = $2`,
				html, anilistID); err != nil {
				jobLogger.Error("update failed", "anilist_id", anilistID, "error", err)
			} else {
				updated++
			}
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}
		jobLogger.Info("completed", "updated_count", updated, "anime_count", total, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Wikipedia production scrape started for %d anime. Monitor logs.", total),
		"animeCount": total,
		"runId":      runID,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// WikipediaStudioContent scrapes Wikipedia content HTML for studios.
func (h *Handler) WikipediaStudioContent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx,
		`SELECT id, wikipedia_en FROM studio
		 WHERE wikipedia_en IS NOT NULL AND wikipedia_en != ''
		   AND wikipedia_content_html IS NULL
		 ORDER BY id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var entries []*pb.WikipediaStudioInput
	for rows.Next() {
		var studioID int32
		var wpURL string
		if err := rows.Scan(&studioID, &wpURL); err != nil {
			continue
		}
		entries = append(entries, &pb.WikipediaStudioInput{StudioId: studioID, WikipediaEn: wpURL})
	}

	total := len(entries)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      "All studios already have Wikipedia content.",
			"updatedCount": 0,
			"studioCount":  0,
			"durationMs":   0,
		})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "wikipedia_studio_content")
	jobLogger.Info("started", "studio_count", total)

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()

		directEntries := make([]enrichment.WikipediaStudioEntry, len(entries))
		for i, e := range entries {
			directEntries[i] = enrichment.WikipediaStudioEntry{
				StudioID:    e.StudioId,
				WikipediaEn: e.WikipediaEn,
			}
		}

		updated := 0
		err := h.EnrichmentSvc.RunScrapeWikipediaStudioContent(bgCtx, directEntries, func(r enrichment.WikipediaStudioContentResult) {
			if _, err := h.PG.Exec(bgCtx,
				`UPDATE studio SET wikipedia_content_html = $1 WHERE id = $2`,
				r.ContentHTML, r.StudioID); err != nil {
				jobLogger.Error("update failed", "studio_id", r.StudioID, "error", err)
			} else {
				updated++
			}
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}
		jobLogger.Info("completed", "updated_count", updated, "studio_count", total, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"message":     fmt.Sprintf("Wikipedia studio content scrape started for %d studios. Monitor logs.", total),
		"studioCount": total,
		"runId":       runID,
		"startedAt":   time.Now().Format(time.RFC3339),
	})
}

// EnrichStaffAlternativeNames fetches alternative name romanizations for staff.
func (h *Handler) EnrichStaffAlternativeNames(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx, "SELECT staff_id FROM staff ORDER BY staff_id")
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var staffIDs []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err == nil {
			staffIDs = append(staffIDs, id)
		}
	}

	total := len(staffIDs)
	jobLogger, runID := newJobLogger(ctx, "enrich_staff_alt_names")
	jobLogger.Info("started", "staff_count", total)

	// Fire-and-forget enrichment directly.
	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()

		var allResults []enrichment.StaffAltNameResult
		err := h.EnrichmentSvc.RunEnrichStaffAlternativeNames(bgCtx, staffIDs, func(r enrichment.StaffAltNameResult) {
			allResults = append(allResults, r)
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}

		// Apply results in chunks.
		const chunkSize = 500
		updated := 0
		for i := 0; i < len(allResults); i += chunkSize {
			end := min(i+chunkSize, len(allResults))
			chunk := allResults[i:end]

			ids := make([]int32, len(chunk))
			names := make([]string, len(chunk))
			for j, r := range chunk {
				ids[j] = r.StaffID
				names[j] = "{" + strings.Join(quoteAll(r.AlternativeNames), ",") + "}"
			}

			_, err := h.PG.Exec(bgCtx,
				`UPDATE staff SET alternative_names = data.names::text[]
				 FROM (SELECT unnest($1::int[]) AS staff_id, unnest($2::text[]) AS names) AS data
				 WHERE staff.staff_id = data.staff_id`, ids, names)
			if err != nil {
				jobLogger.Error("chunk update failed", "error", err)
			} else {
				updated += len(chunk)
			}
		}
		jobLogger.Info("completed", "updated_count", updated, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Staff alternative names enrichment started for %d staff.", total),
		"staffCount": total,
		"runId":      runID,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// SakugabooruEnrich runs the Sakugabooru enrichment pipeline (tag matching + post fetch).
func (h *Handler) SakugabooruEnrich(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var body struct {
		SkipTagLookup bool `json:"skipTagLookup"`
		SkipPostFetch bool `json:"skipPostFetch"`
	}
	shared.ReadBodyJSON(w, r, &body)

	mangaFormats := []string{"MANGA", "NOVEL", "ONE_SHOT", "MANHWA", "MANHUA"}
	startedAt := time.Now().Format(time.RFC3339)
	jobLogger, runID := newJobLogger(ctx, "sakugabooru")

	// Quick counts.
	var animeCount, staffCount, postCount int64
	if err := h.PG.QueryRow(ctx, `SELECT COUNT(*) FROM anime WHERE type='ANIME' AND format NOT IN ('MANGA','NOVEL','ONE_SHOT','MANHWA','MANHUA') AND sakugabooru_tag IS NULL`).Scan(&animeCount); err != nil {
		jobLogger.Error("anime count query failed", "error", err)
	}
	if err := h.PG.QueryRow(ctx, `SELECT COUNT(*) FROM staff WHERE sakugabooru_tag IS NULL`).Scan(&staffCount); err != nil {
		jobLogger.Error("staff count query failed", "error", err)
	}
	if err := h.PG.QueryRow(ctx, `SELECT COUNT(*) FROM sakugabooru_post`).Scan(&postCount); err != nil {
		jobLogger.Error("post count query failed", "error", err)
	}

	jobLogger.Info("started", "skip_tag_lookup", body.SkipTagLookup, "skip_post_fetch", body.SkipPostFetch)

	// Run in background.
	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()
		results := map[string]any{}

		// Phase 1: Tag matching.
		if !body.SkipTagLookup {
			phaseStart := time.Now()
			tagResult, err := h.runSakugabooruTagMatching(bgCtx, jobLogger, mangaFormats)
			if err != nil {
				jobLogger.Error("phase failed", "phase", 1, "error", err, "duration_ms", time.Since(phaseStart).Milliseconds())
			} else {
				results["tagMatching"] = tagResult
				jobLogger.Info("phase completed", "phase", 1, "duration_ms", time.Since(phaseStart).Milliseconds())
			}
		}

		// Phase 2: Post fetch.
		if !body.SkipPostFetch {
			phaseStart := time.Now()
			postResult, err := h.runSakugabooruPostFetch(bgCtx, jobLogger, mangaFormats)
			if err != nil {
				jobLogger.Error("phase failed", "phase", 2, "error", err, "duration_ms", time.Since(phaseStart).Milliseconds())
			} else {
				results["posts"] = postResult
				jobLogger.Info("phase completed", "phase", 2, "duration_ms", time.Since(phaseStart).Milliseconds())
			}
		}

		jobLogger.Info("pipeline completed", "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	phases := []string{}
	if !body.SkipTagLookup {
		phases = append(phases, fmt.Sprintf("tag matching (%d anime, %d staff untagged)", animeCount, staffCount))
	}
	if !body.SkipPostFetch {
		phases = append(phases, "post fetch + import")
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":          true,
		"message":          fmt.Sprintf("Sakugabooru enrichment started. Phases: %s. Monitor server logs.", strings.Join(phases, " → ")),
		"startedAt":        startedAt,
		"runId":            runID,
		"postsAlreadyInDb": postCount,
		"animeNeedingTags": ifAny(body.SkipTagLookup, "skipped", animeCount),
		"staffNeedingTags": ifAny(body.SkipTagLookup, "skipped", staffCount),
	})
}

func (h *Handler) runSakugabooruTagMatching(ctx context.Context, jobLogger *slog.Logger, _ []string) (map[string]any, error) {
	// Query anime and staff needing tags.
	animeRows, err := h.PG.Query(ctx, `
		SELECT anilist_id, COALESCE(title_english,'') AS title_english,
			COALESCE(title_romaji,'') AS title_romaji, COALESCE(synonyms,'{}') AS synonyms
		FROM anime WHERE type='ANIME' AND format NOT IN ('MANGA','NOVEL','ONE_SHOT','MANHWA','MANHUA')
			AND sakugabooru_tag IS NULL ORDER BY anilist_id`)
	if err != nil {
		return nil, err
	}
	defer animeRows.Close()

	var animeInputs []*pb.AnimeMatchInput
	for animeRows.Next() {
		var id int32
		var titleEng, titleRom string
		var synonyms []string
		if err := animeRows.Scan(&id, &titleEng, &titleRom, &synonyms); err != nil {
			continue
		}
		animeInputs = append(animeInputs, &pb.AnimeMatchInput{
			AnilistId:    id,
			TitleEnglish: titleEng,
			TitleRomaji:  titleRom,
			Synonyms:     synonyms,
		})
	}

	staffRows, err := h.PG.Query(ctx, `
		SELECT staff_id, COALESCE(name_en,'') AS name_en,
			COALESCE(name_ja,'') AS name_ja, COALESCE(alternative_names,'{}') AS alternative_names
		FROM staff WHERE sakugabooru_tag IS NULL ORDER BY staff_id`)
	if err != nil {
		return nil, err
	}
	defer staffRows.Close()

	var staffInputs []*pb.StaffMatchInput
	for staffRows.Next() {
		var id int32
		var nameEn, nameJa string
		var altNames []string
		if err := staffRows.Scan(&id, &nameEn, &nameJa, &altNames); err != nil {
			continue
		}
		staffInputs = append(staffInputs, &pb.StaffMatchInput{
			StaffId:          id,
			NameEn:           nameEn,
			NameJa:           nameJa,
			AlternativeNames: altNames,
		})
	}

	if len(animeInputs) == 0 && len(staffInputs) == 0 {
		return map[string]any{"animeChecked": 0, "animeFound": 0, "staffChecked": 0, "staffFound": 0}, nil
	}

	jobLogger.Info("phase started", "phase", 1, "anime_count", len(animeInputs), "staff_count", len(staffInputs))

	// Build direct inputs.
	directAnime := make([]sakugabooru.AnimeMatchInput, len(animeInputs))
	for i, a := range animeInputs {
		directAnime[i] = sakugabooru.AnimeMatchInput{
			AnilistID:    a.AnilistId,
			TitleEnglish: a.TitleEnglish,
			TitleRomaji:  a.TitleRomaji,
			Synonyms:     a.Synonyms,
		}
	}
	directStaff := make([]sakugabooru.StaffMatchInput, len(staffInputs))
	for i, s := range staffInputs {
		directStaff[i] = sakugabooru.StaffMatchInput{
			StaffID:          s.StaffId,
			NameEn:           s.NameEn,
			NameJa:           s.NameJa,
			AlternativeNames: s.AlternativeNames,
		}
	}

	result, err := h.SakugabooruSvc.RunMatchTags(ctx, directAnime, directStaff)
	if err != nil {
		return nil, fmt.Errorf("MatchTags failed: %w", err)
	}

	// Apply anime matches.
	foundAnime := 0
	var aIDs []int32
	var aTags []string
	for _, m := range result.AnimeMatches {
		if m.Found && m.SakugabooruTag != "" {
			aIDs = append(aIDs, m.AnilistID)
			aTags = append(aTags, m.SakugabooruTag)
			foundAnime++
		}
	}
	if len(aIDs) > 0 {
		if _, err := h.PG.Exec(ctx, `UPDATE anime SET sakugabooru_tag = data.tag
			FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::text[]) AS tag) AS data
			WHERE anime.anilist_id = data.anilist_id AND anime.sakugabooru_tag IS NULL`, aIDs, aTags); err != nil {
			jobLogger.Error("anime tag update failed", "error", err)
		}
	}

	// Apply staff matches.
	foundStaff := 0
	var sIDs []int32
	var sTags []string
	for _, m := range result.StaffMatches {
		if m.Found && m.SakugabooruTag != "" {
			sIDs = append(sIDs, m.StaffID)
			sTags = append(sTags, m.SakugabooruTag)
			foundStaff++
		}
	}
	if len(sIDs) > 0 {
		if _, err := h.PG.Exec(ctx, `UPDATE staff SET sakugabooru_tag = data.tag
			FROM (SELECT unnest($1::int[]) AS staff_id, unnest($2::text[]) AS tag) AS data
			WHERE staff.staff_id = data.staff_id AND staff.sakugabooru_tag IS NULL`, sIDs, sTags); err != nil {
			jobLogger.Error("staff tag update failed", "error", err)
		}
	}

	return map[string]any{
		"animeChecked": len(animeInputs), "animeFound": foundAnime,
		"staffChecked": len(staffInputs), "staffFound": foundStaff,
	}, nil
}

func (h *Handler) runSakugabooruPostFetch(ctx context.Context, jobLogger *slog.Logger, _ []string) (map[string]any, error) {
	animeRows, err := h.PG.Query(ctx,
		`SELECT anilist_id, sakugabooru_tag FROM anime
		 WHERE sakugabooru_tag IS NOT NULL AND type='ANIME'
		   AND format NOT IN ('MANGA','NOVEL','ONE_SHOT','MANHWA','MANHUA')`)
	if err != nil {
		return nil, err
	}
	defer animeRows.Close()

	var animeTags []sakugabooru.AnimeTagInput
	for animeRows.Next() {
		var id int32
		var tag string
		if err := animeRows.Scan(&id, &tag); err == nil {
			animeTags = append(animeTags, sakugabooru.AnimeTagInput{AnilistID: id, SakugabooruTag: tag})
		}
	}

	staffRows, err := h.PG.Query(ctx,
		`SELECT staff_id, sakugabooru_tag FROM staff WHERE sakugabooru_tag IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer staffRows.Close()

	var staffTags []sakugabooru.StaffTagInput
	for staffRows.Next() {
		var id int32
		var tag string
		if err := staffRows.Scan(&id, &tag); err == nil {
			staffTags = append(staffTags, sakugabooru.StaffTagInput{StaffID: id, SakugabooruTag: tag})
		}
	}

	if len(animeTags) == 0 && len(staffTags) == 0 {
		return map[string]any{"posts": 0, "animeLinks": 0, "staffLinks": 0}, nil
	}

	jobLogger.Info("phase started", "phase", 2, "anime_count", len(animeTags), "staff_count", len(staffTags))

	result, err := h.SakugabooruSvc.RunFetchPosts(ctx, animeTags, staffTags)
	if err != nil {
		return nil, fmt.Errorf("FetchPosts failed: %w", err)
	}

	// Upsert posts.
	if len(result.Posts) > 0 {
		jobLogger.Info("importing posts", "post_count", len(result.Posts))
		for i := 0; i < len(result.Posts); i += 1000 {
			end := min(i+1000, len(result.Posts))
			batch := result.Posts[i:end]
			var pIDs []int64
			var fileURLs, previewURLs, sources, ratings, fileExts []string
			for _, p := range batch {
				pIDs = append(pIDs, int64(p.PostID))
				fileURLs = append(fileURLs, p.FileURL)
				previewURLs = append(previewURLs, p.PreviewURL)
				sources = append(sources, p.Source)
				ratings = append(ratings, p.Rating)
				fileExts = append(fileExts, p.FileExt)
			}
			if _, err := h.PG.Exec(ctx, `INSERT INTO sakugabooru_post (post_id, file_url, preview_url, source, rating, file_ext)
				SELECT * FROM unnest($1::bigint[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[])
				ON CONFLICT (post_id) DO UPDATE SET source=EXCLUDED.source, rating=EXCLUDED.rating, file_ext=EXCLUDED.file_ext`,
				pIDs, fileURLs, previewURLs, sources, ratings, fileExts); err != nil {
				jobLogger.Error("post insert batch failed", "error", err)
			}
		}
	}

	// Insert anime↔post links.
	if len(result.AnimeLinks) > 0 {
		jobLogger.Info("importing anime-post links", "link_count", len(result.AnimeLinks))
		var aIDs, pIDs []int64
		for _, l := range result.AnimeLinks {
			aIDs = append(aIDs, int64(l.AnilistID))
			pIDs = append(pIDs, int64(l.PostID))
		}
		if _, err := h.PG.Exec(ctx, `INSERT INTO anime_sakugabooru_post (anime_id, post_id)
			SELECT a.id, data.post_id FROM (SELECT unnest($1::bigint[]) AS anilist_id, unnest($2::bigint[]) AS post_id) data
			JOIN anime a ON a.anilist_id = data.anilist_id
			ON CONFLICT DO NOTHING`, aIDs, pIDs); err != nil {
			jobLogger.Error("anime-post link insert failed", "error", err)
		}
	}

	// Insert staff↔post links.
	if len(result.StaffLinks) > 0 {
		jobLogger.Info("importing staff-post links", "link_count", len(result.StaffLinks))
		var sIDs, pIDs []int64
		for _, l := range result.StaffLinks {
			sIDs = append(sIDs, int64(l.StaffID))
			pIDs = append(pIDs, int64(l.PostID))
		}
		if _, err := h.PG.Exec(ctx, `INSERT INTO staff_sakugabooru_post (staff_id, post_id)
			SELECT s.id, data.post_id FROM (SELECT unnest($1::bigint[]) AS staff_id, unnest($2::bigint[]) AS post_id) data
			JOIN staff s ON s.staff_id = data.staff_id
			ON CONFLICT DO NOTHING`, sIDs, pIDs); err != nil {
			jobLogger.Error("staff-post link insert failed", "error", err)
		}
	}

	return map[string]any{"posts": len(result.Posts), "animeLinks": len(result.AnimeLinks), "staffLinks": len(result.StaffLinks)}, nil
}

// FetchStudioImages fetches studio images via the studio service.
func (h *Handler) FetchStudioImages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get studios that need images.
	rows, err := h.PG.Query(ctx,
		`SELECT s.name, array_agg(a.mal_id ORDER BY a.popularity ASC NULLS LAST LIMIT 3) as mal_ids
		 FROM studio s
		 JOIN anime_studio ast ON ast.studio_id = s.id
		 JOIN anime a ON a.id = ast.anime_id AND a.mal_id IS NOT NULL
		 WHERE s.image_url IS NULL
		 GROUP BY s.name`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var studioInputs []*pb.StudioImageInput
	for rows.Next() {
		var name string
		var malIDs []int32
		if err := rows.Scan(&name, &malIDs); err == nil {
			studioInputs = append(studioInputs, &pb.StudioImageInput{
				StudioName:  name,
				MalAnimeIds: malIDs,
			})
		}
	}

	total := len(studioInputs)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": "All studios already have images.", "studioCount": 0, "durationMs": 0})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "fetch_studio_images")
	jobLogger.Info("started", "studio_count", total)

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()

		directInputs := make([]studioSvc.StudioImageInput, len(studioInputs))
		for i, s := range studioInputs {
			directInputs[i] = studioSvc.StudioImageInput{
				StudioName:  s.StudioName,
				MalAnimeIDs: s.MalAnimeIds,
			}
		}

		updated := 0
		err := h.StudioSvc.RunFetchStudioImages(bgCtx, directInputs, func(r studioSvc.StudioImageResultDirect) {
			if r.ImageURL != "" {
				_, err := h.PG.Exec(bgCtx,
					`UPDATE studio SET image_url = $1, description = $2 WHERE name = $3`,
					r.ImageURL, r.Description, r.StudioName)
				if err == nil {
					updated++
				}
			}
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}
		jobLogger.Info("completed", "updated_count", updated, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"message":     fmt.Sprintf("Studio image fetch started for %d studios. Monitor logs.", total),
		"studioCount": total,
		"runId":       runID,
		"startedAt":   time.Now().Format(time.RFC3339),
	})
}

// EnrichWikidataStudios enriches studios with Wikidata QIDs.
func (h *Handler) EnrichWikidataStudios(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx,
		`SELECT id, name FROM studio WHERE wikidata_qid IS NULL ORDER BY id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var entries []*pb.StudioWikidataInput
	for rows.Next() {
		var id int32
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			continue
		}
		entries = append(entries, &pb.StudioWikidataInput{StudioId: id, Name: name})
	}

	total := len(entries)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      "All studios already have Wikidata QIDs.",
			"updatedCount": 0,
			"studioCount":  0,
			"durationMs":   0,
		})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "enrich_wikidata_studios")
	jobLogger.Info("started", "studio_count", total)

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()

		directEntries := make([]enrichment.WikidataStudioEntry, len(entries))
		for i, e := range entries {
			directEntries[i] = enrichment.WikidataStudioEntry{
				StudioID: e.StudioId,
				Name:     e.Name,
			}
		}

		updated := 0
		err := h.EnrichmentSvc.RunEnrichWikidataStudios(bgCtx, directEntries, func(r enrichment.WikidataStudioResultDirect) {
			if r.WikidataQID == "" || r.Method == "not_found" {
				return
			}
			if _, err := h.PG.Exec(bgCtx, `UPDATE studio SET
				wikidata_qid = $1,
				wikipedia_en = NULLIF($2, ''),
				wikipedia_ja = NULLIF($3, ''),
				website_url = NULLIF($4, ''),
				twitter_handle = NULLIF($5, ''),
				youtube_channel_id = NULLIF($6, '')
				WHERE id = $7 AND wikidata_qid IS NULL`,
				r.WikidataQID, r.WikipediaEn, r.WikipediaJa,
				r.WebsiteURL, r.TwitterHandle, r.YoutubeChannelID,
				r.StudioID); err != nil {
				jobLogger.Error("update failed", "studio_id", r.StudioID, "error", err)
			} else {
				updated++
			}
		})
		if err != nil {
			jobLogger.Error("run failed", "error", err)
		}
		jobLogger.Info("completed", "updated_count", updated, "studio_count", total, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"message":     fmt.Sprintf("Studio Wikidata enrichment started for %d studios. Monitor logs.", total),
		"studioCount": total,
		"runId":       runID,
		"startedAt":   time.Now().Format(time.RFC3339),
	})
}

// BackfillMalIDs backfills MAL IDs using the enrichment service.
func (h *Handler) BackfillMalIDs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx,
		`SELECT anilist_id FROM anime WHERE mal_id IS NULL ORDER BY anilist_id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	var ids []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}

	total := len(ids)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": "All anime have MAL IDs.", "animeCount": 0, "durationMs": 0})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "backfill_mal_ids")
	jobLogger.Info("started", "anime_count", total)

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()
		mappings, err := h.EnrichmentSvc.RunBackfillMalIds(bgCtx, ids)
		if err != nil {
			jobLogger.Error("run failed", "error", err)
			return
		}

		if len(mappings) > 0 {
			aIDs := make([]int32, len(mappings))
			mIDs := make([]int32, len(mappings))
			for i, m := range mappings {
				aIDs[i] = m.AnilistID
				mIDs[i] = m.MalID
			}
			_, _ = h.PG.Exec(bgCtx,
				`UPDATE anime SET mal_id = data.mal_id
				 FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::int[]) AS mal_id) AS data
				 WHERE anime.anilist_id = data.anilist_id AND anime.mal_id IS NULL`,
				aIDs, mIDs)
		}
		jobLogger.Info("completed", "mapped_count", len(mappings), "anime_count", total, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("MAL ID backfill started for %d anime. Monitor logs.", total),
		"animeCount": total,
		"runId":      runID,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// BackfillMalIDsFromWikidata resolves MAL IDs from Wikidata P4086 for anime
// that have a QID but no MAL ID. Queries postgres directly, runs batched
// SPARQL via proxies, and upserts results.
func (h *Handler) BackfillMalIDsFromWikidata(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx,
		`SELECT anilist_id, wikidata_qid FROM anime
		 WHERE wikidata_qid IS NOT NULL AND wikidata_qid != '' AND mal_id IS NULL
		 ORDER BY anilist_id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	type entry struct {
		anilistID int32
		qid       string
	}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.anilistID, &e.qid); err == nil {
			entries = append(entries, e)
		}
	}

	total := len(entries)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":    true,
			"message":    "All anime with Wikidata QIDs already have MAL IDs.",
			"animeCount": 0,
			"durationMs": 0,
		})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "backfill_mal_wikidata")
	jobLogger.Info("started", "anime_count", total)

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()
		const (
			userAgent  = "AniGraph-WikidataBackfillMAL/1.0 (anigraph.xyz)"
			batchSize  = 50
			numWorkers = 100
		)

		interval := time.Duration(3.8 * float64(time.Second))
		workers := proxy.BuildWorkers(proxy.DefaultTemplate, proxy.DefaultPortStart, proxy.DefaultPortEnd, interval, proxy.WithTimeout(60*time.Second))
		if numWorkers < len(workers) {
			workers = workers[:numWorkers]
		}
		stats := proxy.NewStats()

		// Build QID→anilistID reverse lookup.
		qidToAnilist := make(map[string]int32, len(entries))
		for _, e := range entries {
			qidToAnilist[e.qid] = e.anilistID
		}

		// Batch SPARQL for P4086.
		type batch struct {
			items []entry
			index int
		}
		var batches []batch
		for i := 0; i < len(entries); i += batchSize {
			end := min(i+batchSize, len(entries))
			batches = append(batches, batch{entries[i:end], i / batchSize})
		}

		batchCh := make(chan batch, len(batches))
		for _, b := range batches {
			batchCh <- b
		}
		close(batchCh)

		var mu gosync.Mutex
		result := make(map[int32]int32) // anilistID → malID
		var wg gosync.WaitGroup

		for _, w := range workers {
			wg.Add(1)
			go func(worker *proxy.Worker) {
				defer wg.Done()
				for b := range batchCh {
					vals := make([]string, len(b.items))
					for i, e := range b.items {
						vals[i] = "wd:" + e.qid
					}
					query := `SELECT ?item ?mal WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  ?item wdt:P4086 ?mal .
}`
					rows, err := wikidata.SPARQLQuery(worker, stats, query, userAgent)
					if err != nil {
						jobLogger.Error("sparql batch failed", "batch_index", b.index+1, "batch_count", len(batches), "error", err)
						continue
					}

					mu.Lock()
					for _, row := range rows {
						qid := wikidata.ExtractQID(row["item"])
						malStr := row["mal"]
						anilistID, ok := qidToAnilist[qid]
						if !ok || malStr == "" {
							continue
						}
						malID, _ := strconv.Atoi(malStr)
						if malID > 0 {
							if _, exists := result[anilistID]; !exists {
								result[anilistID] = int32(malID)
							}
						}
					}
					mu.Unlock()

					if (b.index+1)%10 == 0 || b.index+1 == len(batches) {
						jobLogger.Info("sparql batch completed", "batch_index", b.index+1, "batch_count", len(batches), "mapped_count", len(result))
					}
				}
			}(w)
		}
		wg.Wait()

		jobLogger.Info("sparql completed", "mapped_count", len(result), "anime_count", total)

		if len(result) > 0 {
			aIDs := make([]int32, 0, len(result))
			mIDs := make([]int32, 0, len(result))
			for a, m := range result {
				aIDs = append(aIDs, a)
				mIDs = append(mIDs, m)
			}
			_, err := h.PG.Exec(bgCtx,
				`UPDATE anime SET mal_id = data.mal_id
				 FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::int[]) AS mal_id) AS data
				 WHERE anime.anilist_id = data.anilist_id AND anime.mal_id IS NULL`,
				aIDs, mIDs)
			if err != nil {
				jobLogger.Error("bulk update failed", "error", err)
			}
		}
		jobLogger.Info("completed", "mapped_count", len(result), "anime_count", total, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Wikidata MAL ID backfill started for %d anime. Monitor logs.", total),
		"animeCount": total,
		"runId":      runID,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// BackfillWikipedia backfills Wikipedia URLs for anime with Wikidata QIDs.
func (h *Handler) BackfillWikipedia(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	rows, err := h.PG.Query(ctx,
		`SELECT anilist_id, wikidata_qid FROM anime
		 WHERE wikidata_qid IS NOT NULL AND wikidata_qid != '' AND wikipedia_en IS NULL
		 ORDER BY anilist_id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	type entry struct {
		anilistID int32
		qid       string
	}
	qidToAnilist := map[string][]int32{}
	var entries []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.anilistID, &e.qid); err == nil {
			entries = append(entries, e)
			qidToAnilist[e.qid] = append(qidToAnilist[e.qid], e.anilistID)
		}
	}

	total := len(entries)
	if total == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":    true,
			"message":    "All anime with Wikidata QIDs already have Wikipedia URLs.",
			"animeCount": 0,
			"durationMs": 0,
		})
		return
	}

	jobLogger, runID := newJobLogger(ctx, "backfill_wikipedia")
	jobLogger.Info("started", "anime_count", total, "qid_count", len(qidToAnilist))

	go func() {
		bgCtx := context.Background()
		runStartedAt := time.Now()
		const (
			userAgent  = "AniGraph-WikipediaBackfill/1.0 (anigraph.xyz)"
			batchSize  = 50
			numWorkers = 100
		)

		interval := time.Duration(3.8 * float64(time.Second))
		workers := proxy.BuildWorkers(proxy.DefaultTemplate, proxy.DefaultPortStart, proxy.DefaultPortEnd, interval)
		stats := proxy.NewStats()

		uniqueQIDs := make([]string, 0, len(qidToAnilist))
		for qid := range qidToAnilist {
			uniqueQIDs = append(uniqueQIDs, qid)
		}

		type batch struct {
			qids  []string
			index int
		}
		var batches []batch
		for i := 0; i < len(uniqueQIDs); i += batchSize {
			end := min(i+batchSize, len(uniqueQIDs))
			batches = append(batches, batch{uniqueQIDs[i:end], len(batches)})
		}

		batchCh := make(chan batch, len(batches))
		for _, b := range batches {
			batchCh <- b
		}
		close(batchCh)

		type wikiURLs struct{ en, ja string }
		var mu gosync.Mutex
		results := map[string]wikiURLs{}
		var wg gosync.WaitGroup

		workerCount := min(len(workers), numWorkers)
		for i := 0; i < workerCount; i++ {
			wg.Add(1)
			go func(w *proxy.Worker) {
				defer wg.Done()
				for b := range batchCh {
					vals := make([]string, len(b.qids))
					for i, q := range b.qids {
						vals[i] = "wd:" + q
					}
					query := `SELECT ?item ?enwiki ?jawiki WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  OPTIONAL { ?enwiki schema:about ?item ; schema:inLanguage "en" ;
                     schema:isPartOf <https://en.wikipedia.org/> . }
  OPTIONAL { ?jawiki schema:about ?item ; schema:inLanguage "ja" ;
                     schema:isPartOf <https://ja.wikipedia.org/> . }
}`
					rows, err := wikidata.SPARQLQuery(w, stats, query, userAgent)
					if err != nil {
						jobLogger.Error("sparql batch failed", "batch_index", b.index+1, "batch_count", len(batches), "error", err)
						continue
					}

					mu.Lock()
					for _, row := range rows {
						qid := wikidata.ExtractQID(row["item"])
						if qid == "" {
							continue
						}
						cur := results[qid]
						if v := row["enwiki"]; v != "" {
							cur.en = v
						}
						if v := row["jawiki"]; v != "" {
							cur.ja = v
						}
						results[qid] = cur
					}
					mu.Unlock()

					if (b.index+1)%10 == 0 || b.index+1 == len(batches) {
						jobLogger.Info("sparql batch completed", "batch_index", b.index+1, "batch_count", len(batches), "qid_count", len(results))
					}
				}
			}(workers[i])
		}
		wg.Wait()

		jobLogger.Info("sparql completed", "qid_count", len(results), "anime_count", len(qidToAnilist))

		// Apply results.
		updated := 0
		for qid, urls := range results {
			if urls.en == "" && urls.ja == "" {
				continue
			}
			for _, anilistID := range qidToAnilist[qid] {
				if _, err := h.PG.Exec(bgCtx,
					`UPDATE anime SET wikipedia_en = NULLIF($1, ''), wikipedia_ja = NULLIF($2, '')
					 WHERE anilist_id = $3 AND wikipedia_en IS NULL`,
					urls.en, urls.ja, anilistID); err != nil {
					jobLogger.Error("update failed", "anilist_id", anilistID, "error", err)
				} else {
					updated++
				}
			}
		}
		jobLogger.Info("completed", "updated_count", updated, "anime_count", total, "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Wikipedia backfill started for %d anime. Monitor logs.", total),
		"animeCount": total,
		"runId":      runID,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// TestScraperPath is a diagnostic endpoint for scraper binary paths.
func (h *Handler) TestScraperPath(w http.ResponseWriter, r *http.Request) {
	httputil.JSON(w, http.StatusOK, map[string]any{
		"paths": map[string]any{
			"note": "Go server handles all scraping via direct service calls",
		},
		"services": map[string]any{
			"scraper":         h.ScraperSvc != nil,
			"enrichment":      h.EnrichmentSvc != nil,
			"sakugabooru":     h.SakugabooruSvc != nil,
			"studio":          h.StudioSvc != nil,
			"preprocessor":    h.PreprocessorSvc != nil,
			"recommendations": h.RecommendationsSvc != nil,
		},
	})
}

// quoteAll wraps each string in quotes for PostgreSQL array literal.
func quoteAll(strs []string) []string {
	out := make([]string, len(strs))
	for i, s := range strs {
		out[i] = `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `""`) + `"`
	}
	return out
}

func ifStr(cond bool, t, f string) string {
	if cond {
		return t
	}
	return f
}

func ifAny(cond bool, t string, f int64) any {
	if cond {
		return t
	}
	return f
}

// reviewScrapeActive guards concurrent review scrape invocations.
var reviewScrapeActive atomic.Bool

// apReviewScrapeActive guards concurrent Anime-Planet review scrape invocations.
var apReviewScrapeActive atomic.Bool

// ScrapeAnimeplanetReviews scrapes Anime-Planet reviews using plain HTTP with
// rotating proxies. No browser needed — CF doesn't challenge plain HTTP clients.
// Query params: max-pages, missing-only, workers (default 40)
func (h *Handler) ScrapeAnimeplanetReviews(w http.ResponseWriter, r *http.Request) {
	if !apReviewScrapeActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "Anime-Planet review scrape already running",
		})
		return
	}

	maxPages := 0
	if mp := r.URL.Query().Get("max-pages"); mp != "" {
		maxPages, _ = strconv.Atoi(mp)
	}
	missingOnly := r.URL.Query().Get("missing-only") == "true"
	numWorkers := 100
	if nw := r.URL.Query().Get("workers"); nw != "" {
		if n, err := strconv.Atoi(nw); err == nil && n > 0 {
			numWorkers = n
		}
	}
	var slugFilter map[string]bool
	if slugsParam := r.URL.Query().Get("slugs"); slugsParam != "" {
		slugFilter = make(map[string]bool)
		for _, s := range strings.Split(slugsParam, ",") {
			if s = strings.TrimSpace(s); s != "" {
				slugFilter[s] = true
			}
		}
	}

	jobLogger, runID := newJobLogger(r.Context(), "ap_reviews")
	jobLogger.Info("started", "max_pages", maxPages, "missing_only", missingOnly, "worker_count", numWorkers, "slug_filter_count", len(slugFilter))

	go func() {
		defer apReviewScrapeActive.Store(false)
		bgCtx := context.Background()

		runAnimeplanetReviewScrape(bgCtx, jobLogger, h.PG, maxPages, missingOnly, numWorkers, slugFilter)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   fmt.Sprintf("Anime-Planet review scraping started (max-pages=%d, missing-only=%v, workers=%d, slugs=%d). Monitor logs.", maxPages, missingOnly, numWorkers, len(slugFilter)),
		"runId":     runID,
		"startedAt": time.Now().Format(time.RFC3339),
	})
}

// ScrapeReviews scrapes AniList, MAL, and/or Kitsu reviews for all anime in the database.
// Query params: max-pages, skip-anilist, skip-mal, skip-kitsu, missing-only, kitsu-only
func (h *Handler) ScrapeReviews(w http.ResponseWriter, r *http.Request) {
	if !reviewScrapeActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "Review scraping is already running. Check server logs for progress.",
		})
		return
	}

	maxPages := r.URL.Query().Get("max-pages")
	skipAnilist := r.URL.Query().Get("skip-anilist") == "true"
	skipMal := r.URL.Query().Get("skip-mal") == "true"
	skipKitsu := r.URL.Query().Get("skip-kitsu") == "true"
	kitsuOnly := r.URL.Query().Get("kitsu-only") == "true"
	missingOnly := r.URL.Query().Get("missing-only") == "true"

	if kitsuOnly {
		skipAnilist = true
		skipMal = true
		skipKitsu = false
	}

	// Build args for the AniList/MAL scraper.
	args := []string{}
	if maxPages != "" {
		args = append(args, "-max-pages="+maxPages)
	} else {
		args = append(args, "-max-pages=0")
	}
	if skipAnilist {
		args = append(args, "-skip-anilist")
	}
	if skipMal {
		args = append(args, "-skip-mal")
	}
	if missingOnly {
		args = append(args, "-missing-only")
	}

	// Build args for the Kitsu scraper.
	kitsuArgs := []string{}
	if maxPages != "" {
		kitsuArgs = append(kitsuArgs, "-max-pages="+maxPages)
	} else {
		kitsuArgs = append(kitsuArgs, "-max-pages=0")
	}
	if missingOnly {
		kitsuArgs = append(kitsuArgs, "-missing-only")
	}

	runAnilistMal := !skipAnilist || !skipMal
	runKitsu := !skipKitsu

	jobLogger, runID := newJobLogger(r.Context(), "scrape_reviews")
	kitsuLogger := jobLogger.With("phase", "kitsu")
	anilistMalLogger := jobLogger.With("phase", "anilist_mal")
	jobLogger.Info(
		"started",
		"run_anilist_mal", runAnilistMal,
		"run_kitsu", runKitsu,
		"max_pages", maxPages,
		"missing_only", missingOnly,
		"skip_anilist", skipAnilist,
		"skip_mal", skipMal,
		"skip_kitsu", skipKitsu,
	)

	go func() {
		defer reviewScrapeActive.Store(false)
		bgCtx := context.Background()
		runStartedAt := time.Now()

		// Phase 1: AniList + MAL
		if runAnilistMal {
			phaseStartedAt := time.Now()
			anilistMalLogger.Info("phase started", "max_pages", maxPages, "missing_only", missingOnly, "skip_anilist", skipAnilist, "skip_mal", skipMal)
			if err := csvutil.RunPipeline(bgCtx, csvutil.PipelineConfig{
				BinaryName: "scrape_reviews",
				Args:       args,
				InheritEnv: true,
				OnStderr:   func(line string) { anilistMalLogger.Info("stderr", "line", line) },
			}, func(stdout io.Reader) error {
				scanner := bufio.NewScanner(stdout)
				for scanner.Scan() {
					anilistMalLogger.Info("stdout", "line", scanner.Text())
				}
				return nil
			}); err != nil {
				anilistMalLogger.Error("phase failed", "error", err, "duration_ms", time.Since(phaseStartedAt).Milliseconds())
			} else {
				anilistMalLogger.Info("phase completed", "duration_ms", time.Since(phaseStartedAt).Milliseconds())
			}
		}

		// Phase 2: Kitsu
		if runKitsu {
			phaseStartedAt := time.Now()
			kitsuLogger.Info("phase started", "max_pages", maxPages, "missing_only", missingOnly)
			if err := csvutil.RunPipeline(bgCtx, csvutil.PipelineConfig{
				BinaryName: "scrape_kitsu_reviews",
				Args:       kitsuArgs,
				InheritEnv: true,
				OnStderr:   func(line string) { kitsuLogger.Info("stderr", "line", line) },
			}, func(stdout io.Reader) error {
				scanner := bufio.NewScanner(stdout)
				for scanner.Scan() {
					kitsuLogger.Info("stdout", "line", scanner.Text())
				}
				return nil
			}); err != nil {
				kitsuLogger.Error("phase failed", "error", err, "duration_ms", time.Since(phaseStartedAt).Milliseconds())
			} else {
				kitsuLogger.Info("completed", "duration_ms", time.Since(phaseStartedAt).Milliseconds())
			}
		}

		jobLogger.Info("all phases completed", "duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   fmt.Sprintf("Review scraping started (max-pages=%s, anilist/mal=%v, kitsu=%v). Monitor logs.", maxPages, runAnilistMal, runKitsu),
		"runId":     runID,
		"startedAt": time.Now().Format(time.RFC3339),
	})
}

// ── AniList User Scraping ─────────────────────────────────────────────────

var anilistUserScrapeActive atomic.Bool

type scrapeAnilistUsersRequest struct {
	UserIDs     []int    `json:"user_ids"`
	Usernames   []string `json:"usernames"`
	OAuthToken  string   `json:"oauth_token"`
	WithFollows *bool    `json:"with_follows"`
	Force       *bool    `json:"force"`
	MaxUsers    *int     `json:"max_users"`
	StartPage   *int     `json:"start_page"`
	EndPage     *int     `json:"end_page"`
	StartID     *int     `json:"start_id"`
	EndID       *int     `json:"end_id"`
}

func joinIntCSV(ids []int) string {
	if len(ids) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		parts = append(parts, strconv.Itoa(id))
	}
	return strings.Join(parts, ",")
}

func joinStringCSV(items []string) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, ",")
}

// ScrapeAnilistUsers runs the AniList user scraper binary in the background.
// Query params or JSON body:
//   - user-ids / user_ids:          comma-separated AniList user IDs or integer array
//   - usernames / usernames:        comma-separated AniList usernames or string array
//   - oauth-token / oauth_token:    AniList OAuth token for Viewer import
//   - with-follows / with_follows:  fetch following edges
//   - force:                        ignore updated_at and force full refresh
//   - max-users / max_users:        max users to discover (discovery mode only)
//   - start-page / start_page:      discovery start page (default 1)
//   - end-page / end_page:          discovery end page (0 = no limit)
//
// If none of user-ids, usernames, or oauth-token are provided, the scraper
// enters discovery mode and scrapes users from AniList's user listing pages.
func (h *Handler) ScrapeAnilistUsers(w http.ResponseWriter, r *http.Request) {
	if !anilistUserScrapeActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "AniList user scraping is already running. Check server logs for progress.",
		})
		return
	}

	defer func() {
		if r := recover(); r != nil {
			anilistUserScrapeActive.Store(false)
			panic(r)
		}
	}()

	var body scrapeAnilistUsersRequest
	if r.Body != nil && r.ContentLength != 0 {
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&body); err != nil {
			anilistUserScrapeActive.Store(false)
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("Invalid request body: %v", err))
			return
		}
	}

	query := r.URL.Query()

	userIDs := joinIntCSV(body.UserIDs)
	if v := query.Get("user-ids"); v != "" {
		userIDs = v
	}

	usernames := joinStringCSV(body.Usernames)
	if v := query.Get("usernames"); v != "" {
		usernames = v
	}

	oauthToken := body.OAuthToken
	if v := query.Get("oauth-token"); v != "" {
		oauthToken = v
	}

	withFollows := false
	if body.WithFollows != nil {
		withFollows = *body.WithFollows
	}
	if v := query.Get("with-follows"); v != "" {
		withFollows = v == "true"
	}

	force := false
	if body.Force != nil {
		force = *body.Force
	}
	if v := query.Get("force"); v != "" {
		force = v == "true"
	}

	maxUsers := ""
	if body.MaxUsers != nil {
		maxUsers = strconv.Itoa(*body.MaxUsers)
	}
	if v := query.Get("max-users"); v != "" {
		maxUsers = v
	}

	startPage := ""
	if body.StartPage != nil {
		startPage = strconv.Itoa(*body.StartPage)
	}
	if v := query.Get("start-page"); v != "" {
		startPage = v
	}

	endPage := ""
	if body.EndPage != nil {
		endPage = strconv.Itoa(*body.EndPage)
	}
	if v := query.Get("end-page"); v != "" {
		endPage = v
	}

	startID := ""
	if body.StartID != nil {
		startID = strconv.Itoa(*body.StartID)
	}
	if v := query.Get("start-id"); v != "" {
		startID = v
	}

	endID := ""
	if body.EndID != nil {
		endID = strconv.Itoa(*body.EndID)
	}
	if v := query.Get("end-id"); v != "" {
		endID = v
	}

	mode := "discover"
	var args []string
	if userIDs != "" {
		args = append(args, "-user-ids="+userIDs)
		mode = "ids"
	}
	if usernames != "" {
		args = append(args, "-usernames="+usernames)
		mode = "usernames"
	}
	if oauthToken != "" {
		args = append(args, "-oauth-token="+oauthToken)
		mode = "oauth"
	}
	if withFollows {
		args = append(args, "-with-follows")
	}
	if force {
		args = append(args, "-force")
	}
	if maxUsers != "" {
		args = append(args, "-max-users="+maxUsers)
	}
	if startPage != "" {
		args = append(args, "-start-page="+startPage)
	}
	if endPage != "" {
		args = append(args, "-end-page="+endPage)
	}
	if startID != "" {
		args = append(args, "-start-id="+startID)
	}
	if endID != "" {
		args = append(args, "-end-id="+endID)
	}

	jobLogger, runID := newJobLogger(r.Context(), "scrape_anilist_users")
	jobLogger.Info("started",
		"mode", mode,
		"user_ids", userIDs,
		"usernames", usernames,
		"has_oauth_token", oauthToken != "",
		"with_follows", withFollows,
		"force", force,
		"max_users", maxUsers,
	)

	go func() {
		defer anilistUserScrapeActive.Store(false)
		bgCtx := context.Background()
		startedAt := time.Now()

		if err := csvutil.RunPipeline(bgCtx, csvutil.PipelineConfig{
			BinaryName: "scrape_anilist_users",
			Args:       args,
			InheritEnv: true,
			OnStderr:   func(line string) { jobLogger.Info("stderr", "line", line) },
		}, func(stdout io.Reader) error {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				jobLogger.Info("stdout", "line", scanner.Text())
			}
			return nil
		}); err != nil {
			jobLogger.Error("failed", "error", err, "duration_ms", time.Since(startedAt).Milliseconds())
		} else {
			jobLogger.Info("completed", "duration_ms", time.Since(startedAt).Milliseconds())
		}
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   fmt.Sprintf("AniList user scraping started (mode: %s). Monitor server logs for progress.", mode),
		"runId":     runID,
		"startedAt": time.Now().Format(time.RFC3339),
	})
}

var anilistReviewUserBackfillActive atomic.Bool

// BackfillAnilistReviewUsers backfills anime_review.anilist_user_id for existing
// AniList review rows using batched Review(id) lookups.
// Query params:
//   - limit:       max rows to backfill (0 = all)
//   - batch-size:  review IDs per GraphQL request (default 25)
func (h *Handler) BackfillAnilistReviewUsers(w http.ResponseWriter, r *http.Request) {
	if !anilistReviewUserBackfillActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "AniList review-user backfill is already running. Check server logs for progress.",
		})
		return
	}

	limit := r.URL.Query().Get("limit")
	batchSize := r.URL.Query().Get("batch-size")

	args := []string{}
	if limit != "" {
		args = append(args, "-limit="+limit)
	}
	if batchSize != "" {
		args = append(args, "-batch-size="+batchSize)
	}

	jobLogger, runID := newJobLogger(r.Context(), "backfill_anilist_review_users")
	jobLogger.Info("started", "limit", limit, "batch_size", batchSize)

	go func() {
		defer anilistReviewUserBackfillActive.Store(false)
		bgCtx := context.Background()
		startedAt := time.Now()

		if err := csvutil.RunPipeline(bgCtx, csvutil.PipelineConfig{
			BinaryName: "backfill_anilist_review_users",
			Args:       args,
			InheritEnv: true,
			OnStderr:   func(line string) { jobLogger.Info("stderr", "line", line) },
		}, func(stdout io.Reader) error {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				jobLogger.Info("stdout", "line", scanner.Text())
			}
			return nil
		}); err != nil {
			jobLogger.Error("failed", "error", err, "duration_ms", time.Since(startedAt).Milliseconds())
			return
		}

		jobLogger.Info("completed", "duration_ms", time.Since(startedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   "AniList review-user backfill started. Monitor logs.",
		"runId":     runID,
		"startedAt": time.Now().Format(time.RFC3339),
	})
}

// ── Kitsu ID Backfill ──────────────────────────────────────────────────────

var kitsuBackfillActive atomic.Bool

const (
	aodGithubReleasesAPI = "https://api.github.com/repos/manami-project/anime-offline-database/releases/latest"
	aodAssetFilename     = "anime-offline-database-minified.json"
	kitsuMappingsURL     = "https://kitsu.app/api/edge"
	kitsuMappingPageSize = 20
	kitsuMappingInterval = 2 * time.Second // ~0.5 req/s per worker — well within Kitsu's limits
)

var (
	kitsuSourceRe   = regexp.MustCompile(`https://kitsu\.\w+/anime/(\d+)`)
	anilistSourceRe = regexp.MustCompile(`https://anilist\.co/anime/(\d+)`)
)

// aodDatabase mirrors the anime-offline-database JSON structure.
type aodDatabase struct {
	Data []aodEntry `json:"data"`
}
type aodEntry struct {
	Sources []string `json:"sources"`
}

// kitsuMappingsResponse mirrors the Kitsu JSON:API mappings response.
type kitsuMappingsResponse struct {
	Data []struct {
		Attributes struct {
			ExternalID   string `json:"externalId"`
			ExternalSite string `json:"externalSite"`
		} `json:"attributes"`
		Relationships struct {
			Item struct {
				Data struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				} `json:"data"`
			} `json:"item"`
		} `json:"relationships"`
	} `json:"data"`
	Meta struct {
		Count int `json:"count"`
	} `json:"meta"`
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

// BackfillKitsuIDs resolves Kitsu IDs for all anime missing them.
// Phase 1: AOD (anime-offline-database) — single HTTP GET, covers ~16k.
// Phase 2: Kitsu mappings API via proxies — covers remaining gaps by MAL ID.
func (h *Handler) BackfillKitsuIDs(w http.ResponseWriter, r *http.Request) {
	skipAPI := r.URL.Query().Get("skip-api") == "true"

	if !kitsuBackfillActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "Kitsu ID backfill is already running. Check server logs.",
		})
		return
	}

	// Count how many need backfill.
	var total int
	if err := h.PG.QueryRow(r.Context(),
		`SELECT COUNT(*) FROM anime WHERE type = 'ANIME' AND kitsu_id IS NULL`).Scan(&total); err != nil {
		kitsuBackfillActive.Store(false)
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("query failed: %v", err))
		return
	}

	if total == 0 {
		kitsuBackfillActive.Store(false)
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":    true,
			"message":    "All anime already have Kitsu IDs.",
			"animeCount": 0,
			"durationMs": 0,
		})
		return
	}

	jobLogger, runID := newJobLogger(r.Context(), "backfill_kitsu_ids")
	jobLogger.Info("started", "anime_count", total, "skip_api", skipAPI)

	go func() {
		defer kitsuBackfillActive.Store(false)
		bgCtx := context.Background()
		runStartedAt := time.Now()

		// ── Phase 1: AOD ──
		aodMatched := h.backfillKitsuFromAOD(bgCtx, jobLogger)

		// ── Phase 2: Kitsu mappings API ──
		apiMatched := 0
		if !skipAPI {
			apiMatched = h.backfillKitsuFromAPI(bgCtx, jobLogger)
		}

		jobLogger.Info(
			"completed",
			"aod_updated_count", aodMatched,
			"api_updated_count", apiMatched,
			"updated_count", aodMatched+apiMatched,
			"duration_ms", time.Since(runStartedAt).Milliseconds(),
		)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    fmt.Sprintf("Kitsu ID backfill started for %d anime. Monitor logs.", total),
		"animeCount": total,
		"runId":      runID,
		"skipAPI":    skipAPI,
		"startedAt":  time.Now().Format(time.RFC3339),
	})
}

// backfillKitsuFromAOD downloads AOD and extracts anilist_id → kitsu_id mappings.
func (h *Handler) backfillKitsuFromAOD(ctx context.Context, jobLogger *slog.Logger) int {
	phaseLogger := jobLogger.With("phase", 1, "source", "aod")
	phaseStartedAt := time.Now()
	phaseLogger.Info("phase started")

	// Resolve latest release URL.
	type ghAsset struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	}
	type ghRelease struct {
		TagName string    `json:"tag_name"`
		Assets  []ghAsset `json:"assets"`
	}

	client := &http.Client{Timeout: 120 * time.Second}

	relData, err := httpGetBody(client, aodGithubReleasesAPI)
	if err != nil {
		phaseLogger.Error("aod release fetch failed", "error", err)
		return 0
	}
	var rel ghRelease
	if err := json.Unmarshal(relData, &rel); err != nil {
		phaseLogger.Error("aod release parse failed", "error", err)
		return 0
	}
	var aodURL string
	for _, a := range rel.Assets {
		if a.Name == aodAssetFilename {
			aodURL = a.BrowserDownloadURL
			break
		}
	}
	if aodURL == "" {
		phaseLogger.Warn("aod asset missing from release", "asset", aodAssetFilename, "release_tag", rel.TagName)
		return 0
	}

	phaseLogger.Info("downloading aod asset", "release_tag", rel.TagName)
	aodData, err := httpGetBody(client, aodURL)
	if err != nil {
		phaseLogger.Error("aod download failed", "error", err)
		return 0
	}

	var db aodDatabase
	if err := json.Unmarshal(aodData, &db); err != nil {
		phaseLogger.Error("aod parse failed", "error", err)
		return 0
	}

	// Build anilist_id → kitsu_id map from AOD sources.
	aodMap := make(map[int]int) // anilist_id → kitsu_id
	for _, entry := range db.Data {
		var anilistID, kitsuID int
		for _, src := range entry.Sources {
			if m := anilistSourceRe.FindStringSubmatch(src); m != nil {
				anilistID, _ = strconv.Atoi(m[1])
			}
			if m := kitsuSourceRe.FindStringSubmatch(src); m != nil {
				kitsuID, _ = strconv.Atoi(m[1])
			}
		}
		if anilistID > 0 && kitsuID > 0 {
			aodMap[anilistID] = kitsuID
		}
	}
	phaseLogger.Info("aod mappings loaded", "mapping_count", len(aodMap))

	// Load anime missing kitsu_id.
	rows, err := h.PG.Query(ctx,
		`SELECT id, anilist_id FROM anime WHERE type = 'ANIME' AND kitsu_id IS NULL`)
	if err != nil {
		phaseLogger.Error("query failed", "error", err)
		return 0
	}
	defer rows.Close()

	var updates []kitsuUpdate
	for rows.Next() {
		var animeID, anilistID int
		if err := rows.Scan(&animeID, &anilistID); err != nil {
			continue
		}
		if kitsuID, ok := aodMap[anilistID]; ok {
			updates = append(updates, kitsuUpdate{animeID, kitsuID})
		}
	}
	rows.Close()

	updated := h.batchUpdateKitsuIDs(ctx, phaseLogger, updates)
	phaseLogger.Info("phase completed", "matched_count", len(updates), "updated_count", updated, "duration_ms", time.Since(phaseStartedAt).Milliseconds())
	return updated
}

// backfillKitsuFromAPI uses the Kitsu mappings API via proxies.
// Pass 1: anilist/anime mappings (every anime has anilist_id).
// Pass 2: myanimelist/anime mappings (fills remaining gaps via mal_id).
func (h *Handler) backfillKitsuFromAPI(ctx context.Context, jobLogger *slog.Logger) int {
	total := 0

	// Pass 1: AniList → Kitsu
	total += h.lookupKitsuMappings(ctx, jobLogger, "anilist/anime", func() map[int]int {
		rows, err := h.PG.Query(ctx,
			`SELECT id, anilist_id FROM anime WHERE type = 'ANIME' AND kitsu_id IS NULL`)
		if err != nil {
			jobLogger.Error("query failed", "external_site", "anilist/anime", "error", err)
			return nil
		}
		defer rows.Close()

		m := make(map[int]int)
		for rows.Next() {
			var animeID, anilistID int
			if err := rows.Scan(&animeID, &anilistID); err == nil {
				m[anilistID] = animeID
			}
		}
		return m
	})

	// Pass 2: MAL → Kitsu (for any still missing)
	total += h.lookupKitsuMappings(ctx, jobLogger, "myanimelist/anime", func() map[int]int {
		rows, err := h.PG.Query(ctx,
			`SELECT id, mal_id FROM anime WHERE type = 'ANIME' AND kitsu_id IS NULL AND mal_id IS NOT NULL`)
		if err != nil {
			jobLogger.Error("query failed", "external_site", "myanimelist/anime", "error", err)
			return nil
		}
		defer rows.Close()

		m := make(map[int]int)
		for rows.Next() {
			var animeID, malID int
			if err := rows.Scan(&animeID, &malID); err == nil {
				m[malID] = animeID
			}
		}
		return m
	})

	return total
}

// kitsuBatchFilterSize is the number of externalIds to send per Kitsu API request.
// Kitsu supports comma-separated filter[externalId] values. Testing shows ~2000 works,
// but we use 500 to stay well within URL length limits and avoid 503s.
const kitsuBatchFilterSize = 500

// lookupKitsuMappings queries Kitsu's mappings API for specific external IDs in batches,
// rather than paginating through all mappings for an external site.
func (h *Handler) lookupKitsuMappings(ctx context.Context, jobLogger *slog.Logger, externalSite string, loadLookup func() map[int]int) int {
	sourceLogger := jobLogger.With("external_site", externalSite)
	lookup := loadLookup()
	if len(lookup) == 0 {
		sourceLogger.Info("api source skipped")
		return 0
	}
	sourceStartedAt := time.Now()
	sourceLogger.Info("api source started", "anime_count", len(lookup))

	// Collect all external IDs we need to look up.
	extIDs := make([]string, 0, len(lookup))
	for extID := range lookup {
		extIDs = append(extIDs, strconv.Itoa(extID))
	}

	workers := proxy.BuildWorkers(proxy.DefaultTemplate, proxy.DefaultPortStart, proxy.DefaultPortEnd, kitsuMappingInterval)
	worker := workers[0]

	cfg := retry.DefaultConfig(4)
	cfg.Jitter = false

	var updates []kitsuUpdate
	batches := 0

	for i := 0; i < len(extIDs); i += kitsuBatchFilterSize {
		end := i + kitsuBatchFilterSize
		if end > len(extIDs) {
			end = len(extIDs)
		}
		batch := extIDs[i:end]
		filterVal := strings.Join(batch, ",")

		url := fmt.Sprintf("%s/mappings?filter[externalSite]=%s&filter[externalId]=%s&include=item&fields[anime]=id&page[limit]=%d",
			kitsuMappingsURL, externalSite, filterVal, kitsuBatchFilterSize)

		// Kitsu may paginate results even within a batch filter, so follow next links.
		for url != "" {
			var resp kitsuMappingsResponse
			currentURL := url

			err := retry.Do(cfg, func(_ int) error {
				req, err := http.NewRequest("GET", currentURL, nil)
				if err != nil {
					return err
				}
				req.Header.Set("Accept", "application/vnd.api+json")

				httpResp, err := worker.Do(req)
				if err != nil {
					return err
				}
				defer func() { _ = httpResp.Body.Close() }()

				if httpResp.StatusCode == 429 {
					wait := retry.RetryAfterDelay(httpResp, 60*time.Second)
					sourceLogger.Warn("kitsu rate limited", "wait_ms", wait.Milliseconds())
					time.Sleep(wait)
					return fmt.Errorf("rate limited (429)")
				}
				if httpResp.StatusCode != 200 {
					return fmt.Errorf("status %d", httpResp.StatusCode)
				}

				body, err := io.ReadAll(httpResp.Body)
				if err != nil {
					return err
				}
				return json.Unmarshal(body, &resp)
			})
			if err != nil {
				sourceLogger.Error("api batch failed", "batch_index", batches+1, "error", err)
				break
			}

			for _, m := range resp.Data {
				extID, _ := strconv.Atoi(m.Attributes.ExternalID)
				kitsuID, _ := strconv.Atoi(m.Relationships.Item.Data.ID)
				if extID == 0 || kitsuID == 0 {
					continue
				}
				if animeID, ok := lookup[extID]; ok {
					updates = append(updates, kitsuUpdate{animeID, kitsuID})
				}
			}

			url = resp.Links.Next
		}

		batches++
		if batches%10 == 0 {
			sourceLogger.Info("api progress", "batches", batches, "matched_count", len(updates))
		}
	}

	updated := h.batchUpdateKitsuIDs(ctx, sourceLogger, updates)
	sourceLogger.Info("api source completed", "batches", batches, "matched_count", len(updates), "updated_count", updated, "duration_ms", time.Since(sourceStartedAt).Milliseconds())
	return updated
}

type kitsuUpdate struct {
	animeID int
	kitsuID int
}

// batchUpdateKitsuIDs writes kitsu_id updates to the database in batches of 500.
func (h *Handler) batchUpdateKitsuIDs(ctx context.Context, jobLogger *slog.Logger, updates []kitsuUpdate) int {
	updated := 0
	for i := 0; i < len(updates); i += 500 {
		end := i + 500
		if end > len(updates) {
			end = len(updates)
		}
		chunk := updates[i:end]
		animeIDs := make([]int, len(chunk))
		kitsuIDs := make([]int, len(chunk))
		for j, u := range chunk {
			animeIDs[j] = u.animeID
			kitsuIDs[j] = u.kitsuID
		}
		_, err := h.PG.Exec(ctx,
			`UPDATE anime SET kitsu_id = t.k FROM unnest($1::int[], $2::int[]) AS t(a, k) WHERE anime.id = t.a`,
			animeIDs, kitsuIDs)
		if err != nil {
			jobLogger.Error("batch update failed", "error", err)
		} else {
			updated += len(chunk)
		}
	}
	return updated
}

// httpGetBody is a simple GET helper that returns the response body.
func httpGetBody(client *http.Client, url string) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// ── Fribb anime-lists backfill ──────────────────────────────────────

const fribbAnimeListsURL = "https://raw.githubusercontent.com/Fribb/anime-lists/master/anime-list-full.json"

var fribbBackfillActive atomic.Bool

// BackfillExternalIDsFromFribb downloads the Fribb anime-lists dataset and
// backfills animeplanet_slug and ann_id for anime that are missing them.
func (h *Handler) BackfillExternalIDsFromFribb(w http.ResponseWriter, r *http.Request) {
	if !fribbBackfillActive.CompareAndSwap(false, true) {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": "Fribb backfill is already running. Check server logs.",
		})
		return
	}

	jobLogger, runID := newJobLogger(r.Context(), "backfill_fribb")
	jobLogger.Info("started")

	go func() {
		defer fribbBackfillActive.Store(false)
		ctx := context.Background()
		runStartedAt := time.Now()

		client := &http.Client{Timeout: 120 * time.Second}
		data, err := httpGetBody(client, fribbAnimeListsURL)
		if err != nil {
			jobLogger.Error("download failed", "error", err)
			return
		}

		var entries []struct {
			AnilistID  *int    `json:"anilist_id"`
			APSlug     *string `json:"anime-planet_id"`
			AnnID      *int    `json:"animenewsnetwork_id"`
			LivechatID *int    `json:"livechart_id"`
			NotifyID   *string `json:"notify_id"`
		}
		if err := json.Unmarshal(data, &entries); err != nil {
			jobLogger.Error("parse failed", "error", err)
			return
		}
		jobLogger.Info("dataset loaded", "entry_count", len(entries))

		// Build anilist_id → fields map.
		type mapping struct {
			APSlug string
			AnnID  int
		}
		byAnilist := make(map[int]mapping, len(entries))
		for _, e := range entries {
			if e.AnilistID == nil {
				continue
			}
			m := mapping{}
			if e.APSlug != nil {
				m.APSlug = *e.APSlug
			}
			if e.AnnID != nil {
				m.AnnID = *e.AnnID
			}
			if m.APSlug != "" || m.AnnID != 0 {
				byAnilist[*e.AnilistID] = m
			}
		}
		jobLogger.Info("entries eligible", "entry_count", len(byAnilist))

		// Load anime needing backfill.
		rows, err := h.PG.Query(ctx, `
			SELECT id, anilist_id,
				(animeplanet_slug IS NULL OR animeplanet_slug = '') AS needs_ap_slug,
				ann_id IS NULL AS needs_ann_id
			FROM anime
			WHERE anilist_id IS NOT NULL
			  AND (animeplanet_slug IS NULL OR animeplanet_slug = '' OR ann_id IS NULL)`)
		if err != nil {
			jobLogger.Error("query failed", "error", err)
			return
		}
		defer rows.Close()

		type updateRow struct {
			id          int
			apSlug      string
			annID       int
			needsAPSlug bool
			needsAnnID  bool
		}
		var updates []updateRow
		for rows.Next() {
			var id, anilistID int
			var needsAPSlug, needsAnnID bool
			if err := rows.Scan(&id, &anilistID, &needsAPSlug, &needsAnnID); err != nil {
				continue
			}
			if m, ok := byAnilist[anilistID]; ok {
				updates = append(updates, updateRow{
					id:          id,
					apSlug:      m.APSlug,
					annID:       m.AnnID,
					needsAPSlug: needsAPSlug,
					needsAnnID:  needsAnnID,
				})
			}
		}
		rows.Close()

		jobLogger.Info("anime matched", "matched_count", len(updates))

		// Batch update.
		apUpdatedCount, annUpdatedCount := 0, 0
		const batchSize = 500
		for i := 0; i < len(updates); i += batchSize {
			end := i + batchSize
			if end > len(updates) {
				end = len(updates)
			}
			batch := updates[i:end]

			var ids []int
			var apSlugs []string
			var annIDs []int
			for _, u := range batch {
				if u.needsAPSlug && u.apSlug != "" {
					apUpdatedCount++
				}
				if u.needsAnnID && u.annID != 0 {
					annUpdatedCount++
				}
				ids = append(ids, u.id)
				apSlugs = append(apSlugs, u.apSlug)
				annIDs = append(annIDs, u.annID)
			}

			tag, err := h.PG.Exec(ctx, `
				UPDATE anime SET
					animeplanet_slug = COALESCE(anime.animeplanet_slug, NULLIF(data.ap_slug, '')),
					ann_id = COALESCE(anime.ann_id, NULLIF(data.ann_id, 0))
				FROM unnest($1::int[], $2::text[], $3::int[])
					AS data(id, ap_slug, ann_id)
				WHERE anime.id = data.id`,
				ids, apSlugs, annIDs)
			if err != nil {
				jobLogger.Error("batch update failed", "error", err)
				continue
			}
			_ = tag
		}

		jobLogger.Info(
			"completed",
			"animeplanet_slug_updated_count", apUpdatedCount,
			"ann_updated_count", annUpdatedCount,
			"duration_ms", time.Since(runStartedAt).Milliseconds(),
		)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   "Fribb anime-lists backfill started. Monitor logs.",
		"runId":     runID,
		"startedAt": time.Now().Format(time.RFC3339),
	})
}
