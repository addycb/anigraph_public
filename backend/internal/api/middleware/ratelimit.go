package middleware

import (
	"sync"
	"time"

	"anigraph/backend/internal/logging"

	"golang.org/x/time/rate"
)

var rateLimitLogger = logging.Component("rate_limit")

// RateLimiter is an in-memory per-key rate limiter backed by
// golang.org/x/time/rate token buckets.
type RateLimiter struct {
	mu      sync.Mutex
	entries map[string]*limiterEntry
	stop    chan struct{}
}

type limiterEntry struct {
	limiter *rate.Limiter
	lastUse time.Time
	window  time.Duration
}

// NewRateLimiter creates a new in-memory rate limiter.
// A background goroutine periodically purges stale entries.
func NewRateLimiter() *RateLimiter {
	rl := &RateLimiter{
		entries: make(map[string]*limiterEntry),
		stop:    make(chan struct{}),
	}
	go rl.cleanup()
	return rl
}

// Stop shuts down the background cleanup goroutine.
func (rl *RateLimiter) Stop() {
	close(rl.stop)
}

func (rl *RateLimiter) cleanup() {
	for {
		rl.cleanupLoop()

		select {
		case <-rl.stop:
			return
		default:
			rateLimitLogger.Warn("cleanup loop restarting after panic")
			time.Sleep(time.Second)
		}
	}
}

func (rl *RateLimiter) cleanupLoop() {
	defer func() {
		if r := recover(); r != nil {
			rateLimitLogger.Error("cleanup loop panic", "panic", r)
		}
	}()

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			rl.mu.Lock()
			now := time.Now()
			for k, e := range rl.entries {
				// Keep entries for at least their full window: evicting
				// sooner hands back a full burst early. After one idle
				// window the bucket has refilled anyway, so eviction is
				// then behaviorally invisible.
				idleTTL := max(e.window, 10*time.Minute)
				if now.Sub(e.lastUse) > idleTTL {
					delete(rl.entries, k)
				}
			}
			rl.mu.Unlock()
		case <-rl.stop:
			return
		}
	}
}

// Allow returns true if the request is within the rate limit.
// key is a unique identifier (e.g. "oauth-callback:<ip>").
// limit is the max requests per window.
// window is the time window duration.
func (rl *RateLimiter) Allow(key string, limit int, window time.Duration) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	e, ok := rl.entries[key]

	if !ok {
		r := rate.Limit(float64(limit) / window.Seconds())
		e = &limiterEntry{
			limiter: rate.NewLimiter(r, limit),
			lastUse: now,
			window:  window,
		}
		rl.entries[key] = e
	}

	e.lastUse = now
	return e.limiter.Allow()
}
