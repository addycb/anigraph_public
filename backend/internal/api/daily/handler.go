// Package daily exposes the read-only HTTP surface for the
// daily_rabbithole feature.
//
//	GET /api/daily/today      -> latest published artifact
//	GET /api/daily/{date}     -> specific date (YYYY-MM-DD)
//
// Reel mp4s and clip files are served as static assets at /daily/...
// and /sakuga/... by nginx; this handler only returns structured JSON.
package daily

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"anigraph/backend/internal/daily"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Handler holds the dependencies for the endpoints.
type Handler struct {
	pool *pgxpool.Pool
}

func NewHandler(pool *pgxpool.Pool) *Handler { return &Handler{pool: pool} }

// Artifact is the response shape. Date is YYYY-MM-DD; payload is the
// agent's structured output (thesis, picks, trace).
//
// {Reel,Poster}Available are computed at serve time based on the
// daily cleanup retention window: when an artifact's date is older
// than DAILY_FILE_RETENTION_DAYS, the underlying file is gone and
// the frontend should render a placeholder rather than a broken
// <video>/<img>. DB rows are kept longer (DAILY_METADATA_RETENTION_DAYS)
// so the structured payload still answers queries beyond the file window.
type Artifact struct {
	Date            string          `json:"date"`
	Kind            string          `json:"kind"`
	ReelPath        string          `json:"reel_path"`
	PosterPath      string          `json:"poster_path"`
	ReelAvailable   bool            `json:"reel_available"`
	PosterAvailable bool            `json:"poster_available"`
	Payload         json.RawMessage `json:"payload"`
	CreatedAt       time.Time       `json:"created_at"`
}

// markAvailability fills in {Reel,Poster}Available based on the
// artifact's date vs. the configured file retention window.
func markAvailability(a *Artifact, dateT time.Time) {
	cutoff := time.Now().UTC().AddDate(0, 0, -daily.FileRetentionDays())
	withinWindow := !dateT.Before(cutoff)
	a.PosterAvailable = withinWindow && a.PosterPath != ""
	a.ReelAvailable = withinWindow && a.ReelPath != ""
}

// Today returns the most recent (date DESC) artifact. 404 if no rows.
func (h *Handler) Today(w http.ResponseWriter, r *http.Request) {
	var a Artifact
	var dateT time.Time
	// reel_path is nullable (pair/path kinds have no MP4); scan into
	// a pointer and collapse to empty string for the JSON response.
	var reelPath *string
	// status='published' filter: the compute job writes rows with
	// status='pending' at 8am PST; the publish job flips them to
	// 'published' at 9am PST. The public-facing "today" must only
	// see published rows so the swap is clean.
	err := h.pool.QueryRow(r.Context(), `
		SELECT date, kind, reel_path, poster_path, payload, created_at
		FROM daily_artifact
		WHERE status = 'published'
		ORDER BY date DESC
		LIMIT 1
	`).Scan(&dateT, &a.Kind, &reelPath, &a.PosterPath, &a.Payload, &a.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "no daily artifact yet", http.StatusNotFound)
		} else {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	if reelPath != nil {
		a.ReelPath = *reelPath
	}
	a.Date = dateT.UTC().Format("2006-01-02")
	markAvailability(&a, dateT)
	writeJSON(w, a)
}

// ByDate returns a specific day's artifact. Path param is YYYY-MM-DD.
func (h *Handler) ByDate(w http.ResponseWriter, r *http.Request) {
	dateStr := chi.URLParam(r, "date")
	if _, err := time.Parse("2006-01-02", dateStr); err != nil {
		http.Error(w, "date must be YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	var a Artifact
	var dateT time.Time
	var reelPath *string
	err := h.pool.QueryRow(r.Context(), `
		SELECT date, kind, reel_path, poster_path, payload, created_at
		FROM daily_artifact
		WHERE date = $1 AND status = 'published'
		ORDER BY created_at DESC
		LIMIT 1
	`, dateStr).Scan(&dateT, &a.Kind, &reelPath, &a.PosterPath, &a.Payload, &a.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
		} else {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	if reelPath != nil {
		a.ReelPath = *reelPath
	}
	a.Date = dateT.UTC().Format("2006-01-02")
	markAvailability(&a, dateT)
	writeJSON(w, a)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(v)
}
