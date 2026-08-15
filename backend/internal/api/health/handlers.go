package health

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type Handler struct {
	pg    *pgxpool.Pool
	es    *elasticsearch.Client
	neo4j neo4j.DriverWithContext
}

func NewHandler(pg *pgxpool.Pool, es *elasticsearch.Client, n4j neo4j.DriverWithContext) *Handler {
	return &Handler{pg: pg, es: es, neo4j: n4j}
}

// Health returns a simple ok status.
func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
