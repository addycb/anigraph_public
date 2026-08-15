package gradient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"30", 30 * time.Second},
		{"  45 ", 45 * time.Second},
		{"0", 0},
		{"-5", 0},
		{"not-a-number", 0},
	}
	for _, c := range cases {
		if got := parseRetryAfter(c.in); got != c.want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", c.in, got, c.want)
		}
	}

	// HTTP-date form: a few seconds in the future should parse to a
	// positive, sub-minute duration.
	future := time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(future); got <= 0 || got > 11*time.Second {
		t.Errorf("parseRetryAfter(httpdate ~10s) = %v, want (0,11s]", got)
	}
	// A past date yields 0 (don't wait).
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(past); got != 0 {
		t.Errorf("parseRetryAfter(past) = %v, want 0", got)
	}
}

// TestRLTransportCaptures429 verifies the transport snoops Retry-After
// off a 429 into the context-carried rateLimitInfo.
func TestRLTransportCaptures429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "42")
		w.Header().Set("X-Ratelimit-Remaining-Requests", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	rt := &rlTransport{base: http.DefaultTransport}
	info := &rateLimitInfo{}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req = req.WithContext(withRateLimitInfo(req.Context(), info))

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	if info.RetryAfter != 42*time.Second {
		t.Errorf("RetryAfter = %v, want 42s", info.RetryAfter)
	}
	if info.Raw == "" {
		t.Errorf("Raw headers not captured")
	}
	// This 429 carried no per-day-remaining header, so it's a per-minute
	// throttle, not a daily exhaustion.
	if info.DailyExhausted {
		t.Errorf("DailyExhausted = true, want false (no per-day header)")
	}
}

func TestDailyTokensExhausted(t *testing.T) {
	cases := []struct {
		name string
		val  string // value of X-Ratelimit-Remaining-Tokens-Per-Day ("" = header absent)
		want bool
	}{
		{"absent", "", false},
		{"zero", "0", true},
		{"negative", "-3", true},
		{"plenty", "12694", false},
		{"unparseable", "n/a", false},
	}
	for _, c := range cases {
		h := http.Header{}
		if c.val != "" {
			h.Set("X-Ratelimit-Remaining-Tokens-Per-Day", c.val)
		}
		if got := dailyTokensExhausted(h); got != c.want {
			t.Errorf("%s: dailyTokensExhausted(%q) = %v, want %v", c.name, c.val, got, c.want)
		}
	}
}

// TestRLTransportDailyExhaustion verifies a 429 whose per-day-remaining
// header is 0 flags DailyExhausted (for logging) and is captured by the
// budget gate so the next attempt parks until reset.
func TestRLTransportDailyExhaustion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ratelimit-Remaining-Tokens-Per-Day", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	g := newBudgetGate(0)
	rt := &rlTransport{base: http.DefaultTransport, budget: g}
	info := &rateLimitInfo{Model: "llama3.3-70b-instruct"}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req = req.WithContext(withRateLimitInfo(req.Context(), info))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()
	if !info.DailyExhausted {
		t.Errorf("DailyExhausted = false, want true")
	}
	// The same 0-remaining header must also reach the budget gate (under the
	// call's model) so the next attempt parks until reset rather than
	// failing fast.
	if rem := gateRemaining(g, "llama3.3-70b-instruct"); rem != 0 {
		t.Errorf("budget gate remaining = %d, want 0", rem)
	}
}

// gateRemaining reads a model's last-seen daily-remaining from the gate
// (-1 if the model was never observed).
func gateRemaining(g *budgetGate, model string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if mb := g.models[model]; mb != nil {
		return mb.remaining
	}
	return -1
}

func TestNextUTCMidnight(t *testing.T) {
	now := time.Date(2026, 5, 21, 18, 25, 0, 0, time.UTC)
	want := time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC)
	if got := nextUTCMidnight(now); !got.Equal(want) {
		t.Errorf("nextUTCMidnight(%v) = %v, want %v", now, got, want)
	}
	// A non-UTC input is normalized to UTC before rolling forward.
	loc := time.FixedZone("UTC-5", -5*3600)
	got := nextUTCMidnight(time.Date(2026, 5, 21, 20, 0, 0, 0, loc)) // 01:00 UTC on the 22nd
	want2 := time.Date(2026, 5, 23, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want2) {
		t.Errorf("nextUTCMidnight(non-UTC) = %v, want %v", got, want2)
	}
}

