// Package reviewsummary synthesizes a per-anime review summary (loved,
// criticized, adjectives, compared_to, consensus) from rows in
// anime_review and persists it to anime_review_summary.
//
// Two callers:
//   - cmd/summarize-reviews — bulk job over the catalog.
//   - internal/daily tools — lazy, per-anime, on demand when the agent
//     hits an anime with no cached summary.
package reviewsummary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"anigraph/backend/internal/gradient"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Defaults shared between the bulk CLI and the lazy fetch path.
const (
	DefaultModel       = gradient.ModelLlama33_70B
	DefaultPerQuartile = 8
)

// Summary is the structured output. JSON keys match the table columns.
type Summary struct {
	Loved      []string `json:"loved"`
	Criticized []string `json:"criticized"`
	Adjectives []string `json:"adjectives"`
	ComparedTo []string `json:"compared_to"`
	Consensus  string   `json:"consensus"`
}

const promptText = `You are summarizing real user reviews of one anime for downstream
recommendation features. The reviews follow as a numbered list.

Produce a STRICT JSON object with exactly these keys:
{
  "loved":       ["2–5 bullets, 1–2 sentences each. EACH BULLET MUST cite a specific character name, scene, episode/arc, named technique, or direct paraphrase from the reviews. Generic phrases are BANNED: 'great characters', 'engaging story', 'beautiful animation', 'emotional depth', 'well-developed characters', 'unique plot'. If you can't be specific without fabricating, drop the bullet — fewer specific bullets is much better than more generic ones."],
  "criticized":  ["same length and specificity rules as loved. BANNED generic criticisms: 'predictable plot', 'lack of originality', 'overuse of tropes', 'underdeveloped supporting characters', 'pacing issues'. Be specific (name the arc, the trope, the character) or drop it."],
  "adjectives":  ["5–10 evocative descriptors reviewers actually used. BANNED: 'good', 'great', 'bad', 'amazing', 'intense', 'emotional', 'action-packed', 'visually stunning'. Each adjective MUST come from the reviews themselves OR be a precise synonym for what reviewers literally said. If reviewers use plain language, output plain adjectives — DO NOT reach for literary words that weren't in the reviews."],
  "compared_to": ["each entry MUST be formatted as 'Title — reason' (em dash). The Title is a real work reviewers name-dropped. The reason is 4–12 words naming the SPECIFIC axis of comparison (NOT 'similar shounen' — say what specifically, e.g., 'shared central conceit of justified revenge'). OMIT this field if no reviewer mentioned a comparison."],
  "consensus":   "2–4 sentence prose paragraph. Synthesize the reviewer take, including any concrete disagreement (name the arc/character/aspect reviewers split on). Avoid the generic 'highly acclaimed but with some criticism' framing."
}

Rules:
- The REVIEWS are your only source. Never invent characters, episode numbers, scenes, or comparisons that don't appear in them.
- If a bullet would have to be generic to fit, drop it. The output's value is in specificity.
- Output JSON only. No markdown, no commentary, no preamble.`

// ErrNoReviews is returned by Summarize / Ensure when an anime has no
// usable reviews to summarize. Callers (notably the lazy path) should
// treat this as a soft miss, not a fatal error.
var ErrNoReviews = errors.New("no usable reviews")

// Get returns the cached summary for an anime, or (zero, false, nil) if
// no row exists. The bool distinguishes "row missing" from "row exists
// but is empty."
func Get(ctx context.Context, pool *pgxpool.Pool, animeID int) (Summary, int, bool, error) {
	var (
		loved, criticized, adjectives, comparedTo []byte
		consensus                                 *string
		nReviews                                  int
	)
	err := pool.QueryRow(ctx, `
		SELECT loved, criticized, adjectives, compared_to,
		       consensus, n_reviews_used
		FROM anime_review_summary WHERE anime_id = $1
	`, animeID).Scan(&loved, &criticized, &adjectives, &comparedTo, &consensus, &nReviews)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Summary{}, 0, false, nil
		}
		return Summary{}, 0, false, err
	}
	out := Summary{}
	unmarshal := func(raw []byte, dst *[]string) {
		if len(raw) == 0 {
			return
		}
		_ = json.Unmarshal(raw, dst)
	}
	unmarshal(loved, &out.Loved)
	unmarshal(criticized, &out.Criticized)
	unmarshal(adjectives, &out.Adjectives)
	unmarshal(comparedTo, &out.ComparedTo)
	if consensus != nil {
		out.Consensus = *consensus
	}
	return out, nReviews, true, nil
}

