package daily

// Adversarial prose judge — one LLM call between generation (the agent)
// and render. Given the finished thesis_paragraph, it flags spoilers,
// interpretations passed off as plot fact, overclaims, and forced
// parallels, then applies the per-span rewrites it returns.
//
// Design notes (see pipeline/judge/ for the offline test harness that
// validated this prompt against a hand-labeled golden case):
//   - ONE judge call, not three. The categories overlap heavily, so one
//     adversarial pass with a category enum beats reconciling three.
//   - A counterweight against over-flagging lives in the prompt: every
//     flag carries would_mislead + style_cost, and the judge leaves bold-
//     but-fair voice alone. On the golden case this held 100% recall with
//     zero edits to good lines across repeated runs.
//   - The rewrite is applied by exact-span substitution rather than a
//     second generation call — deterministic and free of extra tokens,
//     which matters under the account-wide ~6M tokens/day Gradient cap.
//   - STRICTLY NON-FATAL. A daily post must never fail to publish because
//     the judge erred. Any error/parse failure logs a warning and returns
//     the original prose untouched.
//
// The prompt is embedded from adversarial_judge.txt, the single source
// of truth shared with the offline harness (pipeline/judge/judge.py
// reads the same file). Editing the prompt means editing that one file;
// there is no second copy to drift out of sync.

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/logging"

	oai "github.com/sashabaranov/go-openai"
)

var judgeLogger = logging.Component("daily_judge")

//go:embed adversarial_judge.txt
var adversarialJudgePrompt string

// proseFlag mirrors one element of the judge's JSON "flags" array.
type proseFlag struct {
	Span            string `json:"span"`
	Category        string `json:"category"`
	Problem         string `json:"problem"`
	StyleCost       string `json:"style_cost"`
	WouldMislead    bool   `json:"would_mislead"`
	RecommendChange bool   `json:"recommend_change"`
	Rewrite         string `json:"rewrite"`
}

type judgeResponse struct {
	Flags []proseFlag `json:"flags"`
}

// judgeFlagsFile is the JSONL log of every judge run, one record per
// line, written next to the daily artifacts. It is a log, not a source
// of truth — the prose change itself lands on the artifact row; this
// file is the human-greppable audit trail of why.
const judgeFlagsFile = "judge_flags.jsonl"

// judgeRunRecord is one line of judgeFlagsFile.
type judgeRunRecord struct {
	Date         string      `json:"date"`
	Kind         string      `json:"kind"`
	At           time.Time   `json:"at"`
	EditsApplied int         `json:"edits_applied"`
	ProseChanged bool        `json:"prose_changed"`
	Flags        []proseFlag `json:"flags"`
}

// judgeAndReviseProse runs the adversarial judge on essay and applies
// the recommended span rewrites. It never returns an error: on any
// failure it logs and returns the original essay so a daily post is
// never blocked on the judge. The returned flags slice is for logging.
// It also appends a record to judge_flags.jsonl (best-effort).
func judgeAndReviseProse(ctx context.Context, gc *gradient.Client, date time.Time, kind ArtifactKind, essay string) (string, []proseFlag) {
	if strings.TrimSpace(essay) == "" {
		return essay, nil
	}

	resp, err := gc.Chat(ctx, gradient.ChatRequest{
		Model: gradient.ModelKimiK26,
		Messages: []oai.ChatCompletionMessage{
			{Role: oai.ChatMessageRoleSystem, Content: adversarialJudgePrompt},
			{Role: oai.ChatMessageRoleUser, Content: essay},
		},
		Temperature: 0.2,
		MaxTokens:   2000,
		JSONMode:    true,
	})
	if err != nil {
		judgeLogger.Warn("judge chat failed; keeping original prose", "error", err)
		return essay, nil
	}
	if len(resp.Choices) == 0 {
		judgeLogger.Warn("judge returned no choices; keeping original prose")
		return essay, nil
	}

	var parsed judgeResponse
	if err := json.Unmarshal([]byte(resp.Choices[0].Message.Content), &parsed); err != nil {
		judgeLogger.Warn("judge output did not parse as JSON; keeping original prose", "error", err)
		return essay, nil
	}

	revised := essay
	applied := 0
	for _, f := range parsed.Flags {
		if !f.RecommendChange || f.Span == "" || f.Rewrite == "" {
			continue
		}
		// Exact substring substitution. If the model returned a span that
		// is not verbatim (whitespace drift, paraphrase), we skip it
		// rather than guess — a wrong edit is worse than no edit.
		if !strings.Contains(revised, f.Span) {
			judgeLogger.Warn("flagged span not found verbatim; skipping edit",
				"category", f.Category, "span", truncate(f.Span, 60))
			continue
		}
		revised = strings.Replace(revised, f.Span, f.Rewrite, 1)
		applied++
		judgeLogger.Info("applied prose edit",
			"category", f.Category,
			"would_mislead", f.WouldMislead,
			"span", truncate(f.Span, 60),
			"rewrite", truncate(f.Rewrite, 60))
	}

	judgeLogger.Info("judge complete",
		"flags", len(parsed.Flags),
		"edits_applied", applied,
		"prose_changed", revised != essay)

	persistJudgeFlags(judgeRunRecord{
		Date:         date.UTC().Format("2006-01-02"),
		Kind:         string(kind),
		At:           time.Now().UTC(),
		EditsApplied: applied,
		ProseChanged: revised != essay,
		Flags:        parsed.Flags,
	})
	return revised, parsed.Flags
}

// persistJudgeFlags appends one JSONL record to judge_flags.jsonl under
// the daily root (DAILY_REEL_ROOT, default ./data/daily). Best-effort:
// any failure is logged and swallowed — the audit log must never block
// a post. Same root + append semantics as the scheduler history logs.
func persistJudgeFlags(rec judgeRunRecord) {
	root := envOrDefault("DAILY_REEL_ROOT", defaultDailyRoot)
	if err := os.MkdirAll(root, 0o755); err != nil {
		judgeLogger.Warn("could not ensure daily root for flag log", "error", err)
		return
	}
	path := filepath.Join(root, judgeFlagsFile)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		judgeLogger.Warn("could not open flag log", "path", path, "error", err)
		return
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			judgeLogger.Warn("could not close flag log", "path", path, "error", cerr)
		}
	}()
	line, err := json.Marshal(rec)
	if err != nil {
		judgeLogger.Warn("could not marshal flag record", "error", err)
		return
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		judgeLogger.Warn("could not write flag log", "path", path, "error", err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
