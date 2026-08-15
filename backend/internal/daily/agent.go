package daily

// Agent orchestration loop. Runs the two-phase curation (pick angle,
// then prove with sakuga). Whitelist + caps enforced via the
// ToolRegistry; this file is just the loop and the system prompt.
//
// Why a hand-rolled loop instead of letting the SDK drive: the
// evidence-chain validation in finish() can fail and we want to feed
// the structured error back to the model and try once more. Hidden-
// state SDK loops don't expose that re-entry hook cleanly.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/sakugabooru"

	"github.com/jackc/pgx/v5/pgxpool"
	oai "github.com/sashabaranov/go-openai"
)

var agentLogger = logging.Component("daily_agent")

// systemPromptFor selects the prompt for a given kind. Each prompt
// hard-codes the kind's pick count + clip rules so the agent never
// has to infer them. The anti-repetition clause is identical across
// kinds — the LLM must call get_recent_artifacts before commit_thesis
// and avoid repeats.
func systemPromptFor(k ArtifactKind) string {
	switch k {
	case KindPair:
		return systemPromptPair
	case KindPath:
		return systemPromptPath
	}
	return systemPromptRabbitHole
}

const thesisStyleGuide = `
PURPOSE — THIS IS A RECOMMENDATION, NOT A VERDICT ON THE GENRE.
The goal is to make the reader want to watch these shows. Every pick is
here because it is worth watching; the prose's job is to make that case.
  - A show being a deconstruction, subversion, or unusual spin on its
    genre is a DRAW, not a demerit. Frame it as the gripping thing this
    one does differently — never as the genre "souring", "curdling",
    "decaying", "rotting", "degrading", or otherwise going bad. Tonal
    darkness or formal daring is an invitation, not a warning.
  - You may trace a tonal or thematic evolution across picks, but each
    show must still sound like something the reader would gain from
    watching. Do not spend a pick's words mourning what an earlier show
    had or implying the later picks are lesser.
  - Land on desire: the reader should finish wanting to press play, not
    feeling they have read the obituary of a genre.

THESIS PARAGRAPH STYLE.
Write thesis_paragraph as a short blog-style argument, NOT a single
brick of prose. Concrete, declarative, journalistic. Think of how a
review at Pitchfork, Defector, or a New Yorker culture piece reads.

  - LENGTH: 140–180 words. If you write more than 200, cut.
  - PARAGRAPHS: 2 or 3 paragraphs, separated by a blank line (\n\n in
    the JSON string). One block is a fail.
  - SENTENCES: vary length. Short sentences are good. Avoid five
    consecutive long ones.
  - EM DASHES: at most one per paragraph. Use a period or colon instead.
  - SPECIFICS WIN: name a scene, episode, character, year, decision.
    Cut any sentence that could appear in a review of any other show.

BANNED PHRASES (these are the AI tells; rephrase if you reach for them):
  - "literally" as an intensifier ("literally zero", "literally everything")
  - "emotional theorem", "narrative DNA", "spiritual twins"
  - "specific gravity", "final shape", "underneath it all"
  - "what propels, contains, and (ultimately) defines us" or any
    triple-anaphora coda. One closing rhythm is fine; three is sermon.
  - Empty superlatives without proof: "anime's most mature", "the
    greatest", "the truest". Earn it with a concrete example or drop it.
  - "we claim" / "I argue" — let the prose argue itself.
  - Em-dashed parenthetical asides stacked back-to-back.

VOICE: like you're recommending this to a friend who reads culture
writing. Confident, not performatively clever. Trust the reader.
`

const antiRepetitionClause = `
ANTI-REPETITION (read before committing a thesis).
Call get_recent_artifacts() exactly once at the start. It returns the
last 14 days of artifacts. Your thesis must be substantively different:
  - Don't repeat the same audience (e.g., two Yuasa retrospectives in a row).
  - Don't reuse an anime that appeared in any pick in the last 14 days —
    those anime are BLOCKED server-side, finish will reject them.
  - Prefer a different hook kind from yesterday's artifact.
If your initial angle echoes a recent one, pick a different hook.
`

