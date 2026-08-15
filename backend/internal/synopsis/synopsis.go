// Package synopsis generates AI show synopses for an anime by combining
// base metadata (title, format, year, genres, source synopsis) with the
// cached review summary from reviewsummary. Three length tiers are
// produced in a single call: hook (1 sentence), card (~60 words), page
// (~180 words).
//
// This package is intentionally non-persistent right now — the smoke-test
// CLI (cmd/synopsize) prints to stdout so we can iterate on the prompt
// before designing the storage schema.
package synopsis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/reviewsummary"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	oai "github.com/sashabaranov/go-openai"
)

const DefaultModel = gradient.ModelLlama33_70B

// Synopsis is the structured output. Three length tiers, generated in
// one call so the model can keep them tonally consistent.
type Synopsis struct {
	Hook string `json:"hook"` // 1 sentence, 15–22 words
	Card string `json:"card"` // 50–70 words, grid blurb
	Page string `json:"page"` // 150–220 words, full page synopsis
}

// AnimeFacts is the base metadata pulled from the anime row. These are
// the ONLY plot-bearing facts the model is allowed to use — review
// content supplies tone/feel, not new plot points.
type AnimeFacts struct {
	Title       string
	Format      string // TV, MOVIE, OVA, …
	Episodes    int
	SeasonYear  int
	Genres      []string
	Description string // cleaned AniList synopsis (HTML stripped)
}

var ErrNoFacts = errors.New("anime has no usable description or genres")

// bannedVocab are generic praise phrases we don't want the model to echo
// from its own review-summary input. Used to scrub list fields before
// they go into the prompt. Lowercase; matched case-insensitively.
var bannedVocab = []string{
	"beautiful animation", "emotional rollercoaster", "unforgettable journey",
	"must-watch", "masterpiece", "breathtaking", "stunning visuals",
	"rich world-building", "lovable cast", "heartwarming", "well-developed",
	"highly acclaimed", "critically acclaimed", "unique blend", "unique plot",
	"emotional intensity", "relatable", "character development",
	"multidimensional", "multi-dimensional",
}

func containsBanned(s string) bool {
	low := strings.ToLower(s)
	for _, b := range bannedVocab {
		if strings.Contains(low, b) {
			return true
		}
	}
	return false
}

