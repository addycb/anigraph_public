// Package textembedadmin exposes the dense "vibes" embedding backfill as
// admin HTTP endpoints, mirroring the other catalog bulk jobs:
//
//	POST /api/admin/embed-text         -> start a background backfill
//	POST /api/admin/embed-text/stop    -> gracefully stop the running backfill
//	GET  /api/admin/embed-text/status  -> current run status
//
// The job runs in a detached goroutine (the full catalog is ~159k items),
// so the POST returns 202 immediately. Only one run is allowed at a time.
// Stop cancels the run's context; the backfill commits the in-flight batch
// and exits, and because it skips already-embedded rows a later start
// resumes where it left off.
package textembedadmin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/openai"
	"anigraph/backend/internal/textembed"
)

var logger = logging.Component("admin_embed_text")

type Handler struct {
	deps *shared.Deps

	mu        sync.Mutex
	running   bool
	stopping  bool
	startedAt time.Time
	cancel    context.CancelFunc
	progress  *textembed.Progress // live counters for the in-flight run (nil when idle)
	last      *runRecord

	indexing  bool
	lastIndex *indexRecord
}

type indexRecord struct {
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt time.Time         `json:"finished_at"`
	Result     *textembed.Result `json:"result,omitempty"`
	Error      string            `json:"error,omitempty"`
}

type runRecord struct {
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt time.Time         `json:"finished_at"`
	Options    textembed.Options `json:"options"`
	Result     *textembed.Result `json:"result,omitempty"`
	Stopped    bool              `json:"stopped,omitempty"` // ended via Stop / context cancel
	Error      string            `json:"error,omitempty"`
}

func NewHandler(deps *shared.Deps) *Handler { return &Handler{deps: deps} }

// Start kicks off a background backfill run. Body is optional JSON:
//
//	{ "limit": 1000, "force": true, "batch_size": 256, "dims": 3072,
//	  "model": "text-embedding-3-large", "model_version": 1 }
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Limit        int    `json:"limit"`
		Force        bool   `json:"force"`
		BatchSize    int    `json:"batch_size"`
		Dims         int    `json:"dims"`
		Model        string `json:"model"`
		ModelVersion int    `json:"model_version"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	oa := openai.NewClient()
	if !oa.Configured() {
		httputil.Error(w, http.StatusServiceUnavailable, "OPENAI_API_KEY not configured")
		return
	}

	opts := textembed.Options{
		Limit:        body.Limit,
		Force:        body.Force,
		BatchSize:    body.BatchSize,
		Dims:         body.Dims,
		Model:        body.Model,
		ModelVersion: body.ModelVersion,
	}

	h.mu.Lock()
	if h.running {
		started := h.startedAt
		h.mu.Unlock()
		httputil.Error(w, http.StatusConflict, "a backfill run is already in progress (started "+started.Format(time.RFC3339)+")")
		return
	}
	prog := &textembed.Progress{}
	// Detached context: the run outlives the HTTP request, cancellable by Stop.
	ctx, cancel := context.WithCancel(context.Background())
	h.running = true
	h.stopping = false
	h.startedAt = time.Now()
	h.cancel = cancel
	h.progress = prog
	h.mu.Unlock()

	go func() {
		rec := &runRecord{StartedAt: time.Now(), Options: opts}
		res, err := textembed.RunBackfill(ctx, h.deps.PG, oa, opts, prog)
		rec.FinishedAt = time.Now()
		rec.Result = &res
		switch {
		case errors.Is(err, context.Canceled):
			rec.Stopped = true
			logger.Info("backfill stopped", "ok", res.OK, "candidates", res.Candidates)
		case err != nil:
			rec.Error = err.Error()
			logger.Error("backfill failed", "error", err)
		default:
			logger.Info("backfill complete", "ok", res.OK, "candidates", res.Candidates)
		}
		h.mu.Lock()
		h.running = false
		h.stopping = false
		h.cancel = nil
		h.progress = nil
		h.last = rec
		h.mu.Unlock()
		cancel() // release the context's resources
	}()

	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"status":  "started",
		"message": "backfill running in background; poll GET /api/admin/embed-text/status, stop via POST /api/admin/embed-text/stop",
		"options": opts,
	})
}

// Stop requests a graceful stop of the in-flight run. The backfill commits
// its current batch and exits; resume by calling Start again (already-
// embedded rows are skipped).
func (h *Handler) Stop(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if !h.running || h.cancel == nil {
		h.mu.Unlock()
		httputil.Error(w, http.StatusConflict, "no backfill run is in progress")
		return
	}
	h.stopping = true
	cancel := h.cancel
	h.mu.Unlock()

	cancel()
	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"status":  "stopping",
		"message": "stop requested; the current batch will finish and commit, then the run exits",
	})
}

// IndexES copies the embedded vectors from Postgres into the ES anime
// index (field text_embedding) so vibes search can run kNN. Runs in the
// background; idempotent, so safe to re-run after each backfill. Body
// optional: { "batch_size": 256 }.
func (h *Handler) IndexES(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BatchSize int `json:"batch_size"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	h.mu.Lock()
	if h.indexing {
		h.mu.Unlock()
		httputil.Error(w, http.StatusConflict, "an ES index run is already in progress")
		return
	}
	h.indexing = true
	h.mu.Unlock()

	go func() {
		rec := &indexRecord{StartedAt: time.Now()}
		res, err := textembed.IndexToES(context.Background(), h.deps.PG, h.deps.ES, body.BatchSize)
		rec.FinishedAt = time.Now()
		rec.Result = &res
		if err != nil {
			rec.Error = err.Error()
			logger.Error("es index failed", "error", err)
		} else {
			logger.Info("es index complete", "ok", res.OK, "failed", res.Failed)
		}
		h.mu.Lock()
		h.indexing = false
		h.lastIndex = rec
		h.mu.Unlock()
	}()

	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"status":  "started",
		"message": "indexing vectors into ES; poll GET /api/admin/embed-text/status",
	})
}

// Status reports whether a run is in progress and the last run's result.
func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	resp := map[string]any{"running": h.running}
	if h.running {
		resp["stopping"] = h.stopping
		resp["started_at"] = h.startedAt
		resp["running_for_seconds"] = int(time.Since(h.startedAt).Seconds())
		if h.progress != nil {
			snap := h.progress.Snapshot()
			resp["progress"] = snap
		}
	}
	if h.last != nil {
		resp["last_run"] = h.last
	}
	resp["indexing"] = h.indexing
	if h.lastIndex != nil {
		resp["last_index_run"] = h.lastIndex
	}
	httputil.JSON(w, http.StatusOK, resp)
}
