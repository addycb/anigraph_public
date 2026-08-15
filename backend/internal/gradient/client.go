// Package gradient wraps DigitalOcean Gradient AI's OpenAI-compatible
// inference endpoint. It exists as a separate package from
// internal/openai because the credit pool, model catalog, and base URL
// are different — co-mingling them risks accidentally hitting OpenAI
// (out-of-pocket) when the caller meant Gradient (credit-funded).
//
// Auth: reads DO_GRADIENT_KEY from the process env. The user keeps the
// key at ~/.config/digitalocean/gradient.env in the form
//
//	DO_GRADIENT_KEY=doo_v1_<hex>
//
// and is expected to export it (or have a process-level loader do so)
// before the server starts.
//
// Base URL: defaults to DO's published OpenAI-compatible inference
// endpoint, overridable via DO_GRADIENT_BASE_URL. The default is a
// best-guess from public DO docs; override if DO ever moves it.
//
// Model selection: per-call, not per-client. The same Client serves
// both text (Kimi K2.6) and vision (Llama 4 Maverick) traffic — model
// IDs are the API slugs (not the doctl UUIDs) exposed as constants
// below.
package gradient

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"anigraph/backend/pkg/retry"

	oai "github.com/sashabaranov/go-openai"
)

// Model slugs accepted by the Gradient inference API. Verified
// 2026-05-18 by direct chat-completion probing — the doctl UUIDs do
// NOT work in the `model` field, only the API slugs below.
//
// The slug convention is: lowercase, dot for version numbers, dashes
// between words, and the word "Instruct" stripped (e.g. "Llama 3.3
// Instruct (70B)" -> "llama3.3-70b-instruct").
//
// Embedding/reranker slugs (BGE M3, BGE Reranker v2 m3, Qwen3 Embedding
// 0.6B) have NOT been resolved yet — none of the obvious forms work on
// /v1/embeddings. Re-probe when embedding traffic is wired up.
const (
	ModelKimiK26        = "kimi-k2.6"                    // agent reasoning default
	ModelLlama4Maverick = "llama-4-maverick"             // VLM default
	ModelLlama33_70B    = "llama3.3-70b-instruct"        // bulk extraction / summarization
	ModelQwen35_397B    = "qwen3.5-397b-a17b"            // long-context backup
	ModelNemotron3Super = "nvidia-nemotron-3-super-120b" // frontier backup
	ModelNemotronNanoVL = "nemotron-nano-12b-v2-vl"      // VLM backup
)

const defaultBaseURL = "https://inference.do-ai.run/v1"

var logger = slog.Default().With("component", "gradient")

// Client is a thin wrapper over sashabaranov/go-openai pointed at DO.
// A nil Client is a valid zero value meaning "not configured"; all
// methods return an error in that state, mirroring internal/openai.
type Client struct {
	c       *oai.Client
	baseURL string

	// reqMu guards reqTimes, a rolling window of recent request
	// timestamps used only to annotate 429 logs with "how many calls
	// did we just make in the last minute" — useful context when DO's
	// dynamic per-token limit trips and we want to know how hard we
	// were pushing.
	reqMu    sync.Mutex
	reqTimes []time.Time

	// budget tracks DO's account-wide per-day token budget from response
	// headers and lets complete() park calls until the daily reset once
	// it's spent, rather than burning the retry budget on calls that
	// can't succeed until midnight UTC. See ratelimit.go.
	budget *budgetGate
}

// rate-limit backoff tuning, shared between chatRetryConfig and the 429
// WARN log. The log mirrors retry.Do's exponential schedule from these
// constants (modulo jitter) so the logged "backoff" tracks what Do()
// will actually wait on each successive attempt, not just the base.
const (
	rateLimitBaseDelay = 30 * time.Second
	rateLimitMaxDelay  = 90 * time.Second
)

// NewClient constructs a Client from env vars. Returns nil if
// DO_GRADIENT_KEY is unset — callers must nil-check and fall back
// rather than panicking.
// NewClient returns a Gradient client whose daily-budget gate parks
// callers only at the bare dailyBudgetFloor. Use this for the server and
// interactive/high-priority paths (e.g. the daily-rabbithole run).
func NewClient() *Client { return newClientWithReserve(0) }