// scrubList drops entries dominated by banned generic vocab so the model
// can't launder them back into the output.
func scrubList(xs []string) []string {
	out := make([]string, 0, len(xs))
	for _, s := range xs {
		if strings.TrimSpace(s) == "" || containsBanned(s) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func scrubSummary(s reviewsummary.Summary) reviewsummary.Summary {
	s.Loved = scrubList(s.Loved)
	s.Criticized = scrubList(s.Criticized)
	s.Adjectives = scrubList(s.Adjectives)
	// compared_to is grounded against source text upstream; keep it.
	// consensus is prose we can't safely excise phrase-by-phrase, so we
	// keep it but the prompt tells the model to paraphrase, not copy.
	return s
}

const promptText = `You are writing show synopses for an anime catalog. You are given:
  1. BASE FACTS — title, format, year, genres, and a source synopsis.
     These are the ONLY plot-bearing facts you may use.
  2. REVIEW SIGNAL — what fans loved, what they criticized, adjectives
     they used, comparable works, and the reviewer consensus. This is
     TONE and FEEL — not new plot. Do NOT invent characters, arcs,
     episode numbers, or twists from review signal.

Produce a STRICT JSON object with exactly these keys:
{
  "hook": "ONE sentence, 15–22 words. A viewer-facing tagline that captures the show's feel, NOT a plot summary. It should make a reader curious. Lead with sensation/stakes/contradiction. BANNED openings (do not start with these): 'When a young…', 'In a world…', 'In a [setting]…', 'After a tragic…', 'Set in…', 'Follow…', 'Join…'.",
  "card": "50–70 words. A grid-card blurb. ONE short setup sentence drawn from BASE FACTS (do NOT open with 'In a…' or 'Set in…'), then 1–2 sentences describing what the show feels like to watch — pull at least TWO concrete details from REVIEW SIGNAL (specific adjectives reviewers used, a named arc/episode style from 'loved', or the consensus sentence). No spoilers past the first arc.",
  "page": "150–220 words, 2–3 short paragraphs. Paragraph 1 (40–70 words): premise + setting from BASE FACTS only. Paragraph 2 (70–110 words): viewer experience — pace, tone, what it does well, who it's for — built from REVIEW SIGNAL 'loved' bullets, 'adjectives', and 'consensus'. Cite concrete details, not vibes. Optional paragraph 3 (20–40 words): one honest caveat from 'criticized' IF the criticism is concrete and widely-noted (skip entirely if only generic complaints). NEVER name a comparable work unless it appears in 'compared_to'."
}

Hard rules:
- SPOILER-FREE. Plot details are bounded by what the BASE FACTS source synopsis already states. Do NOT reference the ending, finale, conclusion, or how the show wraps up — not even abstractly ('the conclusion may feel rushed' is forbidden). Do not reveal arcs, deaths, or twists even if review signal mentions them.
- SPECIFICITY OVER FLATTERY. Banned phrases (anywhere in output): 'beautiful animation', 'emotional rollercoaster', 'unforgettable journey', 'must-watch', 'masterpiece', 'breathtaking', 'stunning visuals', 'rich world-building', 'lovable cast', 'heartwarming tale', 'will leave you', 'well-developed characters', 'highly acclaimed', 'critically acclaimed', 'unique blend', 'unique plot', 'emotional intensity', 'relatable characters', 'as you watch', "you'll experience", 'character development', 'multidimensional cast'. If the only thing you can say about something is generic, say less.
- VOICE. Neutral third-person preferred; light second-person ('viewers') acceptable. No first-person. No marketing exclamations. No rhetorical questions. No em dashes used as drama beats.
- LENGTH ENFORCEMENT. Before returning, count the words in each field. If hook is outside 15–22, card outside 50–70, or page outside 150–220, REWRITE that field. To lengthen, pull more concrete details from REVIEW SIGNAL 'loved' bullets and 'adjectives'. To shorten, cut generic phrasing.
- Output JSON only. No markdown fences, no commentary.

WORKED EXAMPLE (note the lengths — match them):
For a hypothetical sports drama, a correct response is:
{
  "hook": "A washed-up coach and a team of misfits chase a title nobody believes they can win.",
  "card": "A disgraced former pro takes over a high-school team with no budget and no expectations. Reviewers single out the slow-burn practice scenes and the prickly mentor-student friction, calling it stubborn, unsentimental, and quietly funny. The wins land harder because the show makes you sit through the grind first, and the banter never tips into cliche.",
  "page": "A disgraced former pro, exiled from the league after a scandal, reluctantly takes over a high-school team with no budget, no star players, and a town that has written them off. The first season tracks a single brutal training arc before a game is ever won.\n\nReviewers consistently flag the practice scenes as the show's spine: long, repetitive, and oddly gripping, with the coach's prickly back-and-forth with his captain doing most of the emotional work. Fans describe it as stubborn, unsentimental, and quietly funny, praising how it earns its payoffs by making you sit through the grind. The match choreography is clear enough that even non-fans of the sport can follow the stakes, and the supporting players each get a concrete arc rather than a montage.\n\nThe most common complaint is the midseason lull around the seventh and eighth episodes, where the side-character subplots slow the momentum before the final stretch picks back up."
}`

// GenerateResult bundles the synopsis output with the inputs (facts +
// the assembled user prompt) so smoke tests can show what the model saw.
type GenerateResult struct {
	Synopsis    Synopsis
	Facts       AnimeFacts
	Prompt      string // the user message handed to the model
	UsedReviews bool   // whether any review signal was available as input
}

// Options toggles the optional quality features so smoke tests can A/B
// them. Zero value = both on (the production default).
type Options struct {
	Model         string
	NoScrub       bool // skip stripping banned vocab from review signal
	NoLengthGuard bool // skip the corrective length-fix pass
}

// Generate fetches base facts + review summary for an anime and asks the
// model for hook/card/page synopses. Does not persist.
func Generate(ctx context.Context, pool *pgxpool.Pool, gc *gradient.Client, animeID int, opts Options) (GenerateResult, error) {
	model := opts.Model
	if model == "" {
		model = DefaultModel
	}
	facts, err := fetchAnimeFacts(ctx, pool, animeID)
	if err != nil {
		return GenerateResult{}, fmt.Errorf("fetch facts: %w", err)
	}
	if facts.Description == "" && len(facts.Genres) == 0 {
		return GenerateResult{Facts: facts}, ErrNoFacts
	}

	sum, _, ok, err := reviewsummary.Get(ctx, pool, animeID)
	if err != nil {
		return GenerateResult{Facts: facts}, fmt.Errorf("review summary get: %w", err)
	}
	if !ok {
		sum, _, err = reviewsummary.Ensure(ctx, pool, gc, animeID)
		if err != nil && !errors.Is(err, reviewsummary.ErrNoReviews) {
			return GenerateResult{Facts: facts}, fmt.Errorf("review summary ensure: %w", err)
		}
		// ErrNoReviews → sum stays zero-valued; we generate with facts only.
	}

	usedReviews := len(sum.Loved) > 0 || len(sum.Criticized) > 0 || len(sum.Adjectives) > 0 || sum.Consensus != ""

	if !opts.NoScrub {
		sum = scrubSummary(sum)
	}
	userMsg := buildPrompt(facts, sum)
	syn, parseErr := callAndParse(ctx, gc, model, promptText, userMsg)
	if parseErr != nil {
		retry := promptText + "\n\nIMPORTANT: previous attempt did not parse. Return EXACTLY one JSON object {hook, card, page}. No prose."
		syn, parseErr = callAndParse(ctx, gc, model, retry, userMsg)
		if parseErr != nil {
			return GenerateResult{Facts: facts, Prompt: userMsg}, fmt.Errorf("parse after retry: %w", parseErr)
		}
	}

	// Correction guard: Llama tends to undershoot lengths and to emit
	// banned generic vocab even when told not to. If either is wrong, do
	// ONE corrective pass listing exactly what to fix. Off when
	// NoLengthGuard is set (the ablation flag covers both checks).
	if note := correctionNote(syn); !opts.NoLengthGuard && note != "" {
		fixPrompt := promptText + "\n\n" + note
		if fixed, err := callAndParse(ctx, gc, model, fixPrompt, userMsg); err == nil {
			syn = fixed
		}
	}

	return GenerateResult{Synopsis: syn, Facts: facts, Prompt: userMsg, UsedReviews: usedReviews}, nil
}

// length targets per tier (inclusive word-count ranges).
const (
	hookMin, hookMax = 15, 22
	cardMin, cardMax = 50, 70
	pageMin, pageMax = 150, 220
)

// correctionNote returns a corrective instruction if any tier is out of
// its word-count range OR contains banned generic vocab, or "" if the
// output is clean. Both problems are fixed in a single regeneration pass.
func correctionNote(s Synopsis) string {
	var parts []string
	check := func(name, text string, min, max int) {
		n := WordCount(text)
		if n < min {
			parts = append(parts, fmt.Sprintf("- %q is %d words; EXPAND to %d–%d by adding concrete detail from REVIEW SIGNAL.", name, n, min, max))
		} else if n > max {
			parts = append(parts, fmt.Sprintf("- %q is %d words; TRIM to %d–%d by cutting generic phrasing.", name, n, min, max))
		}
		if bad := bannedPhrasesIn(text); len(bad) > 0 {
			parts = append(parts, fmt.Sprintf("- %q contains banned generic phrases: %s. Replace each with a concrete detail from REVIEW SIGNAL, or cut the clause.", name, strings.Join(bad, ", ")))
		}
	}
	check("hook", s.Hook, hookMin, hookMax)
	check("card", s.Card, cardMin, cardMax)
	check("page", s.Page, pageMin, pageMax)
	if len(parts) == 0 {
		return ""
	}
	return "Your previous output had problems. Regenerate the FULL JSON object, keeping the fields that were fine and fixing these:\n" + strings.Join(parts, "\n")
}

// bannedPhrasesIn returns the banned generic phrases present in text.
func bannedPhrasesIn(text string) []string {
	low := strings.ToLower(text)
	var found []string
	for _, b := range bannedVocab {
		if strings.Contains(low, b) {
			found = append(found, b)
		}
	}
	return found
}

func fetchAnimeFacts(ctx context.Context, pool *pgxpool.Pool, animeID int) (AnimeFacts, error) {
	var (
		title, titleEn, titleRom *string
		format                   *string
		episodes, seasonYear     *int
		description              *string
	)
	err := pool.QueryRow(ctx, `
		SELECT title, title_english, title_romaji, format, episodes, season_year, description
		FROM anime WHERE id = $1
	`, animeID).Scan(&title, &titleEn, &titleRom, &format, &episodes, &seasonYear, &description)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AnimeFacts{}, fmt.Errorf("anime id %d not found", animeID)
		}
		return AnimeFacts{}, err
	}
	out := AnimeFacts{
		Title:       firstNonEmpty(titleEn, titleRom, title),
		Format:      strPtr(format),
		Description: cleanDescription(strPtr(description)),
	}
	if episodes != nil {
		out.Episodes = *episodes
	}
	if seasonYear != nil {
		out.SeasonYear = *seasonYear
	}

	rows, err := pool.Query(ctx, `
		SELECT g.name FROM anime_genre ag JOIN genre g ON ag.genre_id = g.id
		WHERE ag.anime_id = $1 ORDER BY g.name
	`, animeID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return out, err
		}
		out.Genres = append(out.Genres, g)
	}
	return out, nil
}