func TestBudgetResetAfter(t *testing.T) {
	// Midday exhaustion → wait until the next UTC midnight.
	midday := time.Date(2026, 5, 21, 12, 0, 0, 0, time.UTC)
	if got, want := budgetResetAfter(midday, 0), time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("midday exhausted: got %v, want %v", got, want)
	}
	// Exhausted reading just after a midnight boundary (DO lag) → short
	// re-check, NOT a ~24h park.
	justAfter := time.Date(2026, 5, 21, 0, 0, 30, 0, time.UTC)
	if got, want := budgetResetAfter(justAfter, 0), justAfter.Add(budgetResetRecheck); !got.Equal(want) {
		t.Errorf("post-midnight lag: got %v, want %v", got, want)
	}
	// Healthy reading just after midnight → ordinary next-midnight (lag
	// guard only applies to exhausted reads).
	if got, want := budgetResetAfter(justAfter, 500000), time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("post-midnight healthy: got %v, want %v", got, want)
	}
	// Exhausted but past the lag window → ordinary next-midnight.
	pastLag := time.Date(2026, 5, 21, 0, 15, 0, 0, time.UTC)
	if got, want := budgetResetAfter(pastLag, 0), time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("past lag window: got %v, want %v", got, want)
	}
}

// TestBudgetGateObserveAndAwait checks that the gate parks only once the
// daily remaining drops to/under the floor, and returns immediately
// otherwise or once the reset has passed.
func TestBudgetGateObserveAndAwait(t *testing.T) {
	g := newBudgetGate(0)
	const model = "llama3.3-70b-instruct"

	// Unknown budget (no observation yet): never blocks.
	if err := g.awaitBudget(context.Background(), nil, model); err != nil {
		t.Fatalf("unknown budget: %v", err)
	}

	// Plenty of budget: never blocks.
	h := http.Header{}
	h.Set("X-Ratelimit-Remaining-Tokens-Per-Day", "500000")
	g.observe(model, h)
	if err := g.awaitBudget(context.Background(), nil, model); err != nil {
		t.Fatalf("plenty budget: %v", err)
	}

	// At/under the floor with a future reset: a cancelled ctx returns
	// promptly with the ctx error rather than sleeping until midnight.
	h.Set("X-Ratelimit-Remaining-Tokens-Per-Day", "10")
	g.observe(model, h)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.awaitBudget(ctx, nil, model); err != context.Canceled {
		t.Fatalf("exhausted+cancelled: got %v, want context.Canceled", err)
	}

	// A DIFFERENT model with headroom must not be blocked by the drained
	// one — per-model buckets enable fail-over.
	const other = "nvidia-nemotron-3-super-120b"
	h.Set("X-Ratelimit-Remaining-Tokens-Per-Day", "4000000")
	g.observe(other, h)
	if err := g.awaitBudget(context.Background(), nil, other); err != nil {
		t.Fatalf("other model with headroom blocked: %v", err)
	}

	// Exhausted but reset already in the past: clears the gauge and
	// returns immediately.
	g.mu.Lock()
	g.models[model] = &modelBudget{remaining: 0, resetAt: time.Now().Add(-time.Minute)}
	g.mu.Unlock()
	if err := g.awaitBudget(context.Background(), nil, model); err != nil {
		t.Fatalf("past reset: %v", err)
	}
	if rem := gateRemaining(g, model); rem != -1 {
		t.Errorf("after past-reset wait, remaining = %d, want -1 (unknown)", rem)
	}
}

// TestRLTransportObservesBudgetOn200 verifies the daily-budget gauge is
// captured from a successful (non-429) response — the only place DO sends
// the per-day token header.
func TestRLTransportObservesBudgetOn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ratelimit-Remaining-Tokens-Per-Day", "42")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	g := newBudgetGate(0)
	rt := &rlTransport{base: http.DefaultTransport, budget: g}
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req = req.WithContext(withRateLimitInfo(req.Context(), &rateLimitInfo{Model: "llama3.3-70b-instruct"}))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	if rem := gateRemaining(g, "llama3.3-70b-instruct"); rem != 42 {
		t.Errorf("observed remaining = %d, want 42", rem)
	}
}