// NewClientWithReserve returns a Gradient client that stops draining a
// model's daily token bucket once remaining drops to reserve, leaving
// that cushion for higher-priority callers sharing the same per-model
// bucket. Use this for low-priority bulk jobs (e.g. summarize-reviews) so
// they don't starve the daily-rabbithole run, which lazily summarizes
// reviews on the same llama3.3-70b bucket. reserve <= dailyBudgetFloor
// behaves like NewClient.
func NewClientWithReserve(reserve int) *Client { return newClientWithReserve(reserve) }

func newClientWithReserve(reserve int) *Client {
	key := os.Getenv("DO_GRADIENT_KEY")
	if key == "" {
		logger.Warn("DO_GRADIENT_KEY not set; Gradient features disabled")
		return nil
	}
	baseURL := os.Getenv("DO_GRADIENT_BASE_URL")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}

	cfg := oai.DefaultConfig(key)
	cfg.BaseURL = baseURL
	// Per-request ceiling. Without this, go-openai's default
	// http.Client has no timeout, so a TCP connection that accepts
	// and then never sends data would hang until the outer context
	// cancels — which for summarize-reviews is effectively never.
	// 5 minutes is loose enough for slow LLM responses, tight enough
	// to detect stuck connections in a reasonable time. Retry logic
	// upstream then handles the failure.
	budget := newBudgetGate(reserve)
	cfg.HTTPClient = &http.Client{
		Timeout: 5 * time.Minute,
		// Snoop response headers before go-openai discards them: Retry-After
		// + x-ratelimit-* on 429s, and the daily-budget gauge on every
		// response. See ratelimit.go.
		Transport: &rlTransport{base: http.DefaultTransport, budget: budget},
	}
	return &Client{
		c:       oai.NewClientWithConfig(cfg),
		baseURL: baseURL,
		budget:  budget,
	}
}

// Configured reports whether the client can make requests.
func (c *Client) Configured() bool { return c != nil && c.c != nil }

// ChatRequest is a narrow projection over OpenAI's chat completion
// shape — enough for the agent loop (tools + multi-turn) without
// exposing every knob of the underlying SDK.
//
// JSONMode flips the OpenAI-compatible `response_format: json_object`
// flag — for bulk extraction (review summaries etc.) this is the
// principled way to enforce well-formed JSON output. The model
// guarantees the response parses as JSON; our parser doesn't have to
// paper over markdown fences or prose.
type ChatRequest struct {
	Model       string
	Messages    []oai.ChatCompletionMessage
	Tools       []oai.Tool
	ToolChoice  any // typically "auto" or a specific tool selector
	Temperature float32
	MaxTokens   int
	JSONMode    bool

	// Logger, if set, receives retry/backoff and 429 events for this
	// call. Callers thread a request-scoped logger (e.g.
	// slog.With("anime_id", id)) here so throttle logs name the work
	// that tripped them. Falls back to the package logger when nil.
	Logger *slog.Logger
}

// Chat invokes a text or tool-using chat completion. Errors classified
// as transient (429, network blips) are retried with exponential
// backoff; non-retryable errors bubble up immediately.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (*oai.ChatCompletionResponse, error) {
	if !c.Configured() {
		return nil, errors.New("gradient client not configured")
	}
	if req.Model == "" {
		return nil, errors.New("ChatRequest.Model is required")
	}

	apiReq := oai.ChatCompletionRequest{
		Model:       req.Model,
		Messages:    req.Messages,
		Tools:       req.Tools,
		ToolChoice:  req.ToolChoice,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}
	if req.JSONMode {
		apiReq.ResponseFormat = &oai.ChatCompletionResponseFormat{
			Type: oai.ChatCompletionResponseFormatTypeJSONObject,
		}
	}

	lg := req.Logger
	if lg == nil {
		lg = logger
	}

	var out oai.ChatCompletionResponse
	cfg := chatRetryConfig(lg)
	err := retry.Do(cfg, func(attempt int) error {
		resp, err := c.complete(ctx, apiReq, "gradient chat", lg, attempt, cfg.MaxAttempts)
		if err != nil {
			return err
		}
		out = resp
		return nil
	})
	return &out, err
}