func buildPrompt(facts AnimeFacts, sum reviewsummary.Summary) string {
	var b strings.Builder
	b.WriteString("BASE FACTS:\n")
	fmt.Fprintf(&b, "Title: %s\n", facts.Title)
	if facts.Format != "" {
		fmt.Fprintf(&b, "Format: %s\n", facts.Format)
	}
	if facts.Episodes > 0 {
		fmt.Fprintf(&b, "Episodes: %d\n", facts.Episodes)
	}
	if facts.SeasonYear > 0 {
		fmt.Fprintf(&b, "Year: %d\n", facts.SeasonYear)
	}
	if len(facts.Genres) > 0 {
		fmt.Fprintf(&b, "Genres: %s\n", strings.Join(facts.Genres, ", "))
	}
	if facts.Description != "" {
		fmt.Fprintf(&b, "Source synopsis:\n%s\n", facts.Description)
	}

	b.WriteString("\nREVIEW SIGNAL (tone/feel only — NOT new plot):\n")
	writeList := func(label string, xs []string) {
		if len(xs) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s:\n", label)
		for _, s := range xs {
			fmt.Fprintf(&b, "  - %s\n", s)
		}
	}
	writeList("Loved", sum.Loved)
	writeList("Criticized", sum.Criticized)
	if len(sum.Adjectives) > 0 {
		fmt.Fprintf(&b, "Adjectives reviewers used: %s\n", strings.Join(sum.Adjectives, ", "))
	}
	writeList("Compared to", sum.ComparedTo)
	if sum.Consensus != "" {
		fmt.Fprintf(&b, "Reviewer consensus: %s\n", sum.Consensus)
	}
	return b.String()
}

