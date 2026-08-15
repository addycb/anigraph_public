package daily

// Anti-repetition history layer. Three jobs:
//   1) Power the get_recent_artifacts tool the agent reads at the
//      start of every run (LLM-visible).
//   2) Provide a "blocked anime_id set" the hook computer filters
//      against, so today's hook menu never includes anime that
//      shipped recently (the LLM can't be tempted by what it can't see).
//   3) Validate finish-time picks server-side: reject reused anime
//      and theses too similar (jaccard over title words) to the last
//      N days.

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	historyWindowDaysForAgent    = 14 // what the agent sees via get_recent_artifacts
	historyWindowDaysForBlocking = 14 // hard ban for repeat anime_ids
	historyWindowDaysForTheses   = 30 // similarity check against thesis
	maxThesisJaccardOverlap      = 0.55
)

// RecentArtifact is the LLM-facing shape returned by
// get_recent_artifacts. Intentionally compact — every byte sits in
// the agent's context for the rest of the run.
type RecentArtifact struct {
	Date     string `json:"date"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Audience string `json:"audience"`
	Thesis   string `json:"thesis"`
	AnimeIDs []int  `json:"anime_ids"`
}

// LoadRecent reads the prior N days for the agent (and for the
// finish-time validator). Returns newest first.
func LoadRecent(ctx context.Context, pool *pgxpool.Pool, asOf time.Time, days int) ([]RecentArtifact, error) {
	rows, err := pool.Query(ctx, `
		SELECT date, kind, payload
		FROM daily_artifact
		WHERE date >= $1::date - $2::int AND date < $1::date
		ORDER BY date DESC
	`, asOf.UTC().Format("2006-01-02"), days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []RecentArtifact{}
	for rows.Next() {
		var dateT time.Time
		var kind string
		var rawPayload []byte
		if err := rows.Scan(&dateT, &kind, &rawPayload); err != nil {
			return nil, err
		}
		var p struct {
			Title           string `json:"title"`
			Audience        string `json:"audience"`
			ThesisParagraph string `json:"thesis_paragraph"`
			Picks           []struct {
				AnimeID int `json:"anime_id"`
			} `json:"picks"`
		}
		if err := json.Unmarshal(rawPayload, &p); err != nil {
			continue
		}
		ids := make([]int, 0, len(p.Picks))
		for _, pk := range p.Picks {
			ids = append(ids, pk.AnimeID)
		}
		out = append(out, RecentArtifact{
			Date:     dateT.UTC().Format("2006-01-02"),
			Kind:     kind,
			Title:    p.Title,
			Audience: p.Audience,
			Thesis:   p.ThesisParagraph,
			AnimeIDs: ids,
		})
	}
	return out, nil
}

// BlockedAnimeIDs returns the union of every anime_id picked in the
// last N days. Used by the hook computer to filter candidates BEFORE
// the agent sees them — the cleanest form of anti-repetition is data
// the LLM can't reach.
func BlockedAnimeIDs(ctx context.Context, pool *pgxpool.Pool, asOf time.Time, days int) (map[int]bool, error) {
	rows, err := pool.Query(ctx, `
		SELECT payload->'picks'
		FROM daily_artifact
		WHERE date >= $1::date - $2::int AND date < $1::date
	`, asOf.UTC().Format("2006-01-02"), days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	blocked := map[int]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var picks []struct {
			AnimeID int `json:"anime_id"`
		}
		if err := json.Unmarshal(raw, &picks); err != nil {
			continue
		}
		for _, p := range picks {
			if p.AnimeID > 0 {
				blocked[p.AnimeID] = true
			}
		}
	}
	return blocked, nil
}

// ValidateNoRepeats inspects a proposed finish() against history.
// Returns the first violation as an error, or nil if clean.
//
// Called from runFinish() after schema-level checks but before
// state.Final is set, so the agent can recover (we feed the error
// back as a tool result and let it try again).
func ValidateNoRepeats(ctx context.Context, pool *pgxpool.Pool, asOf time.Time, thesisParagraph string, animeIDs []int) error {
	blocked, err := BlockedAnimeIDs(ctx, pool, asOf, historyWindowDaysForBlocking)
	if err != nil {
		return nil // fail open: if the DB hiccups, don't block publication
	}
	for _, id := range animeIDs {
		if blocked[id] {
			return &repeatError{
				kind:  "anime",
				value: idStr(id),
				msg:   "anime_id appeared in a daily artifact within the last 14 days",
			}
		}
	}

	recent, err := LoadRecent(ctx, pool, asOf, historyWindowDaysForTheses)
	if err != nil {
		return nil
	}
	tokens := tokenize(thesisParagraph)
	for _, r := range recent {
		if jaccard(tokens, tokenize(r.Thesis)) > maxThesisJaccardOverlap {
			return &repeatError{
				kind:  "thesis",
				value: r.Date,
				msg:   "thesis is too similar to the one from " + r.Date + " — revise the angle",
			}
		}
	}
	return nil
}

// repeatError is a structured error so the agent loop can identify
// repeat-violations specifically (vs. schema errors) and decide
// whether to retry.
type repeatError struct {
	kind, value, msg string
}

func (e *repeatError) Error() string { return e.msg }

// tokenize lowercases and strips punctuation, returning a set of
// content words longer than 3 chars. Short words (the, and, that) are
// dropped to make jaccard meaningful on theses ~150 chars long.
func tokenize(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range tokenSplitter.Split(strings.ToLower(s), -1) {
		if len(w) > 3 {
			out[w] = true
		}
	}
	return out
}

var tokenSplitter = regexp.MustCompile(`[^a-z0-9]+`)

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func idStr(id int) string { return strings.TrimSpace(intToStr(id)) }

// avoid pulling fmt for one call
func intToStr(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
