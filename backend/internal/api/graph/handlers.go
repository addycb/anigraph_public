package graph

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("graph_api")

type Handler struct {
	pg *pgxpool.Pool
}

func NewHandler(pg *pgxpool.Pool) *Handler {
	return &Handler{pg: pg}
}

// GetByAnimeID handles GET /api/graph/{animeId} — returns precomputed graph data.
func (h *Handler) GetByAnimeID(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "animeId")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID")
		return
	}

	// Scan as raw bytes to skip JSON parse + re-marshal.
	var graphJSON []byte
	err = h.pg.QueryRow(r.Context(),
		"SELECT graph_data::text FROM anime_graph_cache WHERE anilist_id = $1", anilistID).Scan(&graphJSON)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Graph not found for this anime. It may not have been computed yet.")
		return
	}
	if err != nil {
		logger.Error("graph cache lookup failed", "anime_id", anilistID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch graph data")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `{"success":true,"data":%s,"cached":true}`, graphJSON)
}