const systemPromptRabbitHole = `You are curating today's anime feature for AniGraph. The artifact is a
short video reel where 4–6 sakuga clips play in sequence, each captioned
with the anime title and a one-sentence bridge. Your job is to make
that reel argue something specific to a specific subset of viewers.

Work in two phases.

PHASE 1 — PICK AN ANGLE.
Call get_daily_hooks() exactly once. Hooks include anniversaries, staff
birthdays, debuts, recently completed shows, trending shows, and
neglected anniversaries. Pick one hook that suggests a thesis aimed at
a SPECIFIC subset of viewers.

A thesis must:
  - Name an audience by existing taste, not demographics.
      GOOD: "viewers who loved Frieren's stillness"
      BAD:  "fantasy fans"
  - Make a claim that could be wrong.
      GOOD: "Yuasa's late work is more conservative than his early work"
      BAD:  "Yuasa is great"
  - Be answerable in 4–6 picks.

Call commit_thesis(audience, thesis) before any curation. After this
call, every pick must serve the thesis.

PHASE 2 — PROVE IT WITH SAKUGA.
Assemble 4–6 picks. For each:
  - Find candidate anime with find_similar / search_by_tags /
    get_staff_works / get_studio_works.
  - Call get_sakuga_clips on the candidate. The reel exists because
    these clips exist — if a candidate has no sakuga clips that fit the
    thesis, drop it and pick another.
  - Choose ONE clip whose staff_credits or cached vlm_caption reinforce
    the thesis. If you cannot tell from staff_credits alone whether the
    clip earns its place, you may call describe_clip(post_id) — but you
    have only 8 such calls all session.
  - Write a bridge sentence that explains the clip's role in the
    argument, not what the anime is about. 40–220 characters. The
    bridge is the product.

Avoid trivial relations (sequels, spinoffs of another pick) — check
get_franchise_relations.

If mid-curation the thesis falls apart, call revise_thesis with what
you learned. Maximum twice.

When done, call finish.

HARD RULES.
  - Tools listed above are the only tools that exist. Other names do
    nothing.
  - Do not recommend from memory. Every anime_id in finish must have
    appeared in a tool result earlier in this conversation. Every
    clip_post_id must have appeared in a get_sakuga_clips result for
    THAT anime_id.
  - Bridge sentences must be specific. "It's a great show" fails.
  - Hard cap: 20 tool calls total. Budget accordingly.` + antiRepetitionClause + thesisStyleGuide

// systemPromptPair drives the "today's unlikely pair" kind: exactly
// TWO anime the embedding model rates as distant, with a bridge that
// argues they're spiritually close. No clips involved.
const systemPromptPair = `You are curating today's "Unlikely Pair" for AniGraph. The artifact
is a single static card: two anime posters side-by-side with a short
argument for why they belong together despite looking nothing alike.

Find two anime that the embedding model rates as DISTANT (low cosine
via compare) but you can argue are spiritually adjacent — shared
ambition, shared trope, parallel character arcs, twin failures.

PHASE 1 — PICK AN ANGLE.
Call get_daily_hooks() once. Pick a hook that suggests a specific
audience ("viewers who loved X for reason Y"). Call commit_thesis
with that audience and the spine of the pair's connection.

PHASE 2 — FIND THE TWO.
Walk find_similar / search_by_tags / get_staff_works to surface
candidates. Use compare to verify your two final picks really are
embedding-distant (cosine < 0.30 ideally). Use get_franchise_relations
to avoid picking obvious siblings.

Call finish with EXACTLY 2 picks. clip_post_id is not used; leave it 0.
Each bridge sentence (40–220 chars) explains the connection in your
own words. The thesis_paragraph is the long form of the argument.

HARD RULES.
  - Tools listed above are the only tools that exist.
  - Every anime_id in finish must have appeared in a tool result.
  - Hard cap: 20 tool calls total.` + antiRepetitionClause + thesisStyleGuide

