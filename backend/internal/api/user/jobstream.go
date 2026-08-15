package user

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"anigraph/backend/internal/api/middleware"
)

// JobEvent is sent to SSE subscribers when a refresh job changes state.
type JobEvent struct {
	JobType   string `json:"jobType"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	ScopeKey  string `json:"scopeKey,omitempty"`
	Timestamp int64  `json:"ts"`
}

// jobSubscribers manages per-user SSE subscriber channels.
type jobSubscribers struct {
	mu   sync.Mutex
	subs map[string]map[chan JobEvent]struct{} // userID -> set of channels
}

func newJobSubscribers() *jobSubscribers {
	return &jobSubscribers{
		subs: make(map[string]map[chan JobEvent]struct{}),
	}
}

func (s *jobSubscribers) subscribe(userID string) chan JobEvent {
	ch := make(chan JobEvent, 16)
	s.mu.Lock()
	if s.subs[userID] == nil {
		s.subs[userID] = make(map[chan JobEvent]struct{})
	}
	s.subs[userID][ch] = struct{}{}
	s.mu.Unlock()
	return ch
}

func (s *jobSubscribers) unsubscribe(userID string, ch chan JobEvent) {
	s.mu.Lock()
	if m, ok := s.subs[userID]; ok {
		delete(m, ch)
		if len(m) == 0 {
			delete(s.subs, userID)
		}
	}
	s.mu.Unlock()
}

func (s *jobSubscribers) publish(userID string, ev JobEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for ch := range s.subs[userID] {
		select {
		case ch <- ev:
		default:
			// slow consumer, drop event (they'll get next one)
		}
	}
}

// publishJobEvent broadcasts a job state change to any connected SSE clients.
func (h *Handler) publishJobEvent(userID, jobType, status, scopeKey, errMsg string) {
	if h.subs == nil {
		return
	}
	h.subs.publish(userID, JobEvent{
		JobType:   jobType,
		Status:    status,
		Error:     errMsg,
		ScopeKey:  scopeKey,
		Timestamp: time.Now().UnixMilli(),
	})
}

// JobEvents is the SSE endpoint: GET /api/user/job-events
func (h *Handler) JobEvents(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx

	// Send current job states as the initial event.
	initial, err := h.currentJobStates(r.Context(), userID)
	if err != nil {
		logger.Error("sse: fetch initial job states", "error", err)
	} else {
		if err := writeSSE(w, "init", initial); err != nil {
			logger.Debug("sse: write initial event", "error", err)
			return
		}
		flusher.Flush()
	}

	// Subscribe to live updates.
	ch := h.subs.subscribe(userID)
	defer h.subs.unsubscribe(userID, ch)

	// Heartbeat to detect dead connections.
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			if err := writeSSE(w, "job", ev); err != nil {
				logger.Debug("sse: write job event", "error", err)
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprintf(w, ": heartbeat\n\n"); err != nil {
				logger.Debug("sse: write heartbeat", "error", err)
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Handler) currentJobStates(ctx context.Context, userID string) ([]JobEvent, error) {
	rows, err := h.pg.Query(ctx, `
		SELECT job_type, status, COALESCE(error, ''), scope_key
		FROM user_refresh_job
		WHERE user_id = $1::uuid`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []JobEvent
	for rows.Next() {
		var ev JobEvent
		if err := rows.Scan(&ev.JobType, &ev.Status, &ev.Error, &ev.ScopeKey); err != nil {
			return nil, err
		}
		ev.Timestamp = time.Now().UnixMilli()
		events = append(events, ev)
	}
	return events, rows.Err()
}

func writeSSE(w http.ResponseWriter, event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	return err
}
