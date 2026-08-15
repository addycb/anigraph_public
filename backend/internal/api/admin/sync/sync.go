package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/textembed"
)

var logger = logging.Component("admin_sync")

func newOpLogger(ctx context.Context, operation string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{"operation", operation, "run_id", runID}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// Handler holds dependencies for sync admin endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates a sync admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

const esBatchSize = 1000

var esAnimeMappings = map[string]any{"properties": map[string]any{
	"anilist_id": map[string]any{"type": "keyword"},
	"title":      shared.ESAutocompleteText(true), "title_english": shared.ESAutocompleteText(false),
	"title_romaji":  shared.ESAutocompleteText(false),
	"title_native":  map[string]any{"type": "text", "fields": map[string]any{"keyword": map[string]any{"type": "keyword"}}},
	"synonyms":      shared.ESAutocompleteText(false),
	"suggest":       map[string]any{"type": "completion", "analyzer": "simple", "preserve_separators": true, "preserve_position_increments": true, "max_input_length": 50},
	"cover_image":   map[string]any{"type": "keyword"},
	"format":        map[string]any{"type": "keyword"},
	"season_year":   map[string]any{"type": "integer"},
	"season":        map[string]any{"type": "keyword"},
	"average_score": map[string]any{"type": "float"},
	"is_adult":      map[string]any{"type": "boolean"},
	// Dense "vibes" embedding for kNN search. Populated separately by the
	// embed-text backfill + index-es step (textembed.IndexToES), not by the
	// row-level anime sync — so it survives a recreate=false sync but a full
	// recreate requires re-running index-es. dims must match the embedding
	// model's output (textembed.DefaultDims).
	"text_embedding": map[string]any{
		"type": "dense_vector", "dims": textembed.DefaultDims, "index": true, "similarity": "cosine",
	},
}}

var esStaffMappings = map[string]any{"properties": map[string]any{
	"staff_id": map[string]any{"type": "keyword"},
	"name":     shared.ESAutocompleteText(true), "name_en": shared.ESAutocompleteText(false),
	"name_ja": map[string]any{"type": "text", "fields": map[string]any{"keyword": map[string]any{"type": "keyword"}}},
	"image":   map[string]any{"type": "keyword"},
}}

var esStudioMappings = map[string]any{"properties": map[string]any{
	"id": map[string]any{"type": "keyword"}, "name": shared.ESAutocompleteText(true),
	"image_url": map[string]any{"type": "keyword"}, "description": map[string]any{"type": "text"},
}}

var esFranchiseMappings = map[string]any{"properties": map[string]any{
	"id": map[string]any{"type": "keyword"}, "title": shared.ESAutocompleteText(true),
	"anime_count": map[string]any{"type": "integer"},
}}

// SyncElasticsearch syncs PostgreSQL data to Elasticsearch (HTTP handler).
func (h *Handler) SyncElasticsearch(w http.ResponseWriter, r *http.Request) {
	recreate := r.URL.Query().Get("recreate") != "false"
	jobLogger, runID := newOpLogger(r.Context(), "sync_elasticsearch")
	jobLogger.Info("started", "recreate", recreate)

	result, err := h.SyncES(r.Context(), jobLogger, recreate, nil, false)
	if err != nil {
		jobLogger.Error("sync failed", "error", err)
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Sync failed: %v", err))
		return
	}
	result["runId"] = runID
	jobLogger.Info("completed", "duration_ms", result["durationMs"])
	httputil.JSON(w, http.StatusOK, result)
}

// SyncES is the internal implementation callable from both the endpoint and the pipeline.
func (h *Handler) SyncES(ctx context.Context, jobLogger *slog.Logger, recreate bool, animeIds []int32, fullSync bool) (map[string]any, error) {
	isIncremental := len(animeIds) > 0 && !fullSync
	start := time.Now()

	if jobLogger == nil {
		jobLogger = logger.With("operation", "sync_elasticsearch_internal")
	}

	results := map[string]map[string]any{
		"anime":      {"indexedCount": 0, "failureCount": 0},
		"staff":      {"indexedCount": 0, "failureCount": 0},
		"studios":    {"indexedCount": 0, "failureCount": 0},
		"franchises": {"indexedCount": 0, "failureCount": 0},
	}

	type indexDef struct {
		name    string
		mapping map[string]any
	}
	indices := []indexDef{
		{"anime", esAnimeMappings}, {"staff", esStaffMappings},
		{"studios", esStudioMappings}, {"franchises", esFranchiseMappings},
	}

	if !isIncremental {
		for _, idx := range indices {
			h.createOrRecreateESIndex(jobLogger, idx.name, idx.mapping, recreate)
		}
	}

	// Index anime.
	{
		query := `SELECT anilist_id, COALESCE(NULLIF(title_english,''), title_romaji, title) as title,
			title_english, title_romaji, title_native, synonyms, cover_image, format,
			season_year, season, average_score, COALESCE(is_adult, false) as is_adult
			FROM anime`
		if isIncremental {
			query += fmt.Sprintf(" WHERE anilist_id = ANY('{%s}'::int[])", shared.JoinInts(animeIds))
		}
		query += " ORDER BY anilist_id"

		rows, err := h.PG.Query(ctx, query)
		if err == nil {
			var records []map[string]any
			for rows.Next() {
				var id int32
				var title, titleEng, titleRom, titleNat, covImg, format, season *string
				var synonyms []string
				var seasonYear *int32
				var avgScore *float64
				var isAdult bool
				if err := rows.Scan(&id, &title, &titleEng, &titleRom, &titleNat, &synonyms, &covImg,
					&format, &seasonYear, &season, &avgScore, &isAdult); err != nil {
					continue
				}
				// Build completion suggest input from all non-empty title variants.
				var suggestInput []string
				for _, s := range []*string{title, titleEng, titleRom, titleNat} {
					if s != nil && *s != "" {
						suggestInput = append(suggestInput, *s)
					}
				}
				for _, s := range synonyms {
					if s != "" {
						suggestInput = append(suggestInput, s)
					}
				}

				// Weight by average_score so popular titles rank higher.
				suggestWeight := 1
				if avgScore != nil && *avgScore > 0 {
					suggestWeight = int(*avgScore)
				}

				records = append(records, map[string]any{
					"anilist_id": id, "title": shared.Deref(title), "title_english": shared.Deref(titleEng),
					"title_romaji": shared.Deref(titleRom), "title_native": shared.Deref(titleNat),
					"synonyms": synonyms, "cover_image": shared.Deref(covImg),
					"format": shared.Deref(format), "season_year": shared.DerefInt(seasonYear),
					"season": shared.Deref(season), "average_score": shared.DerefFloat(avgScore),
					"is_adult": isAdult,
					"suggest":  map[string]any{"input": suggestInput, "weight": suggestWeight},
				})
			}
			rows.Close()

			if len(records) > 0 {
				indexed, failed := h.BulkIndexES("anime", records, func(r map[string]any) string {
					return fmt.Sprintf("%v", r["anilist_id"])
				})
				results["anime"]["indexedCount"] = indexed
				results["anime"]["failureCount"] = failed
				jobLogger.Info("indexed anime", "indexed_count", indexed, "failure_count", failed)
			}
		}
	}

	// Index staff.
	if !isIncremental || len(animeIds) > 0 {
		query := `SELECT staff_id, COALESCE(NULLIF(name_en,''), name_ja) as name,
			name_en, name_ja, image_large as image FROM staff`
		if isIncremental {
			query = fmt.Sprintf(`SELECT DISTINCT s.staff_id, COALESCE(NULLIF(s.name_en,''), s.name_ja) as name,
				s.name_en, s.name_ja, s.image_large as image
				FROM staff s JOIN anime_staff ast ON s.id=ast.staff_id
				JOIN anime a ON a.id=ast.anime_id WHERE a.anilist_id = ANY('{%s}'::int[])`, shared.JoinInts(animeIds))
		}
		query += " ORDER BY staff_id"

		rows, err := h.PG.Query(ctx, query)
		if err == nil {
			var records []map[string]any
			for rows.Next() {
				var id int32
				var name, nameEn, nameJa, image *string
				if err := rows.Scan(&id, &name, &nameEn, &nameJa, &image); err != nil {
					continue
				}
				records = append(records, map[string]any{
					"staff_id": id, "name": shared.Deref(name), "name_en": shared.Deref(nameEn),
					"name_ja": shared.Deref(nameJa), "image": shared.Deref(image),
				})
			}
			rows.Close()

			if len(records) > 0 {
				indexed, failed := h.BulkIndexES("staff", records, func(r map[string]any) string {
					return fmt.Sprintf("%v", r["staff_id"])
				})
				results["staff"]["indexedCount"] = indexed
				results["staff"]["failureCount"] = failed
				jobLogger.Info("indexed staff", "indexed_count", indexed, "failure_count", failed)
			}
		}
	}

	// Index studios (full sync only).
	if !isIncremental {
		rows, err := h.PG.Query(ctx, "SELECT id, name, image_url, description FROM studio ORDER BY id")
		if err == nil {
			var records []map[string]any
			for rows.Next() {
				var id int32
				var name string
				var imgURL, desc *string
				if err := rows.Scan(&id, &name, &imgURL, &desc); err != nil {
					continue
				}
				records = append(records, map[string]any{
					"id": id, "name": name, "image_url": shared.Deref(imgURL), "description": shared.Deref(desc),
				})
			}
			rows.Close()

			if len(records) > 0 {
				indexed, failed := h.BulkIndexES("studios", records, func(r map[string]any) string {
					return fmt.Sprintf("%v", r["id"])
				})
				results["studios"]["indexedCount"] = indexed
				results["studios"]["failureCount"] = failed
				jobLogger.Info("indexed studios", "indexed_count", indexed, "failure_count", failed)
			}
		}
	}

	// Index franchises (full sync only).
	if !isIncremental {
		rows, err := h.PG.Query(ctx, `
			SELECT f.id, f.title, COUNT(a.id) as anime_count
			FROM franchise f LEFT JOIN anime a ON a.franchise_id=f.id
			GROUP BY f.id, f.title ORDER BY anime_count DESC`)
		if err == nil {
			var records []map[string]any
			for rows.Next() {
				var id int32
				var title string
				var count int64
				if err := rows.Scan(&id, &title, &count); err != nil {
					continue
				}
				records = append(records, map[string]any{
					"id": id, "title": title, "anime_count": count,
				})
			}
			rows.Close()

			if len(records) > 0 {
				indexed, failed := h.BulkIndexES("franchises", records, func(r map[string]any) string {
					return fmt.Sprintf("%v", r["id"])
				})
				results["franchises"]["indexedCount"] = indexed
				results["franchises"]["failureCount"] = failed
				jobLogger.Info("indexed franchises", "indexed_count", indexed, "failure_count", failed)
			}
		}
	}

	totalIndexed := results["anime"]["indexedCount"].(int) + results["staff"]["indexedCount"].(int) +
		results["studios"]["indexedCount"].(int) + results["franchises"]["indexedCount"].(int)
	totalFailed := results["anime"]["failureCount"].(int) + results["staff"]["failureCount"].(int) +
		results["studios"]["failureCount"].(int) + results["franchises"]["failureCount"].(int)

	duration := time.Since(start)
	msg := fmt.Sprintf("Successfully synced %d documents from PostgreSQL to Elasticsearch", totalIndexed)
	if totalFailed > 0 {
		msg = fmt.Sprintf("Sync completed with some errors (%d indexed, %d failed)", totalIndexed, totalFailed)
	}

	return map[string]any{
		"success":    totalFailed == 0 && totalIndexed > 0,
		"message":    msg,
		"durationMs": duration.Milliseconds(),
		"summary":    map[string]any{"indexedCount": totalIndexed, "failureCount": totalFailed},
		"details":    results,
	}, nil
}

func (h *Handler) createOrRecreateESIndex(jobLogger *slog.Logger, name string, mapping map[string]any, recreate bool) {
	existsRes, err := h.ES.Indices.Exists([]string{name})
	if err != nil {
		return
	}
	_ = existsRes.Body.Close()

	if existsRes.StatusCode == 200 {
		if recreate {
			delRes, _ := h.ES.Indices.Delete([]string{name})
			if delRes != nil {
				_ = delRes.Body.Close()
			}
			jobLogger.Info("deleted existing index", "index", name)
		} else {
			return
		}
	}

	body := map[string]any{"settings": shared.ESIndexSettings, "mappings": mapping}
	bodyBytes, _ := json.Marshal(body)
	createRes, err := h.ES.Indices.Create(name, h.ES.Indices.Create.WithBody(strings.NewReader(string(bodyBytes))))
	if err == nil {
		_ = createRes.Body.Close()
		jobLogger.Info("created index", "index", name)
	}
}

// BulkIndexES indexes records into Elasticsearch in batches.
func (h *Handler) BulkIndexES(indexName string, records []map[string]any, getID func(map[string]any) string) (indexed, failed int) {
	for i := 0; i < len(records); i += esBatchSize {
		end := min(i+esBatchSize, len(records))
		batch := records[i:end]

		var buf bytes.Buffer
		for _, rec := range batch {
			meta := map[string]any{"index": map[string]any{"_index": indexName, "_id": getID(rec)}}
			metaBytes, _ := json.Marshal(meta)
			buf.Write(metaBytes)
			buf.WriteByte('\n')
			docBytes, _ := json.Marshal(rec)
			buf.Write(docBytes)
			buf.WriteByte('\n')
		}

		res, err := h.ES.Bulk(strings.NewReader(buf.String()))
		if err != nil {
			failed += len(batch)
			continue
		}

		var result struct {
			Errors bool `json:"errors"`
			Items  []struct {
				Index struct {
					Error *struct {
						Type   string `json:"type"`
						Reason string `json:"reason"`
					} `json:"error"`
				} `json:"index"`
			} `json:"items"`
		}
		_ = json.NewDecoder(res.Body).Decode(&result)
		_ = res.Body.Close()

		if result.Errors {
			for _, item := range result.Items {
				if item.Index.Error != nil {
					failed++
				} else {
					indexed++
				}
			}
		} else {
			indexed += len(batch)
		}
	}
	return
}