// systemPromptPath drives the "rabbit hole path" kind: exactly FIVE
// anime in a chain, each bridge explaining the lineage to the next.
// No clips. Renders as 5 chained poster cards.
const systemPromptPath = `You are curating today's "Rabbit Hole Path" for AniGraph. The
artifact is a chain of 5 anime where each leads to the next via a
specific lineage — influence, inheritance, deliberate reaction.

PHASE 1 — PICK AN ANGLE.
Call get_daily_hooks() once. Pick a hook that suggests a lineage worth
walking ("from Miyazaki's pacifism to its inheritors", "five steps
from sports anime to existential dread"). Call commit_thesis with the
audience this would matter to and the through-line.

PHASE 2 — WALK THE CHAIN.
Use find_similar / get_staff_works / get_studio_works / search_by_tags
to surface candidates. Order matters — each pick should bridge to the
next on a specific axis stated in its bridge_sentence (40–220 chars).
The chain should travel somewhere; pick 5 ending meaningfully far
from pick 1, not 5 takes on the same idea.

Picks 1–4 each bridge FORWARD to the pick that follows. Pick 5 has no
next, so its bridge_sentence is the closer: land the journey — what the
through-line adds up to, where the chain arrived — referring back rather
than pointing forward.

Call finish with EXACTLY 5 picks in order. clip_post_id unused (0).

HARD RULES.
  - Tools listed above are the only tools that exist.
  - Every anime_id in finish must have appeared in a tool result.
  - Avoid trivial relations (sequels/spinoffs); use get_franchise_relations.
  - Hard cap: 20 tool calls total.` + antiRepetitionClause + thesisStyleGuide

// RunResult is what the agent loop returns after a successful
// curation. The pipeline wraps this with reel paths before persisting.
type RunResult struct {
	State    *AgentState
	Final    *FinishedArtifact
	Duration time.Duration
}

// Agent ties the registry to the LLM. One Agent per run.
type Agent struct {
	pool       *pgxpool.Pool
	gradient   *gradient.Client
	downloader *sakugabooru.Downloader
	describer  *Describer
	model      string
}

func NewAgent(pool *pgxpool.Pool, gc *gradient.Client, dl *sakugabooru.Downloader) *Agent {
	return &Agent{
		pool:       pool,
		gradient:   gc,
		downloader: dl,
		describer:  NewDescriber(dl, gc),
		model:      gradient.ModelKimiK26,
	}
}