// TestBudgetFloorReserve verifies the per-client reserve floor and its
// release once the daily-rabbithole run has completed for the current UTC
// day. A reserve <= dailyBudgetFloor is a no-op; a larger reserve raises the
// floor until daily completes today, then drops back to the bare floor and
// re-arms the next day.
func TestBudgetFloorReserve(t *testing.T) {
	// Isolate the process-global daily-completion state and restore it.
	dailyRunState.mu.Lock()
	saved := dailyRunState.completedOn
	dailyRunState.completedOn = ""
	dailyRunState.mu.Unlock()
	t.Cleanup(func() {
		dailyRunState.mu.Lock()
		dailyRunState.completedOn = saved
		dailyRunState.mu.Unlock()
	})

	// No reserve (and a sub-floor reserve) → bare floor.
	if got := newBudgetGate(0).floor(); got != dailyBudgetFloor {
		t.Errorf("reserve=0 floor = %d, want %d", got, dailyBudgetFloor)
	}
	if got := newBudgetGate(dailyBudgetFloor - 1).floor(); got != dailyBudgetFloor {
		t.Errorf("sub-floor reserve floor = %d, want %d", got, dailyBudgetFloor)
	}

	// A real reserve raises the floor while daily has not completed today.
	const reserve = 500_000
	g := newBudgetGate(reserve)
	if got := g.floor(); got != reserve {
		t.Errorf("armed reserve floor = %d, want %d", got, reserve)
	}

	// Once daily completes today, the cushion is released to the bare floor.
	MarkDailyRunComplete()
	if got := g.floor(); got != dailyBudgetFloor {
		t.Errorf("released floor = %d, want %d", got, dailyBudgetFloor)
	}

	// A completion stamped on a prior UTC day must NOT count as "today" — the
	// reserve re-arms after midnight.
	dailyRunState.mu.Lock()
	dailyRunState.completedOn = time.Now().UTC().AddDate(0, 0, -1).Format(dailyDateLayout)
	dailyRunState.mu.Unlock()
	if got := g.floor(); got != reserve {
		t.Errorf("re-armed floor after stale completion = %d, want %d", got, reserve)
	}
}

// TestAwaitBudgetReserveEarlyResume verifies that a goroutine parked at a
// reserve floor (not a true exhaustion) wakes and resumes before the
// midnight reset once the reserve is released via MarkDailyRunComplete,
// rather than idling until the deadline.
func TestAwaitBudgetReserveEarlyResume(t *testing.T) {
	// Start armed (daily not completed today) and restore afterward.
	dailyRunState.mu.Lock()
	saved := dailyRunState.completedOn
	dailyRunState.completedOn = ""
	dailyRunState.mu.Unlock()
	t.Cleanup(func() {
		dailyRunState.mu.Lock()
		dailyRunState.completedOn = saved
		dailyRunState.mu.Unlock()
	})

	// Tight recheck so the test doesn't sleep a real minute.
	savedRecheck := reserveRecheck
	reserveRecheck = 2 * time.Millisecond
	t.Cleanup(func() { reserveRecheck = savedRecheck })

	const (
		model   = "llama3.3-70b-instruct"
		reserve = 500_000
	)
	g := newBudgetGate(reserve)
	// Observed remaining is below the reserve (so it parks) but well above
	// the bare floor (so it's a reserve back-off, not exhaustion). Reset is
	// far in the future, so an early return must be due to the release.
	g.mu.Lock()
	g.models[model] = &modelBudget{remaining: 400_000, resetAt: time.Now().Add(time.Hour)}
	g.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- g.awaitBudget(context.Background(), nil, model) }()

	// Let it park, then release the reserve.
	time.Sleep(10 * time.Millisecond)
	MarkDailyRunComplete()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("awaitBudget returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("awaitBudget did not resume within 2s of reserve release")
	}
}
