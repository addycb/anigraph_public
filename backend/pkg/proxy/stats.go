package proxy

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// Stats tracks request counts and rates.
type Stats struct {
	mu              sync.Mutex
	totalRequests   int64
	successRequests int64
	failedRequests  int64
	startTime       time.Time
	lastReportTime  time.Time
	lastReportCount int64
}

// NewStats creates a new Stats tracker.
func NewStats() *Stats {
	now := time.Now()
	return &Stats{startTime: now, lastReportTime: now}
}

// RecordSuccess increments total and success counters.
func (s *Stats) RecordSuccess() {
	s.mu.Lock()
	s.totalRequests++
	s.successRequests++
	s.mu.Unlock()
}

// RecordFailure increments total and failure counters.
func (s *Stats) RecordFailure() {
	s.mu.Lock()
	s.totalRequests++
	s.failedRequests++
	s.mu.Unlock()
}

// Report prints a summary line to stderr and resets the interval counter.
func (s *Stats) Report() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(s.startTime).Seconds()
	intervalReqs := s.totalRequests - s.lastReportCount
	intervalSecs := now.Sub(s.lastReportTime).Seconds()
	rps := 0.0
	if intervalSecs > 0 {
		rps = float64(intervalReqs) / intervalSecs
	}
	s.lastReportTime = now
	s.lastReportCount = s.totalRequests
	fmt.Fprintf(os.Stderr, "[stats] total=%d ok=%d fail=%d elapsed=%.0fs rps=%.1f\n",
		s.totalRequests, s.successRequests, s.failedRequests, elapsed, rps)
}

// GetStats returns cumulative counters and average requests/sec.
func (s *Stats) GetStats() (total, success, failed int64, reqPerSec float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	elapsed := time.Since(s.startTime).Seconds()
	if elapsed > 0 {
		reqPerSec = float64(s.totalRequests) / elapsed
	}
	return s.totalRequests, s.successRequests, s.failedRequests, reqPerSec
}

// GetIntervalStats returns requests and rate since the last call (or since creation).
func (s *Stats) GetIntervalStats() (intervalReqs int64, intervalReqPerSec float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(s.lastReportTime).Seconds()
	intervalReqs = s.totalRequests - s.lastReportCount
	if elapsed > 0 {
		intervalReqPerSec = float64(intervalReqs) / elapsed
	}
	s.lastReportTime = now
	s.lastReportCount = s.totalRequests
	return intervalReqs, intervalReqPerSec
}
