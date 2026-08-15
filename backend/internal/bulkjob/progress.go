// Package bulkjob holds shared plumbing for catalog-wide bulk jobs
// (synopsis generation, review summarization) that fan many Gradient
// calls out in parallel and surface live progress to an admin status
// endpoint. The per-job logic (candidate selection, the unit of work)
// stays in each domain package; only the progress/result bookkeeping —
// which was byte-identical across jobs — lives here.
package bulkjob

import (
	"sync"
	"time"
)

// Result summarizes a completed (or interrupted) bulk run.
type Result struct {
	Candidates  int           `json:"candidates"`
	OK          int           `json:"ok"`
	Failed      int           `json:"failed"`
	RateLimited int           `json:"rate_limited"` // subset of Failed exhausted by HTTP 429 backoff
	Elapsed     time.Duration `json:"-"`
	ElapsedMS   int64         `json:"elapsed_ms"`
}

// Progress is a live, concurrency-safe counter for an in-flight run.
// RunBulk updates it as work completes; a caller (e.g. the admin status
// endpoint) can hold a reference and read Snapshot() mid-run to surface
// rate-limit pressure without waiting for the run to finish. Pass nil to
// RunBulk if no live view is needed.
type Progress struct {
	mu                sync.Mutex
	ok                int
	failed            int
	rateLimited       int
	lastRateLimitedAt time.Time
}

// RecordOK bumps the success count.
func (p *Progress) RecordOK() {
	p.mu.Lock()
	p.ok++
	p.mu.Unlock()
}

// RecordFail bumps the failure count, separately tracking failures whose
// final error was a rate-limit (HTTP 429) exhaustion.
func (p *Progress) RecordFail(rateLimited bool) {
	p.mu.Lock()
	p.failed++
	if rateLimited {
		p.rateLimited++
		p.lastRateLimitedAt = time.Now()
	}
	p.mu.Unlock()
}

// Snapshot is a point-in-time, JSON-friendly view of a Progress.
type Snapshot struct {
	OK                int        `json:"ok"`
	Failed            int        `json:"failed"`
	RateLimited       int        `json:"rate_limited"`
	LastRateLimitedAt *time.Time `json:"last_rate_limited_at,omitempty"`
}

// Snapshot returns the current counters. Safe to call concurrently with
// the running job.
func (p *Progress) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Snapshot{OK: p.ok, Failed: p.failed, RateLimited: p.rateLimited}
	if !p.lastRateLimitedAt.IsZero() {
		t := p.lastRateLimitedAt
		s.LastRateLimitedAt = &t
	}
	return s
}
