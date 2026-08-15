package precompute

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("admin_precompute")

func newOpLogger(ctx context.Context, operation string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{
		"operation", operation,
		"run_id", runID,
	}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// Handler holds dependencies for precompute admin endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates a precompute admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

// PrecomputeBitmaps ensures all studios, genres, and tags exist in PostgreSQL lookup tables.
func (h *Handler) PrecomputeBitmaps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "precompute_bitmaps")
	jobLogger.Info("started")

	type lookupResult struct {
		SyncedCount   int `json:"syncedCount"`
		InsertedCount int `json:"insertedCount"`
	}

	results := map[string]*lookupResult{
		"studios": {},
		"genres":  {},
		"tags":    {},
	}

	lookups := []struct {
		key    string
		table  string
		column string
	}{
		{"studios", "studio", "studio_names"},
		{"genres", "genre", "genre_names"},
		{"tags", "tag", "tag_names"},
	}

	for _, lk := range lookups {
		rows, err := h.PG.Query(ctx, fmt.Sprintf(
			"SELECT DISTINCT unnest(%s) as name FROM anime WHERE %s IS NOT NULL ORDER BY name",
			lk.column, lk.column))
		if err != nil {
			jobLogger.Error("extract lookup values failed", "lookup", lk.key, "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to extract %s: %v", lk.key, err))
			return
		}

		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				continue
			}
			results[lk.key].SyncedCount++

			tag, err := h.PG.Exec(ctx, fmt.Sprintf(
				"INSERT INTO %s (name) VALUES ($1) ON CONFLICT (name) DO NOTHING RETURNING id", lk.table),
				name)
			if err == nil && tag.RowsAffected() > 0 {
				results[lk.key].InsertedCount++
			}
		}
		rows.Close()
	}

	totals := map[string]int64{}
	for _, lk := range lookups {
		var count int64
		_ = h.PG.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s", lk.table)).Scan(&count)
		totals[lk.key] = count
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "Filter bitmaps synced successfully from PostgreSQL arrays",
		"runId":      runID,
		"durationMs": duration.Milliseconds(),
		"lookups": map[string]any{
			"studios": map[string]any{
				"syncedCount":   results["studios"].SyncedCount,
				"insertedCount": results["studios"].InsertedCount,
				"totalCount":    totals["studios"],
			},
			"genres": map[string]any{
				"syncedCount":   results["genres"].SyncedCount,
				"insertedCount": results["genres"].InsertedCount,
				"totalCount":    totals["genres"],
			},
			"tags": map[string]any{
				"syncedCount":   results["tags"].SyncedCount,
				"insertedCount": results["tags"].InsertedCount,
				"totalCount":    totals["tags"],
			},
		},
	})
}

// PrecomputeCounts computes anime counts for filter lookup tables.
func (h *Handler) PrecomputeCounts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "precompute_counts")
	jobLogger.Info("started")

	type countResult struct {
		UpdatedCount int64 `json:"updatedCount"`
		AnimeCount   int64 `json:"animeCount"`
	}
	results := map[string]*countResult{}

	queries := []struct {
		key   string
		table string
		array string
	}{
		{"studios", "studio", "studio_names"},
		{"genres", "genre", "genre_names"},
		{"tags", "tag", "tag_names"},
	}

	for _, q := range queries {
		sql := fmt.Sprintf(`WITH counts AS (
			SELECT unnest(%s) as name, count(*) as cnt
			FROM anime WHERE %s IS NOT NULL GROUP BY 1
		)
		UPDATE %s s SET anime_count = counts.cnt
		FROM counts WHERE s.name = counts.name
		RETURNING s.name, s.anime_count`, q.array, q.array, q.table)

		rows, err := h.PG.Query(ctx, sql)
		if err != nil {
			jobLogger.Error("compute counts failed", "lookup", q.key, "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to compute %s counts: %v", q.key, err))
			return
		}

		cr := &countResult{}
		for rows.Next() {
			var name string
			var count int64
			if err := rows.Scan(&name, &count); err != nil {
				continue
			}
			cr.UpdatedCount++
			cr.AnimeCount += count
		}
		rows.Close()
		results[q.key] = cr
		jobLogger.Info("updated filter counts", "lookup", q.key, "row_count", cr.UpdatedCount)
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "Filter counts precomputed successfully from PostgreSQL",
		"runId":      runID,
		"durationMs": duration.Milliseconds(),
		"results":    results,
	})
}

