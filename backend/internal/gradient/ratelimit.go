package gradient

import (
	"context"
	"log/slog"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// go-openai discards HTTP response headers on any non-2xx response: its
// sendRequest only calls SetHeader on success, and handleErrorResp
// returns an *openai.APIError with no header data. That means a 429's
// Retry-After and x-ratelimit-* reset hints — exactly the information we
// need to obey DO's dynamic per-token limit — never reach our code.
//
// rlTransport wraps the SDK's HTTP transport and snoops the response
// headers BEFORE the SDK gets a chance to drop them. On a 429 it records
// Retry-After (and a few rate-limit headers, for logging) into a
// rateLimitInfo the caller stashed on the request context. The caller
// then reads it after CreateChatCompletion returns an error and (a)
// honors the server-supplied wait and (b) logs what DO actually said.

type rlCtxKey struct{}

// rateLimitInfo carries the throttle hints captured from a 429 response
// back to the call site. One per Chat/Vision invocation — the caller
// allocates it, puts it on the request context, and reads it on error.
type rateLimitInfo struct {
	RetryAfter time.Duration // parsed Retry-After (0 = absent/unparseable)
	Raw        string        // compact "header=value" string for logging

	// DailyExhausted is set when a 429 carries
	// x-ratelimit-remaining-tokens-per-day=0 — the account's daily token
	// budget is spent. Unlike a per-minute throttle, this won't clear by
	// waiting 30/60/90s (the bucket only refills at DO's daily reset). The
	// caller uses it to log the cause distinctly; the actual wait-until-
	// reset is handled by budgetGate, which observe() populates from the
	// same response header.
	DailyExhausted bool

	// Model is the model slug this call targeted. The caller sets it so
	// rlTransport can attribute the observed daily-budget headers to the
	// right per-model bucket (DO meters tokens-per-day per model, not
	// account-wide-across-models — see project memory).
	Model string
}

// withRateLimitInfo returns a context carrying info so rlTransport can
// populate it on a 429.
func withRateLimitInfo(ctx context.Context, info *rateLimitInfo) context.Context {
	return context.WithValue(ctx, rlCtxKey{}, info)
}

type rlTransport struct {
	base   http.RoundTripper
	budget *budgetGate // shared with the owning Client; may be nil in tests
}

func (t *rlTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	info, _ := req.Context().Value(rlCtxKey{}).(*rateLimitInfo)
	// Snoop the daily-budget gauge on EVERY response, attributed to the
	// call's model. DO includes the x-ratelimit-*-tokens-per-day headers on
	// 200s (and on daily-exhausted 429s) but omits them on per-minute-
	// throttle 429s, so a successful call is our most reliable read of how
	// much budget is left — exactly when we still have a chance to stop
	// before the bucket drains. See budgetGate.
	if t.budget != nil && info != nil {
		t.budget.observe(info.Model, resp.Header)
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		return resp, err
	}
	if info != nil {
		info.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
		info.Raw = summarizeRateLimitHeaders(resp.Header)
		info.DailyExhausted = dailyTokensExhausted(resp.Header)
	}
	return resp, err
}

// dailyBudgetFloor is the remaining-tokens-per-day level at or below which
// the budgetGate treats the account as effectively out of daily budget and
// parks calls until reset. Set roughly to one summary call's worth (prompt
// ~2.5k words + completion) so we stop before the last few doomed calls,
// not after they've already 429'd. DO's per-day cap on this account is
// 6,000,000 tokens, so this is a tiny fraction.
const dailyBudgetFloor = 5000

// budgetWakeJitter bounds the random extra delay added past the reset
// deadline so parked goroutines fan out over this window instead of
// stampeding the per-minute token bucket the instant the daily bucket
// refills.
const budgetWakeJitter = 60 * time.Second

// budgetResetLag / budgetResetRecheck guard against a clock-lag corner: DO
// occasionally keeps reporting a model exhausted for a brief window AFTER
// its UTC-midnight refill. An exhausted reading taken inside that window
// would otherwise push resetAt a full ~24h forward and park the next retry
// until tomorrow. Within budgetResetLag of a midnight boundary we instead
// schedule a short budgetResetRecheck wait, by which point the bucket has
// truly refilled.
const (
	budgetResetLag     = 10 * time.Minute
	budgetResetRecheck = 60 * time.Second
)

// reserveRecheck bounds how long a goroutine parked at a low-priority
// reserve floor (not a true daily exhaustion) sleeps before re-evaluating
// the floor. It exists so that when the reserve is released mid-day — e.g.
// the daily-rabbithole run finishes and calls MarkDailyRunComplete — the
// parked bulk job notices and reclaims the leftover budget within this
// interval, instead of idling all the way to the UTC-midnight reset. A true
// exhaustion ignores this and waits the full span to reset (only midnight
// refills the bucket, so polling sooner would be pointless).
//
// 5 minutes: the bulk job is a multi-hour batch, so reclaiming a few minutes
// late costs nothing, and re-deriving the floor from scratch each tick keeps
// the wake-up logic robust (it can't miss a release event the way a one-shot
// broadcast could). A var so tests can shorten it.
var reserveRecheck = 5 * time.Minute

// budgetGate tracks DO's per-day token budget, keyed by model. DO meters
// tokens-per-day per model, not account-wide-across-models (verified via
// headers — see project memory: llama3.3-70b=6M/day, others=5M/day, each an
// independent bucket), and the limits are shared across all API keys. The
// gate reads x-ratelimit-remaining-tokens-per-day off responses and lets
// callers park until the daily reset once a given model's bucket is spent.
// One gate per Client; safe for concurrent use.
//
// Per-model keying matters for model fail-over: draining llama's bucket
// must NOT park calls to nemotron/gpt-oss, so a caller can rotate to a
// model whose bucket still has headroom instead of waiting until midnight.
//
// Why a global wait instead of per-call fail-fast: when a model's daily
// bucket is empty, no amount of 30/60/90s retrying refills it (it only
// refills at the daily boundary), and DO stops sending the token header on
// per-minute 429s, so individual calls can't always tell they're doomed.
// Parking every in-flight goroutine for that model on one reset deadline
// turns thousands of wasted retry cycles into a single pause that lifts the
// moment the bucket refills.
type budgetGate struct {
	mu     sync.Mutex
	models map[string]*modelBudget

	// reserve is an extra floor, above dailyBudgetFloor, for a
	// low-priority client (the bulk summarize job) that should stop
	// draining a model's daily bucket while there is still budget left
	// for higher-priority callers — notably the daily-rabbithole run,
	// whose deep-dives lazily generate review summaries on the same
	// llama3.3-70b bucket via reviewsummary.Ensure. The bulk client is
	// constructed with reserve > 0 so it parks once remaining drops to
	// the reserve, leaving that cushion for the daily client (which uses
	// reserve=0, i.e. the bare dailyBudgetFloor). Per-client because each
	// Client owns its own gate; 0 = no reserve (default).
	reserve int
}

// floor is the remaining-tokens-per-day level at or below which this gate
// parks callers. It is the larger of the global dailyBudgetFloor and this
// client's reserve — but the reserve only applies while it still needs to
// protect today's higher-priority work. Once the daily-rabbithole run has
// completed for the current UTC day (MarkDailyRunComplete), there is no
// longer anything to reserve for, so the cushion is released back to the
// bare floor and the bulk job may drain whatever the daily run left unused.
// The release is keyed to the current UTC date, so it re-arms automatically
// at the next midnight — before the next day's daily run fires.
func (g *budgetGate) floor() int {
	if g.reserve > dailyBudgetFloor && !dailyRunCompletedToday() {
		return g.reserve
	}
	return dailyBudgetFloor
}

const dailyDateLayout = "2006-01-02"

// dailyRunState records the UTC date on which the daily-rabbithole run last
// finished, so reserved budget gates can release their cushion for the rest
// of that day. Process-global (not per-Client) so the daily scheduler can
// signal completion without holding a reference to the ephemeral bulk
// client that owns the reserved gate.
var dailyRunState struct {
	mu          sync.Mutex
	completedOn string // UTC date "2006-01-02"; "" = not yet completed
}

// MarkDailyRunComplete signals that the daily-rabbithole run finished for
// the current UTC day. Reserved budget gates consult this to release their
// cushion (see budgetGate.floor): once daily is done, its lazy review
// summaries are done too, so the bulk job may use the remaining budget.
func MarkDailyRunComplete() {
	dailyRunState.mu.Lock()
	dailyRunState.completedOn = time.Now().UTC().Format(dailyDateLayout)
	dailyRunState.mu.Unlock()
}

func dailyRunCompletedToday() bool {
	dailyRunState.mu.Lock()
	defer dailyRunState.mu.Unlock()
	return dailyRunState.completedOn == time.Now().UTC().Format(dailyDateLayout)
}

// modelBudget is one model's last-seen daily-token gauge.
type modelBudget struct {
	remaining int       // last-seen tokens-per-day remaining; -1 = unknown
	resetAt   time.Time // next UTC-midnight reset (the header's reset value is unreliable)
}

func newBudgetGate(reserve int) *budgetGate {
	return &budgetGate{models: map[string]*modelBudget{}, reserve: reserve}
}

// observe records the daily-remaining gauge for model from a response's
// headers. An empty model, or an absent/unparseable header, leaves prior
// readings untouched. When a reading is captured it also (re)computes
// resetAt as the next UTC midnight, since DO's
// x-ratelimit-reset-tokens-per-day is unreliable (observed to return 0) and
// the bucket is known to refill at UTC midnight.
func (g *budgetGate) observe(model string, h http.Header) {
	if model == "" {
		return
	}
	v := strings.TrimSpace(h.Get("X-Ratelimit-Remaining-Tokens-Per-Day"))
	if v == "" {
		return
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return
	}
	g.mu.Lock()
	mb := g.models[model]
	if mb == nil {
		mb = &modelBudget{}
		g.models[model] = mb
	}
	mb.remaining = n
	mb.resetAt = budgetResetAfter(time.Now(), n)
	g.mu.Unlock()
}

// awaitBudget blocks until model's daily bucket is expected to have refilled
// when its last-seen remaining is at or below dailyBudgetFloor; otherwise
// returns immediately (including when the model has never been observed).
// Returns ctx.Err() if the context is cancelled while waiting. After a wait
// completes (or the reset has already passed) the model's gauge is marked
// unknown so the next response re-reads the fresh budget.
func (g *budgetGate) awaitBudget(ctx context.Context, lg *slog.Logger, model string) error {
	g.mu.Lock()
	mb := g.models[model]
	rem := -1
	var resetAt time.Time
	if mb != nil {
		rem, resetAt = mb.remaining, mb.resetAt
	}
	g.mu.Unlock()

	floor := g.floor()
	if rem < 0 || rem > floor {
		return nil
	}
	wait := time.Until(resetAt)
	if wait <= 0 {
		g.clearGauge(model)
		return nil
	}
	// Spread wake-ups across a short window past the reset so the (possibly
	// many) parked goroutines don't all fire at the exact same instant and
	// immediately trip the per-minute token bucket.
	deadline := resetAt.Add(time.Duration(rand.Int63n(int64(budgetWakeJitter))))
	wait = time.Until(deadline)
	if lg == nil {
		lg = logger
	}
	// A reserve back-off (parked above the bare floor) can be lifted before
	// reset when the reserve is released, so it re-checks periodically; a
	// true exhaustion can only clear at the midnight refill, so it waits the
	// whole span.
	reserveBackoff := rem > dailyBudgetFloor
	msg := "gradient daily token budget exhausted; pausing until reset"
	if reserveBackoff {
		msg = "gradient daily budget below reserve; pausing (will resume early if reserve is released) "
	}
	lg.Warn(msg,
		"model", model,
		"remaining", rem,
		"floor", floor,
		"reserve", g.reserve,
		"reset_at", resetAt.Format(time.RFC3339),
		"wait", wait,
	)
	for {
		if !time.Now().Before(deadline) {
			g.clearGauge(model)
			return nil
		}
		// Reserve released since we parked (e.g. daily finished)? Our
		// last-seen remaining now clears the lowered floor, so resume and let
		// the next live call re-read the real budget. We deliberately don't
		// clearGauge here: the upcoming request's response refreshes it.
		if reserveBackoff && rem > g.floor() {
			lg.Info("gradient reserve released; resuming before daily reset",
				"model", model, "remaining", rem)
			return nil
		}
		sleep := time.Until(deadline)
		if reserveBackoff && sleep > reserveRecheck {
			sleep = reserveRecheck
		}
		t := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// clearGauge resets a model's remaining reading to "unknown" so the next
// observed response re-establishes the real budget after a reset.
func (g *budgetGate) clearGauge(model string) {
	g.mu.Lock()
	if mb := g.models[model]; mb != nil {
		mb.remaining = -1
	}
	g.mu.Unlock()
}

// budgetResetAfter returns when a model's daily bucket should next be
// treated as refilled, given the current time and the just-observed
// remaining count. Normally that's the next UTC midnight; but an exhausted
// reading taken within budgetResetLag of a midnight boundary schedules a
// brief budgetResetRecheck instead of a full-day park (see those consts).
func budgetResetAfter(now time.Time, remaining int) time.Time {
	u := now.UTC()
	if remaining <= dailyBudgetFloor && u.Sub(startOfUTCDay(u)) < budgetResetLag {
		return u.Add(budgetResetRecheck)
	}
	return nextUTCMidnight(u)
}

// startOfUTCDay returns midnight UTC of the day containing t.
func startOfUTCDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// nextUTCMidnight returns the start of the next UTC day after now.
func nextUTCMidnight(now time.Time) time.Time {
	return startOfUTCDay(now).Add(24 * time.Hour)
}

// parseRetryAfter handles both forms allowed by RFC 7231: an integer
// seconds count ("Retry-After: 30") or an HTTP-date. Returns 0 when
// absent or unparseable.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// dailyTokensExhausted reports whether a 429 response indicates the
// account's per-day token budget is spent, i.e.
// x-ratelimit-remaining-tokens-per-day is present and parses to 0.
// Returns false when the header is absent or unparseable so we don't
// misclassify an ordinary per-minute throttle as a daily exhaustion.
func dailyTokensExhausted(h http.Header) bool {
	v := strings.TrimSpace(h.Get("X-Ratelimit-Remaining-Tokens-Per-Day"))
	if v == "" {
		return false
	}
	n, err := strconv.Atoi(v)
	return err == nil && n <= 0
}

// summarizeRateLimitHeaders builds a compact, log-friendly string of the
// throttle-relevant headers DO returns. Names vary across
// OpenAI-compatible providers (some use x-ratelimit-*, some ratelimit-*),
// so we collect whatever is present.
func summarizeRateLimitHeaders(h http.Header) string {
	keys := []string{
		"Retry-After",
		"X-Ratelimit-Limit-Requests", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Reset-Requests",
		"X-Ratelimit-Limit-Tokens-Per-Minute", "X-Ratelimit-Remaining-Tokens-Per-Minute", "X-Ratelimit-Reset-Tokens-Per-Minute",
		"X-Ratelimit-Limit-Tokens-Per-Day", "X-Ratelimit-Remaining-Tokens-Per-Day", "X-Ratelimit-Reset-Tokens-Per-Day",
		"X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Tokens",
		"Ratelimit-Limit", "Ratelimit-Remaining", "Ratelimit-Reset",
	}
	var parts []string
	for _, k := range keys {
		if v := h.Get(k); v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, " ")
}
