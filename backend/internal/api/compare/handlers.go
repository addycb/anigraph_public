package compare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/anime"
	"anigraph/backend/internal/api/graph"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("compare_api")

// MaxCompare bounds how many anime can be aggregated per request. Mirrors the
// UI cap so a bad caller can't fan us out into dozens of goroutines.
const MaxCompare = 4

type Handler struct {
	pg    *pgxpool.Pool
	anime *anime.Handler
	graph *graph.Handler
}

func NewHandler(pg *pgxpool.Pool, a *anime.Handler, g *graph.Handler) *Handler {
	return &Handler{pg: pg, anime: a, graph: g}
}

// Batch handles GET /api/compare?ids=1,2,3,4 — returns anime details, graphs,
// and relations for all ids in a single round-trip. Internally it fans out to
// the existing handlers in parallel and aggregates the `.data` payloads, so
// behaviour stays byte-identical to the per-id endpoints.
func (h *Handler) Batch(w http.ResponseWriter, r *http.Request) {
	ids := httputil.QueryCSVInts(r, "ids")
	if len(ids) == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": true,
			"data":    map[string]any{"anime": map[string]any{}, "graphs": map[string]any{}, "relations": map[string]any{}},
		})
		return
	}
	if len(ids) > MaxCompare {
		ids = ids[:MaxCompare]
	}

	ctx := r.Context()
	type result struct {
		id   int
		kind string
		data json.RawMessage
	}
	results := make(chan result, len(ids)*3)

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(3)
		go func(id int) {
			defer wg.Done()
			results <- result{id: id, kind: "anime", data: invoke(ctx, h.anime.GetByID, "id", id)}
		}(id)
		go func(id int) {
			defer wg.Done()
			results <- result{id: id, kind: "graph", data: invoke(ctx, h.graph.GetByAnimeID, "animeId", id)}
		}(id)
		go func(id int) {
			defer wg.Done()
			results <- result{id: id, kind: "relations", data: invoke(ctx, h.anime.Relations, "id", id)}
		}(id)
	}
	wg.Wait()
	close(results)

	animeMap := make(map[string]json.RawMessage, len(ids))
	graphMap := make(map[string]json.RawMessage, len(ids))
	relMap := make(map[string]json.RawMessage, len(ids))
	for res := range results {
		key := strconv.Itoa(res.id)
		switch res.kind {
		case "anime":
			animeMap[key] = res.data
		case "graph":
			graphMap[key] = res.data
		case "relations":
			relMap[key] = res.data
		}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": map[string]any{
			"anime":     animeMap,
			"graphs":    graphMap,
			"relations": relMap,
		},
	})
}

// SimilarOps handles GET /api/compare/similar-ops?ids=1,2,3,4 — returns the
// best OP-similarity match between every ordered pair of anime in the set.
// Replaces the previous N × opCount fan-out from the compare page.
func (h *Handler) SimilarOps(w http.ResponseWriter, r *http.Request) {
	ids := httputil.QueryCSVInts(r, "ids")
	if len(ids) < 2 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": true,
			"data":    map[string]any{"pairs": []any{}},
		})
		return
	}
	if len(ids) > MaxCompare {
		ids = ids[:MaxCompare]
	}

	// CTE resolves anilist_id → internal id once so both join sides are
	// constrained to the tiny target set up-front. DISTINCT ON over the
	// unordered pair (LEAST, GREATEST) picks the best similarity in either
	// direction — anime_similar_op is directional, so A→B and B→A can differ.
	rows, err := h.pg.Query(r.Context(), `
		WITH targets AS (
			SELECT id, anilist_id FROM anime WHERE anilist_id = ANY($1::int[])
		)
		SELECT DISTINCT ON (LEAST(a.anilist_id, b.anilist_id), GREATEST(a.anilist_id, b.anilist_id))
			a.anilist_id, b.anilist_id,
			so.op_number, so.similar_op_number, so.similarity
		FROM targets a
		JOIN anime_similar_op so ON so.anime_id = a.id
		JOIN targets b ON b.id = so.similar_anime_id
		WHERE a.anilist_id <> b.anilist_id
		ORDER BY LEAST(a.anilist_id, b.anilist_id),
		         GREATEST(a.anilist_id, b.anilist_id),
		         so.similarity DESC`, ids)
	if err != nil {
		httputil.DBError(w, err, "fetch compare similar ops")
		return
	}
	defer rows.Close()

	type pair struct {
		A          int     `json:"a"`
		B          int     `json:"b"`
		AOpNumber  int     `json:"aOpNumber"`
		BOpNumber  int     `json:"bOpNumber"`
		Similarity float64 `json:"similarity"`
	}

	pairs := make([]pair, 0)
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.A, &p.B, &p.AOpNumber, &p.BOpNumber, &p.Similarity); err != nil {
			continue
		}
		pairs = append(pairs, p)
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data":    map[string]any{"pairs": pairs},
	})
}

// invoke calls an existing chi handler with a synthetic URL-param context and
// returns the `.data` field of the JSON response. On any error we return JSON
// `null` so the client can render a partial result instead of failing the whole
// batch.
func invoke(ctx context.Context, handler http.HandlerFunc, paramKey string, id int) json.RawMessage {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(paramKey, strconv.Itoa(id))

	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(
		context.WithValue(ctx, chi.RouteCtxKey, rctx),
	)
	rec := httptest.NewRecorder()
	handler(rec, req)

	if rec.Code != http.StatusOK {
		logger.Debug("sub-handler non-OK", "param", paramKey, "id", id, "status", rec.Code)
		return json.RawMessage("null")
	}

	var parsed struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil || len(parsed.Data) == 0 {
		return json.RawMessage("null")
	}
	return parsed.Data
}
