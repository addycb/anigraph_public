package franchise

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	oaiClient "anigraph/backend/internal/openai"
)

var logger = logging.Component("admin_franchise")

func newOpLogger(ctx context.Context, operation string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{"operation", operation, "run_id", runID}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// Handler holds dependencies for franchise admin endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates a franchise admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

// GenerateFranchises generates franchises from anime relations using Union-Find.
func (h *Handler) GenerateFranchises(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	skipAI := r.URL.Query().Get("skipAI") == "true"
	jobLogger, runID := newOpLogger(ctx, "generate_franchises")
	jobLogger.Info("started", "skip_ai", skipAI)

	rows, err := h.PG.Query(ctx, `
		SELECT a1.anilist_id, a2.anilist_id, ar.relation_type
		FROM anime_relation ar
		JOIN anime a1 ON a1.id = ar.anime_id
		JOIN anime a2 ON a2.id = ar.related_anime_id
		ORDER BY a1.anilist_id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	type relation struct {
		sourceID, targetID int32
		relType            string
	}
	var relations []relation
	for rows.Next() {
		var r relation
		if err := rows.Scan(&r.sourceID, &r.targetID, &r.relType); err == nil {
			relations = append(relations, r)
		}
	}

	if len(relations) == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": "No relations found.", "runId": runID, "franchiseCount": 0, "durationMs": time.Since(start).Milliseconds()})
		return
	}

	uf := newUnionFind()
	for _, rel := range relations {
		if rel.relType == "CHARACTER" || rel.relType == "OTHER" {
			continue
		}
		uf.union(rel.sourceID, rel.targetID)
	}

	components := map[int32][]int32{}
	for id := range uf.parent {
		root := uf.find(id)
		components[root] = append(components[root], id)
	}

	var franchiseGroups [][]int32
	for _, ids := range components {
		if len(ids) >= 2 {
			franchiseGroups = append(franchiseGroups, ids)
		}
	}

	jobLogger.Info("franchise groups identified", "group_count", len(franchiseGroups), "relation_count", len(relations))

	_, _ = h.PG.Exec(ctx, "UPDATE anime SET franchise_id = NULL")
	_, _ = h.PG.Exec(ctx, "DELETE FROM franchise")

	var openaiC *oaiClient.Client
	if !skipAI {
		openaiC = oaiClient.NewClient()
	}

	created := 0
	for _, group := range franchiseGroups {
		titleRows, err := h.PG.Query(ctx, `
			SELECT anilist_id, COALESCE(title_english, ''), COALESCE(title_romaji, ''), COALESCE(title, '')
			FROM anime WHERE anilist_id = ANY($1)`, group)
		if err != nil {
			continue
		}

		var titles []string
		for titleRows.Next() {
			var id int32
			var eng, rom, title string
			if err := titleRows.Scan(&id, &eng, &rom, &title); err == nil {
				t := eng
				if t == "" {
					t = rom
				}
				if t == "" {
					t = title
				}
				if t != "" {
					titles = append(titles, t)
				}
			}
		}
		titleRows.Close()

		if len(titles) == 0 {
			continue
		}

		name := determineFranchiseName(ctx, openaiC, titles)
		if name == "" {
			name = titles[0]
		}

		var franchiseID int32
		err = h.PG.QueryRow(ctx, `
			INSERT INTO franchise (title) VALUES ($1)
			ON CONFLICT (title) DO UPDATE SET title = EXCLUDED.title
			RETURNING id`, name).Scan(&franchiseID)
		if err != nil {
			jobLogger.Error("franchise insert failed", "title", name, "error", err)
			continue
		}

		_, err = h.PG.Exec(ctx,
			"UPDATE anime SET franchise_id = $1 WHERE anilist_id = ANY($2)",
			franchiseID, group)
		if err != nil {
			jobLogger.Error("franchise anime update failed", "franchise_id", franchiseID, "error", err)
			continue
		}

		created++

		if openaiC != nil {
			time.Sleep(oaiClient.RateLimitDelay)
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "franchise_count", created, "group_count", len(franchiseGroups), "duration_ms", duration.Milliseconds())

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":        true,
		"message":        fmt.Sprintf("Generated %d franchises", created),
		"runId":          runID,
		"franchiseCount": created,
		"groupCount":     len(franchiseGroups),
		"durationMs":     duration.Milliseconds(),
	})
}

// RenameFranchises renames existing franchises using AI.
func (h *Handler) RenameFranchises(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "rename_franchises")
	jobLogger.Info("started")

	openaiC := oaiClient.NewClient()
	if openaiC == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "OpenAI not configured")
		return
	}

	rows, err := h.PG.Query(ctx, `
		SELECT f.id, f.title, array_agg(COALESCE(a.title_english, a.title_romaji, a.title))
		FROM franchise f
		JOIN anime a ON a.franchise_id = f.id
		GROUP BY f.id, f.title
		ORDER BY f.id`)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Query failed: %v", err))
		return
	}
	defer rows.Close()

	renamed := 0
	for rows.Next() {
		var id int32
		var currentTitle string
		var titles []string
		if err := rows.Scan(&id, &currentTitle, &titles); err != nil {
			continue
		}

		if len(titles) < 2 {
			continue
		}

		name := determineFranchiseName(ctx, openaiC, titles)
		if name != "" && name != currentTitle {
			_, err := h.PG.Exec(ctx, "UPDATE franchise SET title = $1 WHERE id = $2", name, id)
			if err == nil {
				renamed++
				jobLogger.Info("franchise renamed", "franchise_id", id, "from", currentTitle, "to", name)
			}
		}

		time.Sleep(oaiClient.RateLimitDelay)
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "franchise_count", renamed, "duration_ms", duration.Milliseconds())
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":        true,
		"message":        fmt.Sprintf("Renamed %d franchises", renamed),
		"runId":          runID,
		"franchiseCount": renamed,
		"durationMs":     duration.Milliseconds(),
	})
}

// GenerateRecommendations runs the Go recommendations binary.
func (h *Handler) GenerateRecommendations(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	jobLogger, runID := newOpLogger(r.Context(), "generate_recommendations")
	jobLogger.Info("started")

	dataDir := "/app/data/neo4j_import"
	incremental := r.URL.Query().Get("incremental") == "true"

	var lastMsg string
	err := h.RecommendationsSvc.RunComputeRecommendations(r.Context(), dataDir, "", incremental, 0, func(line string) {
		lastMsg = line
		jobLogger.Info("recommendations progress", "line", line)
	})
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed: %v", err))
		return
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "Recommendations generated",
		"runId":      runID,
		"lastMsg":    lastMsg,
		"durationMs": duration.Milliseconds(),
	})
}

// Union-Find data structure for franchise grouping.
type unionFind struct {
	parent map[int32]int32
	rank   map[int32]int32
}

func newUnionFind() *unionFind {
	return &unionFind{
		parent: make(map[int32]int32),
		rank:   make(map[int32]int32),
	}
}

func (uf *unionFind) find(x int32) int32 {
	if _, ok := uf.parent[x]; !ok {
		uf.parent[x] = x
		uf.rank[x] = 0
	}
	if uf.parent[x] != x {
		uf.parent[x] = uf.find(uf.parent[x])
	}
	return uf.parent[x]
}

func (uf *unionFind) union(x, y int32) {
	rx, ry := uf.find(x), uf.find(y)
	if rx == ry {
		return
	}
	if uf.rank[rx] < uf.rank[ry] {
		uf.parent[rx] = ry
	} else if uf.rank[rx] > uf.rank[ry] {
		uf.parent[ry] = rx
	} else {
		uf.parent[ry] = rx
		uf.rank[rx]++
	}
}

func determineFranchiseName(ctx context.Context, openaiC *oaiClient.Client, titles []string) string {
	if openaiC != nil {
		result, err := openaiC.GenerateFranchiseName(ctx, titles)
		if err == nil && result != nil && result.Name != "" && result.Confidence > 0.5 {
			return result.Name
		}
		if err != nil {
			logger.Warn("franchise AI naming failed", "error", err)
		}
	}

	return findMostCommonPhrase(titles)
}

func findMostCommonPhrase(titles []string) string {
	if len(titles) == 0 {
		return ""
	}
	if len(titles) == 1 {
		return titles[0]
	}

	normalized := make([]string, len(titles))
	for i, t := range titles {
		normalized[i] = strings.ToLower(strings.TrimSpace(t))
	}

	type phraseScore struct {
		phrase   string
		coverage float64
		score    float64
	}
	var candidates []phraseScore

	for _, t := range normalized {
		words := strings.Fields(t)
		for start := 0; start < len(words); start++ {
			for end := start + 1; end <= len(words) && end-start <= 8; end++ {
				phrase := strings.Join(words[start:end], " ")
				if len(phrase) < 3 {
					continue
				}

				matching := 0
				for _, other := range normalized {
					if strings.Contains(other, phrase) {
						matching++
					}
				}

				coverage := float64(matching) / float64(len(titles))
				if coverage < 0.25 {
					continue
				}

				wordCount := float64(end - start)
				score := coverage * math.Sqrt(wordCount)
				candidates = append(candidates, phraseScore{phrase, coverage, score})
			}
		}
	}

	if len(candidates) == 0 {
		return titles[0]
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].score > candidates[j].score
	})

	return titleCase(candidates[0].phrase)
}

func titleCase(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		if len(w) > 0 {
			runes := []rune(w)
			runes[0] = unicode.ToUpper(runes[0])
			words[i] = string(runes)
		}
	}
	return strings.Join(words, " ")
}