func callAndParse(ctx context.Context, gc *gradient.Client, model, systemPrompt, userMsg string) (Synopsis, error) {
	resp, err := gc.Chat(ctx, gradient.ChatRequest{
		Model: model,
		Messages: []oai.ChatCompletionMessage{
			{Role: oai.ChatMessageRoleSystem, Content: systemPrompt},
			{Role: oai.ChatMessageRoleUser, Content: userMsg},
		},
		Temperature: 0.3,
		MaxTokens:   2000,
		JSONMode:    true,
	})
	if err != nil {
		return Synopsis{}, fmt.Errorf("gradient: %w", err)
	}
	if len(resp.Choices) == 0 {
		return Synopsis{}, errors.New("gradient returned no choices")
	}
	return parseSynopsisJSON(resp.Choices[0].Message.Content)
}

func parseSynopsisJSON(s string) (Synopsis, error) {
	s = strings.TrimSpace(s)
	// Reasoning models (qwen, nemotron) wrap output in <think>…</think>.
	if i := strings.LastIndex(s, "</think>"); i >= 0 {
		s = strings.TrimSpace(s[i+len("</think>"):])
	}
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		if os.Getenv("SYNOPSIS_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "[synopsis] unparseable response:\n%s\n", s)
		}
		return Synopsis{}, errors.New("no JSON object")
	}
	var out Synopsis
	if err := json.Unmarshal([]byte(s[start:end+1]), &out); err != nil {
		return Synopsis{}, err
	}
	out.Hook = strings.TrimSpace(out.Hook)
	out.Card = strings.TrimSpace(out.Card)
	out.Page = strings.TrimSpace(out.Page)
	return out, nil
}

func cleanDescription(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	for {
		open := strings.Index(s, "<")
		if open < 0 {
			break
		}
		closeIdx := strings.Index(s[open:], ">")
		if closeIdx < 0 {
			break
		}
		s = s[:open] + s[open+closeIdx+1:]
	}
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	return strings.TrimSpace(s)
}

func firstNonEmpty(ps ...*string) string {
	for _, p := range ps {
		if p != nil && strings.TrimSpace(*p) != "" {
			return strings.TrimSpace(*p)
		}
	}
	return ""
}

func strPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// WordCount returns the rough word count used to validate prompt-length
// adherence during smoke testing.
func WordCount(s string) int {
	return len(strings.Fields(s))
}