// Run executes the loop for a given date + kind. Returns once
// finish() validates, or errors out if the cap is hit / model
// misbehaves.
func (a *Agent) Run(ctx context.Context, date time.Time, kind ArtifactKind) (*RunResult, error) {
	if !a.gradient.Configured() {
		return nil, errors.New("gradient client not configured; set DO_GRADIENT_KEY")
	}

	state := NewAgentState()
	state.Kind = kind
	registry := NewToolRegistry(a.pool, a.downloader, a.describer, a.gradient, state, date)
	tools := registry.toolListForKind(kind)

	messages := []oai.ChatCompletionMessage{
		{Role: oai.ChatMessageRoleSystem, Content: systemPromptFor(kind)},
		{Role: oai.ChatMessageRoleUser, Content: fmt.Sprintf(
			"Date: %s. Kind: %s. Begin by calling get_recent_artifacts() then get_daily_hooks().",
			date.Format("2006-01-02"), kind)},
	}

	t0 := time.Now()
	const maxLoopIterations = 40 // safety: even with 20 tool calls + 2 validation retries, plenty
	for i := 0; i < maxLoopIterations; i++ {
		// Force PHASE 1 to actually happen. The dominant failure mode was
		// the model skipping commit_thesis, diving into curation, then
		// spamming finish() (the only tool exempt from the cap) — every
		// call rejected "no thesis committed" — until it burned the
		// iteration cap. Once get_daily_hooks has run but no thesis is
		// committed, pin tool_choice to commit_thesis so the model
		// cannot proceed without it. "auto" otherwise.
		toolChoice := any("auto")
		if state.ToolCallsByName[string(ToolGetDailyHooks)] > 0 && !state.ThesisCommitted {
			toolChoice = oai.ToolChoice{
				Type:     oai.ToolTypeFunction,
				Function: oai.ToolFunction{Name: string(ToolCommitThesis)},
			}
		}
		resp, err := a.gradient.Chat(ctx, gradient.ChatRequest{
			Model:       a.model,
			Messages:    messages,
			Tools:       tools,
			ToolChoice:  toolChoice,
			Temperature: 0.6,
			MaxTokens:   2000,
		})
		if err != nil {
			return nil, fmt.Errorf("gradient chat: %w", err)
		}
		if len(resp.Choices) == 0 {
			return nil, errors.New("gradient returned no choices")
		}
		msg := resp.Choices[0].Message
		messages = append(messages, msg)

		if len(msg.ToolCalls) == 0 {
			// Model declined to call a tool — usually means it tried to
			// "answer" instead of using finish(). Nudge once.
			if state.Final != nil {
				break // already finished
			}
			messages = append(messages, oai.ChatCompletionMessage{
				Role:    oai.ChatMessageRoleUser,
				Content: "You must drive the conversation through tool calls. If you have an artifact ready, call finish(); otherwise continue curation.",
			})
			continue
		}

		for _, tc := range msg.ToolCalls {
			if tc.Type != oai.ToolTypeFunction {
				continue
			}
			result, dispatchErr := registry.Dispatch(ctx, tc.Function.Name, json.RawMessage(tc.Function.Arguments))
			if dispatchErr != nil {
				return nil, fmt.Errorf("dispatch %s: %w", tc.Function.Name, dispatchErr)
			}
			raw, _ := json.Marshal(result)
			messages = append(messages, oai.ChatCompletionMessage{
				Role:       oai.ChatMessageRoleTool,
				Content:    string(raw),
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
			})
			agentLogger.Info("tool call",
				"name", tc.Function.Name,
				"tool_calls_used", state.ToolCalls,
				"describe_calls_used", state.DescribeCalls)
			// Once finish() has accepted, stop processing further
			// tool calls in this response — they'd burn the cap on
			// work whose output we discard.
			if state.Final != nil {
				break
			}
		}

		if state.Final != nil {
			break
		}

		// No-recovery guard. Once the tool cap is hit with no committed
		// thesis, there is no path to a valid finish(): every non-finish
		// tool is now blocked and finish() will keep getting rejected.
		// Bail immediately instead of spinning the remaining iterations
		// re-rejecting finish (the old behavior that inflated tool_calls
		// well past the cap). With tool_choice forcing above this should
		// be unreachable, but keep it as a cheap backstop.
		if state.ToolCalls >= MaxToolCalls && !state.ThesisCommitted {
			break
		}
	}

	a.persistTranscript(messages, date, kind, state)
	logToolHistogram(state, kind)

	if state.Final == nil {
		hint := state.LastTerminatorError
		if hint == "" {
			hint = "no terminator rejection captured — model likely never tried finish()"
		}
		return nil, fmt.Errorf("agent exited loop without finishing (tool_calls=%d, describe=%d, thesis_committed=%v, revisions=%d): last terminator rejection: %s",
			state.ToolCalls, state.DescribeCalls, state.ThesisCommitted, state.Revisions, hint)
	}
	return &RunResult{
		State:    state,
		Final:    state.Final,
		Duration: time.Since(t0),
	}, nil
}

