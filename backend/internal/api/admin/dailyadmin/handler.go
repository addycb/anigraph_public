// Package dailyadmin exposes the Daily Rabbit Hole compute pipeline as
// admin HTTP endpoints, so a run can be triggered on demand without a
// docker exec of the cmd/daily-rabbithole CLI:
//
//	POST /api/admin/daily/run         -> start a background compute run
//	GET  /api/admin/daily/run/status  -> current/last run status
//
// The same pipeline also runs on the in-process scheduler (daily at
// 16:00 UTC, see internal/daily/schedule.go); this endpoint is the
// manual trigger for testing and backfills. A run can take a while
// (the scheduler allows it 30 minutes), so the POST detaches into a
// goroutine and returns 202 immediately. Only one run is allowed at a
// time, mirroring reviewsummaryadmin.
package dailyadmin

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/daily"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("admin_daily")

type Handler struct {
	deps *shared.Deps

	mu        sync.Mutex
	running   bool
	startedAt time.Time
	last      *runRecord
}

type runRecord struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Date       string    `json:"date"`
	Force      bool      `json:"force"`
	Publish    bool      `json:"publish"`
	Published  int64     `json:"published_rows,omitempty"`
	Error      string    `json:"error,omitempty"`
}

func NewHandler(deps *shared.Deps) *Handler { return &Handler{deps: deps} }

// Run kicks off a background Daily Rabbit Hole compute. Body is optional JSON:
//
//		{ "date": "2026-05-23", "force": true, "publish": true }
//
//	  - date:    UTC YYYY-MM-DD to compute (default: today UTC).
//	  - force:   overwrite an existing artifact for the date.
//	  - publish: after a successful compute, flip the date's pending rows to
//	    'published' so it shows on /api/daily immediately (the scheduler
//	    otherwise publishes at 17:00 UTC).
func (h *Handler) Run(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Date    string `json:"date"`
		Force   bool   `json:"force"`
		Publish bool   `json:"publish"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	opts := daily.Options{Force: body.Force}
	if body.Date != "" {
		t, err := time.Parse("2006-01-02", body.Date)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "date must be YYYY-MM-DD")
			return
		}
		opts.Date = t.UTC()
	}

	h.mu.Lock()
	if h.running {
		started := h.startedAt
		h.mu.Unlock()
		httputil.Error(w, http.StatusConflict, "a daily run is already in progress (started "+started.Format(time.RFC3339)+")")
		return
	}
	h.running = true
	h.startedAt = time.Now()
	h.mu.Unlock()

	dateLabel := "today"
	if !opts.Date.IsZero() {
		dateLabel = opts.Date.Format("2006-01-02")
	}

	// Detached context: the run outlives the HTTP request. Match the
	// scheduler's 30-minute budget for a single compute.
	go func() {
		rec := &runRecord{StartedAt: time.Now(), Date: dateLabel, Force: body.Force, Publish: body.Publish}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()

		if err := daily.RunOnce(ctx, h.deps.PG, opts); err != nil {
			rec.Error = err.Error()
			logger.Error("daily run failed", "date", dateLabel, "error", err)
		} else if body.Publish {
			// Publish the same date we computed (zero-time = today, which
			// matches RunOnce's default).
			if n, perr := daily.Publish(ctx, h.deps.PG, opts.Date); perr != nil {
				rec.Error = "compute ok but publish failed: " + perr.Error()
				logger.Error("daily publish failed", "date", dateLabel, "error", perr)
			} else {
				rec.Published = n
				logger.Info("daily run + publish done", "date", dateLabel, "published_rows", n)
			}
		} else {
			logger.Info("daily run done (pending; not published)", "date", dateLabel)
		}
		rec.FinishedAt = time.Now()

		h.mu.Lock()
		h.running = false
		h.last = rec
		h.mu.Unlock()
	}()

	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"status":  "started",
		"message": "daily compute running in background; poll GET /api/admin/daily/run/status",
		"date":    dateLabel,
		"force":   body.Force,
		"publish": body.Publish,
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
	}
	if h.last != nil {
		resp["last_run"] = h.last
	}
	httputil.JSON(w, http.StatusOK, resp)
}