// Summarize generates a fresh summary for an anime without persisting
// it. Bulk callers use this + Upsert separately; the lazy path uses
// Ensure.
func Summarize(ctx context.Context, pool *pgxpool.Pool, gc *gradient.Client, animeID int, model string, perQuartile int, lg *slog.Logger) (Summary, int, error) {
	if lg == nil {
		lg = slog.Default()
	}
	reviews, err := fetchDiverseReviews(ctx, pool, animeID, perQuartile)
	if err != nil {
		return Summary{}, 0, fmt.Errorf("fetch reviews: %w", err)
	}
	if len(reviews) == 0 {
		return Summary{}, 0, ErrNoReviews
	}
	userMsg := buildPrompt(reviews)

	sum, parseErr := callAndParse(ctx, gc, model, promptText, userMsg, lg)
	if parseErr != nil {
		retryPrompt := promptText + "\n\nIMPORTANT: Your previous attempt did not parse. Return EXACTLY one JSON object matching the schema. No prose, no markdown, no preamble."
		sum, parseErr = callAndParse(ctx, gc, model, retryPrompt, userMsg, lg)
		if parseErr != nil {
			return Summary{}, 0, fmt.Errorf("parse after retry: %w", parseErr)
		}
	}
	sum.ComparedTo = groundComparedTo(sum.ComparedTo, userMsg)
	sum.Loved = stripBulletMarkers(sum.Loved)
	sum.Criticized = stripBulletMarkers(sum.Criticized)
	return sum, len(reviews), nil
}

// Upsert writes a summary to anime_review_summary, overwriting any
// existing row.
func Upsert(ctx context.Context, pool *pgxpool.Pool, animeID int, s Summary, model string, nReviews int) error {
	mar := func(v []string) []byte {
		if v == nil {
			v = []string{}
		}
		b, _ := json.Marshal(v)
		return b
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO anime_review_summary
			(anime_id, loved, criticized, adjectives, compared_to, consensus, n_reviews_used, model, generated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
		ON CONFLICT (anime_id) DO UPDATE SET
			loved = EXCLUDED.loved,
			criticized = EXCLUDED.criticized,
			adjectives = EXCLUDED.adjectives,
			compared_to = EXCLUDED.compared_to,
			consensus = EXCLUDED.consensus,
			n_reviews_used = EXCLUDED.n_reviews_used,
			model = EXCLUDED.model,
			generated_at = NOW()
	`, animeID, mar(s.Loved), mar(s.Criticized), mar(s.Adjectives), mar(s.ComparedTo), s.Consensus, nReviews, model)
	return err
}

// Ensure returns a usable summary for an anime, generating + persisting
// one on the fly if the cache is empty. Returns ErrNoReviews if the
// anime has no eligible review rows to summarize from; callers should
// treat that as a soft miss.
func Ensure(ctx context.Context, pool *pgxpool.Pool, gc *gradient.Client, animeID int) (Summary, int, error) {
	if got, n, ok, err := Get(ctx, pool, animeID); err != nil {
		return Summary{}, 0, err
	} else if ok {
		return got, n, nil
	}
	sum, n, err := Summarize(ctx, pool, gc, animeID, DefaultModel, DefaultPerQuartile, slog.Default().With("anime_id", animeID))
	if err != nil {
		return Summary{}, 0, err
	}
	if err := Upsert(ctx, pool, animeID, sum, DefaultModel, n); err != nil {
		return Summary{}, 0, fmt.Errorf("upsert: %w", err)
	}
	return sum, n, nil
}