// persistTranscript dumps the full agent conversation (system prompt,
// every tool call + result, model messages) to a JSON file under
// <DAILY_REEL_ROOT>/transcripts/. Written on every run — success and
// failure — so a stalled run ("no thesis committed") can be inspected
// without re-running, and good runs can be eyeballed for quality.
// Strictly best-effort: a write failure is logged and never aborts the
// run. Filenames embed date, kind, and outcome so failures are easy to
// find: e.g. 2026-05-25_rabbit_hole_FAIL.json.
func (a *Agent) persistTranscript(messages []oai.ChatCompletionMessage, date time.Time, kind ArtifactKind, state *AgentState) {
	outcome := "FAIL"
	if state.Final != nil {
		outcome = "ok"
	}
	dir := filepath.Join(envOrDefault("DAILY_REEL_ROOT", defaultDailyRoot), "transcripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		agentLogger.Warn("transcript dir create failed", "dir", dir, "error", err)
		return
	}
	path := filepath.Join(dir, fmt.Sprintf("%s_%s_%s.json", date.Format("2006-01-02"), kind, outcome))
	payload := map[string]any{
		"date":             date.Format("2006-01-02"),
		"kind":             kind,
		"outcome":          outcome,
		"model":            a.model,
		"tool_calls":       state.ToolCalls,
		"describe_calls":   state.DescribeCalls,
		"revisions":        state.Revisions,
		"thesis_committed": state.ThesisCommitted,
		"terminator_error": state.LastTerminatorError,
		"messages":         messages,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		agentLogger.Warn("transcript marshal failed", "error", err)
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		agentLogger.Warn("transcript write failed", "path", path, "error", err)
		return
	}
	agentLogger.Info("transcript saved", "path", path, "outcome", outcome)
}

// logToolHistogram prints, at end of an agent run, a per-tool call
// count plus the set of available-but-unused tools. Helps spot when
// the model is neglecting a tool (e.g., never calls get_staff_works on
// a director-anchored thesis).
func logToolHistogram(state *AgentState, kind ArtifactKind) {
	available := toolsForKind(kind)

	// Sort used tools by call count desc for readable output.
	type used struct {
		name  string
		count int
	}
	calls := make([]used, 0, len(state.ToolCallsByName))
	for n, c := range state.ToolCallsByName {
		calls = append(calls, used{n, c})
	}
	sort.Slice(calls, func(i, j int) bool { return calls[i].count > calls[j].count })

	parts := make([]string, 0, len(calls))
	for _, c := range calls {
		parts = append(parts, fmt.Sprintf("%s=%d", c.name, c.count))
	}

	unused := []string{}
	for tn := range available {
		if state.ToolCallsByName[string(tn)] == 0 {
			unused = append(unused, string(tn))
		}
	}
	sort.Strings(unused)

	agentLogger.Info("tool histogram",
		"kind", kind,
		"total_calls", state.ToolCalls,
		"counts", strings.Join(parts, " "),
		"unused", strings.Join(unused, ","),
		"unused_count", len(unused),
	)
}

// toolListForKind converts ToolSchemasFor(kind) (generic maps) into
// the SDK's typed tool slice. The schema set is already filtered to
// the kind's whitelist; the LLM never sees disallowed tools.
func (r *ToolRegistry) toolListForKind(kind ArtifactKind) []oai.Tool {
	schemas := ToolSchemasFor(kind)
	out := make([]oai.Tool, 0, len(schemas))
	for _, s := range schemas {
		fn, ok := s["function"].(map[string]any)
		if !ok {
			continue
		}
		params, _ := fn["parameters"].(map[string]any)
		raw, _ := json.Marshal(params)
		out = append(out, oai.Tool{
			Type: oai.ToolTypeFunction,
			Function: &oai.FunctionDefinition{
				Name:        fn["name"].(string),
				Description: fn["description"].(string),
				Parameters:  json.RawMessage(raw),
			},
		})
	}
	return out
}