// complete performs one 429-aware chat-completion attempt, shared by Chat
// and Vision. It snoops DO's rate-limit headers (via withRateLimitInfo),
// then on a 429:
//   - if the per-day token budget is exhausted, returns a Permanent error
//     so the retry loop bails immediately — no 30/60/90s wait can refill a
//     daily bucket;
//   - otherwise honors a server-supplied Retry-After (falling back to the
//     fixed RateLimitDelay) and logs the throttle.
//
// label/lg/attempt/maxAttempts are used only for logging.
func (c *Client) complete(ctx context.Context, apiReq oai.ChatCompletionRequest, label string, lg *slog.Logger, attempt, maxAttempts int) (oai.ChatCompletionResponse, error) {
	if lg == nil {
		lg = logger
	}
	// Park here if a prior response showed this model's daily token budget
	// is spent; resumes (across all in-flight callers for the same model)
	// at the UTC-midnight reset. Per-model so a drained model doesn't block
	// calls to a model whose bucket still has headroom. Returns the ctx
	// error if cancelled while waiting.
	if c.budget != nil {
		if err := c.budget.awaitBudget(ctx, lg, apiReq.Model); err != nil {
			return oai.ChatCompletionResponse{}, retry.Permanent(fmt.Errorf("%s: %w", label, err))
		}
	}
	n := c.recordRequest()
	info := &rateLimitInfo{Model: apiReq.Model}
	resp, err := c.c.CreateChatCompletion(withRateLimitInfo(ctx, info), apiReq)
	if err == nil {
		return resp, nil
	}
	classified := classifyChatErr(err, label)
	var rl *retry.RateLimitError
	if errors.As(classified, &rl) {
		if info.DailyExhausted {
			// The per-day bucket is spent. observe() (in rlTransport) has
			// already recorded remaining=0 on the budget gate from this 429,
			// so the next retry attempt will park in awaitBudget until the
			// UTC-midnight reset and then succeed. We deliberately do NOT
			// fail fast here: dropping the item would waste work that simply
			// waiting would complete. Return the retryable 429 so retry.Do
			// re-enters complete(), where the gate takes over.
			lg.Warn("gradient daily token budget exhausted (HTTP 429); will pause until reset",
				"label", label,
				"model", apiReq.Model,
				"requests_last_60s", n,
				"headers", info.Raw,
			)
			return oai.ChatCompletionResponse{}, classified
		}
		// Honor DO's server-supplied Retry-After when present; the retry
		// loop then waits exactly that long instead of our fixed 30/60/90s
		// guess. Otherwise mirror retry.Do's exponential backoff —
		// backoffFrom(RateLimitDelay, attempt): 30s, 60s, capped at 90s —
		// so the logged value reflects the wait this attempt's failure
		// actually triggers, not just the base delay. (Jitter is omitted
		// here; the real wait adds up to +50%. On the final attempt there
		// is no retry, so the value is the wait that *would* be used.)
		backoff := rateLimitBaseDelay << uint(attempt)
		if backoff > rateLimitMaxDelay {
			backoff = rateLimitMaxDelay
		}
		if info.RetryAfter > 0 {
			rl.RetryAfter = info.RetryAfter
			backoff = info.RetryAfter
		}
		lg.Warn("gradient rate-limited (HTTP 429)",
			"label", label,
			"attempt", attempt+1,
			"max_attempts", maxAttempts,
			"model", apiReq.Model,
			"requests_last_60s", n,
			"backoff", backoff,
			"retry_after", info.RetryAfter,
			"headers", info.Raw,
		)
	}
	return oai.ChatCompletionResponse{}, classified
}

