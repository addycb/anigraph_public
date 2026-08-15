// Package synopsisadmin exposes the bulk synopsis-generation job as admin
// HTTP endpoints, so it can be triggered without docker exec:
//
//	POST /api/admin/synopsize         -> start a background run
//	GET  /api/admin/synopsize/status  -> current run status
//
// The job runs in a detached goroutine, so the POST returns 202
// immediately. Only one run is allowed at a time.
package synopsisadmin

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/synopsis"
)

var logger = logging.Component("admin_synopsize")

type Handler struct {
	deps *shared.Deps

	mu        sync.Mutex
	running   bool
	startedAt time.Time
	progress  *synopsis.Progress
	last      *runRecord
}

type runRecord struct {
	StartedAt  time.Time            `json:"started_at"`
	FinishedAt time.Time            `json:"finished_at"`
	Options    synopsis.BulkOptions `json:"options"`
	Result     *synopsis.BulkResult `json:"result,omitempty"`
	Error      string               `json:"error,omitempty"`
}

func NewHandler(deps *shared.Deps) *Handler { return &Handler{deps: deps} }

// Start kicks off a background synopsis run. Body is optional JSON:
//
//	{ "limit": 100, "force": true, "concurrency": 32, "anime_id": 123 }
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AnimeID     int    `json:"anime_id"`
		Limit       int    `json:"limit"`
		Force       bool   `json:"force"`
		Concurrency int    `json:"concurrency"`
		Model       string `json:"model"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	gc := gradient.NewClient()
	if !gc.Configured() {
		httputil.Error(w, http.StatusServiceUnavailable, "DO_GRADIENT_KEY not configured")
		return
	}

	opts := synopsis.BulkOptions{
		AnimeID:     body.AnimeID,
		Limit:       body.Limit,
		Force:       body.Force,
		Concurrency: body.Concurrency,
		Model:       body.Model,
	}

	h.mu.Lock()
	if h.running {
		started := h.startedAt
		h.mu.Unlock()
		httputil.Error(w, http.StatusConflict, "a synopsis run is already in progress (started "+started.Format(time.RFC3339)+")")
		return
	}
	prog := &synopsis.Progress{}
	h.running = true
	h.startedAt = time.Now()
	h.progress = prog
	h.mu.Unlock()

	go func() {
		rec := &runRecord{StartedAt: time.Now(), Options: opts}
		ctx := context.Background()
		res, err := synopsis.RunBulk(ctx, h.deps.PG, gc, opts, nil, prog)
		rec.FinishedAt = time.Now()
		if err != nil {
			rec.Error = err.Error()
			logger.Error("bulk synopsis failed", "error", err)
		} else {
			rec.Result = &res
		}
		h.mu.Lock()
		h.running = false
		h.progress = nil
		h.last = rec
		h.mu.Unlock()
	}()

	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"status":  "started",
		"message": "synopsis generation running in background; poll GET /api/admin/synopsize/status",
		"options": opts,
	})
}

// Status reports whether a run is in progress and the last run's result.
func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	resp := map[string]any{"running": h.running}
	if h.running {
		resp["started_at"] = h.startedAt
		resp["running_for_seconds"] = int(time.Since(h.startedAt).Seconds())
		if h.progress != nil {
			snap := h.progress.Snapshot()
			resp["progress"] = snap
			resp["rate_limited_count"] = snap.RateLimited
			if snap.LastRateLimitedAt != nil {
				resp["last_429_at"] = snap.LastRateLimitedAt
			}
		}
	}
	if h.last != nil {
		resp["last_run"] = h.last
	}
	httputil.JSON(w, http.StatusOK, resp)
}