// PrecomputeGlobalRankings precomputes global anime rankings by year/format/genre.
func (h *Handler) PrecomputeGlobalRankings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "precompute_global_rankings")
	jobLogger.Info("started")

	_, err := h.PG.Exec(ctx, `
		-- Clear previous rankings
		UPDATE anime SET global_rank = NULL;

		-- Compute rankings per year+format
		WITH ranked AS (
			SELECT id,
				ROW_NUMBER() OVER (
					PARTITION BY season_year, format
					ORDER BY average_score DESC NULLS LAST, popularity DESC NULLS LAST
				) as rank
			FROM anime
			WHERE average_score IS NOT NULL
				AND season_year IS NOT NULL
				AND format IS NOT NULL
		)
		UPDATE anime SET global_rank = ranked.rank
		FROM ranked WHERE anime.id = ranked.id
	`)
	if err != nil {
		jobLogger.Error("precompute global rankings failed", "error", err)
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to precompute global rankings: %v", err))
		return
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "Global rankings precomputed successfully",
		"runId":      runID,
		"durationMs": duration.Milliseconds(),
	})
}

// PopulateMalIDs populates anime.mal_id from the ARM static mapping dataset.
func (h *Handler) PopulateMalIDs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "populate_mal_ids")
	jobLogger.Info("started")

	armData, err := shared.FetchARMData()
	if err != nil {
		jobLogger.Error("fetch ARM data failed", "error", err)
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to fetch ARM data: %v", err))
		return
	}

	rows, err := h.PG.Query(ctx, "SELECT anilist_id FROM anime WHERE mal_id IS NULL ORDER BY anilist_id")
	if err != nil {
		jobLogger.Error("query candidates failed", "error", err)
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to query candidates: %v", err))
		return
	}
	defer rows.Close()

	var candidates []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err == nil {
			candidates = append(candidates, id)
		}
	}

	var anilistArr, malArr []int32
	for _, id := range candidates {
		if malID, ok := armData[id]; ok {
			anilistArr = append(anilistArr, id)
			malArr = append(malArr, malID)
		}
	}

	if len(anilistArr) == 0 {
		jobLogger.Info("completed", "duration_ms", time.Since(start).Milliseconds(), "updated_count", 0, "anime_count", len(candidates))
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      "No anime to update",
			"runId":        runID,
			"durationMs":   time.Since(start).Milliseconds(),
			"updatedCount": 0,
			"animeCount":   len(candidates),
		})
		return
	}

	tag, err := h.PG.Exec(ctx,
		`UPDATE anime SET mal_id = data.mal_id
		 FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::int[]) AS mal_id) AS data
		 WHERE anime.anilist_id = data.anilist_id AND anime.mal_id IS NULL`,
		anilistArr, malArr)
	if err != nil {
		jobLogger.Error("update MAL IDs failed", "error", err)
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to update MAL IDs: %v", err))
		return
	}

	updated := tag.RowsAffected()
	jobLogger.Info("completed", "duration_ms", time.Since(start).Milliseconds(), "updated_count", updated, "anime_count", len(candidates))
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"message":      fmt.Sprintf("Populated MAL IDs for %d anime (%d already had one or no mapping found).", updated, int64(len(candidates))-updated),
		"runId":        runID,
		"durationMs":   time.Since(start).Milliseconds(),
		"updatedCount": updated,
		"animeCount":   len(candidates),
	})
}
