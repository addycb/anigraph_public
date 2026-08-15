package retry

import (
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"time"
)

// PermanentError wraps an error that should not be retried.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent marks an error as non-retryable.
func Permanent(err error) error { return &PermanentError{Err: err} }

// RateLimitError wraps an error that should be retried with extra-long
// backoff because it indicates per-window throttling (e.g. HTTP 429).
// Standard exponential from BaseDelay (~1s) is far too short for a
// per-minute rate bucket and will spend the entire retry budget against
// the same depleted bucket. When Do() sees this type, it switches to
// RateLimitDelay for the next attempt's wait. Optional RetryAfter
// honors a server-supplied delay.
type RateLimitError struct {
	Err        error
	RetryAfter time.Duration // 0 = use Config.RateLimitDelay
}

func (e *RateLimitError) Error() string { return e.Err.Error() }
func (e *RateLimitError) Unwrap() error { return e.Err }

// RateLimited marks an error as a rate-limit signal. Optional
// retryAfter (e.g. parsed from a Retry-After header) overrides the
// default RateLimitDelay for the next retry.
func RateLimited(err error, retryAfter time.Duration) error {
	return &RateLimitError{Err: err, RetryAfter: retryAfter}
}

// Config controls retry behavior.
type Config struct {
	MaxAttempts    int           // Total attempts (including the first).
	BaseDelay      time.Duration // Initial backoff delay for ordinary transient errors.
	RateLimitDelay time.Duration // Initial backoff delay when the previous error was a RateLimitError (0 = use BaseDelay).
	MaxDelay       time.Duration // Upper bound on any computed backoff delay (0 = no cap).
	Jitter         bool          // Add random jitter up to 50% of the delay.
	LogFunc        func(format string, args ...any)
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig(maxAttempts int) Config {
	return Config{
		MaxAttempts: maxAttempts,
		BaseDelay:   1 * time.Second,
		Jitter:      true,
	}
}

// backoff computes the delay for the given attempt (0-indexed, where 0 is the first retry).
func (c Config) backoff(attempt int) time.Duration {
	return c.backoffFrom(c.BaseDelay, attempt)
}

// backoffFrom computes exponential backoff from an explicit base delay.
// Used to pick a longer base when the previous error was rate-limit.
func (c Config) backoffFrom(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		base = c.BaseDelay
	}
	d := base * (1 << uint(attempt))
	if c.MaxDelay > 0 && d > c.MaxDelay {
		d = c.MaxDelay
	}
	if c.Jitter && d > 0 {
		d += time.Duration(rand.Int63n(int64(d / 2)))
	}
	return d
}

func (c Config) logf(format string, args ...any) {
	if c.LogFunc != nil {
		c.LogFunc(format, args...)
	}
}

// Do retries fn until it succeeds or attempts are exhausted.
// fn receives the attempt number (0-based). If fn returns a non-nil error,
// Do waits with exponential backoff before retrying. A RateLimitError
// switches the next attempt to RateLimitDelay (or the error's
// RetryAfter, if set) instead of BaseDelay — necessary because 1-2s
// retries against a per-minute rate bucket guarantee all retries land
// in the same depleted window.
func Do(cfg Config, fn func(attempt int) error) error {
	var (
		lastErr       error
		lastRateLimit *RateLimitError
	)
	for attempt := range cfg.MaxAttempts {
		if attempt > 0 {
			var wait time.Duration
			switch {
			case lastRateLimit != nil && lastRateLimit.RetryAfter > 0:
				// Server-supplied wait; add a touch of jitter so concurrent
				// callers don't all thunder back at the exact same moment.
				wait = lastRateLimit.RetryAfter
				if cfg.Jitter {
					wait += time.Duration(rand.Int63n(int64(wait / 4)))
				}
			case lastRateLimit != nil:
				wait = cfg.backoffFrom(cfg.RateLimitDelay, attempt-1)
			default:
				wait = cfg.backoff(attempt - 1)
			}
			reason := "transient"
			if lastRateLimit != nil {
				reason = "rate-limited"
			}
			cfg.logf("retry %d/%d in %v (%s)...", attempt+1, cfg.MaxAttempts, wait, reason)
			time.Sleep(wait)
		}
		lastErr = fn(attempt)
		if lastErr == nil {
			return nil
		}
		var perm *PermanentError
		if errors.As(lastErr, &perm) {
			return perm.Err
		}
		var rl *RateLimitError
		if errors.As(lastErr, &rl) {
			lastRateLimit = rl
		} else {
			lastRateLimit = nil
		}
	}
	return fmt.Errorf("failed after %d attempts: %w", cfg.MaxAttempts, lastErr)
}

// IsRetryableHTTPStatus returns true for status codes that typically warrant a retry.
func IsRetryableHTTPStatus(code int) bool {
	return code == 429 || code == 502 || code == 503 || code == 504
}

// RetryAfterDelay parses the Retry-After header and returns the wait duration.
// Falls back to fallback if the header is missing or unparseable.
func RetryAfterDelay(resp *http.Response, fallback time.Duration) time.Duration {
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		var seconds int
		if n, err := fmt.Sscan(ra, &seconds); n == 1 && err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	return fallback
}