// recordRequest notes a request at the current instant and returns how
// many requests (including this one) have been issued in the trailing
// 60s window. Cheap enough to call on every completion; the slice is
// pruned in place each call, so it never grows beyond ~one minute of
// traffic.
func (c *Client) recordRequest() int {
	now := time.Now()
	cutoff := now.Add(-60 * time.Second)
	c.reqMu.Lock()
	defer c.reqMu.Unlock()
	kept := c.reqTimes[:0]
	for _, t := range c.reqTimes {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	c.reqTimes = append(kept, now)
	return len(c.reqTimes)
}

// VisionImage is one image attachment for a VLM call. Bytes are
// embedded as data URLs because Gradient's OpenAI-compatible endpoint
// follows the same schema and base64 is the only format that doesn't
// require a public URL we'd have to expose.
type VisionImage struct {
	MIME  string // "image/jpeg", "image/png"
	Bytes []byte
}

// VisionRequest captions one or more images. The prompt is the
// system+user instruction; images are appended in order as a single
// multi-content user message.
type VisionRequest struct {
	Model       string
	Prompt      string
	Images      []VisionImage
	Temperature float32
	MaxTokens   int
}

// Vision sends a multi-image chat completion to a VLM. Returns the raw
// string content of the first choice — caller is responsible for
// parsing (e.g., JSON for describe_clip).
func (c *Client) Vision(ctx context.Context, req VisionRequest) (string, error) {
	if !c.Configured() {
		return "", errors.New("gradient client not configured")
	}
	if req.Model == "" {
		return "", errors.New("VisionRequest.Model is required")
	}
	if len(req.Images) == 0 {
		return "", errors.New("VisionRequest.Images is empty")
	}

	parts := make([]oai.ChatMessagePart, 0, len(req.Images)+1)
	parts = append(parts, oai.ChatMessagePart{
		Type: oai.ChatMessagePartTypeText,
		Text: req.Prompt,
	})
	for _, img := range req.Images {
		if img.MIME == "" {
			return "", errors.New("VisionImage.MIME is required")
		}
		dataURL := "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Bytes)
		parts = append(parts, oai.ChatMessagePart{
			Type: oai.ChatMessagePartTypeImageURL,
			ImageURL: &oai.ChatMessageImageURL{
				URL:    dataURL,
				Detail: oai.ImageURLDetailAuto,
			},
		})
	}

	apiReq := oai.ChatCompletionRequest{
		Model: req.Model,
		Messages: []oai.ChatCompletionMessage{
			{Role: oai.ChatMessageRoleUser, MultiContent: parts},
		},
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}

	var content string
	cfg := chatRetryConfig(logger)
	err := retry.Do(cfg, func(attempt int) error {
		resp, err := c.complete(ctx, apiReq, "gradient vision", logger, attempt, cfg.MaxAttempts)
		if err != nil {
			return err
		}
		if len(resp.Choices) == 0 {
			return retry.Permanent(errors.New("gradient vision: no choices"))
		}
		content = resp.Choices[0].Message.Content
		return nil
	})
	return content, err
}

// chatRetryConfig builds the retry policy used by both Chat and Vision.
// RateLimitDelay is set to 30s because DigitalOcean does not publish
// per-model RPM limits (they're "dynamic per OAuth token" — see
// docs.digitalocean.com/products/inference/details/limits/), and the
// per-minute bucket needs at least ~60s to refill. Backoff sequence
// after a 429: ~30s, ~60s, capped at MaxDelay=90s. Worst-case wait per
// failed anime: ~90s — long enough to cross a per-minute bucket reset,
// short enough to keep throughput acceptable.
func chatRetryConfig(lg *slog.Logger) retry.Config {
	if lg == nil {
		lg = logger
	}
	cfg := retry.DefaultConfig(3)
	cfg.RateLimitDelay = rateLimitBaseDelay
	cfg.MaxDelay = rateLimitMaxDelay
	cfg.LogFunc = func(format string, args ...any) {
		lg.Info(fmt.Sprintf(format, args...))
	}
	return cfg
}

// classifyChatErr buckets an error from the OpenAI SDK into one of three
// retry signals:
//   - RateLimited (HTTP 429 / "rate limit" in message): long backoff so
//     we don't burn the retry budget against the same depleted bucket.
//   - transient (network blips, timeouts, EOF): standard exponential.
//   - permanent (everything else, including 4xx other than 429): bail.
//
// If the SDK error is an *openai.APIError with HTTPStatusCode set, that
// takes precedence over string-sniffing — more reliable than message
// matching.
func classifyChatErr(err error, label string) error {
	if apiErr := asAPIError(err); apiErr != nil {
		switch apiErr.HTTPStatusCode {
		case 429:
			return retry.RateLimited(err, 0)
		case 408, 500, 502, 503, 504:
			return err // transient → standard backoff
		default:
			if apiErr.HTTPStatusCode >= 400 && apiErr.HTTPStatusCode < 500 {
				return retry.Permanent(fmt.Errorf("%s: %w", label, err))
			}
		}
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "429"), strings.Contains(s, "rate limit"):
		return retry.RateLimited(err, 0)
	case strings.Contains(s, "timeout"),
		strings.Contains(s, "deadline"),
		strings.Contains(s, "EOF"),
		strings.Contains(s, "connection reset"):
		return err
	}
	return retry.Permanent(fmt.Errorf("%s: %w", label, err))
}

// asAPIError extracts an *openai.APIError from the error chain if
// present; returns nil otherwise. go-openai wraps API errors in this
// type with HTTPStatusCode populated.
func asAPIError(err error) *oai.APIError {
	var apiErr *oai.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return nil
}

// MinCallInterval is the cooperative floor between successive Gradient
// calls. Gradient's published rate limits are generous, but the
// describe_clip pipeline issues VLM calls in tight bursts that have
// tripped 429s during testing — pace yourself.
const MinCallInterval = 100 * time.Millisecond
