package daily

// ArtifactKind selection. The reel ("rabbit_hole") only works when
// today's hook anime have enough sakuga clips — without that, the
// agent burns turns rejecting clipless candidates and the reel
// renderer has nothing to assemble. So we keep two clip-free
// alternatives in rotation:
//
//   - pair: two embedding-distant anime the agent argues are spiritually
//     adjacent. Renders to a single OG card (two posters + bridge).
//   - path: a 5-step lineage walk through the catalog. Renders to a
//     chained-poster card.
//
// pickKind() is intentionally deterministic — based on hook data + a
// 7-day rotation cap — rather than letting the LLM choose. The LLM is
// good at curation; it's bad at noticing "we've done three reels in a
// row." Variety has to come from outside the model.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type ArtifactKind string

const (
	KindRabbitHole ArtifactKind = "rabbit_hole"
	KindPair       ArtifactKind = "pair"
	KindPath       ArtifactKind = "path"
)

// kindCapPerWeek bounds how many of each kind we'll ship in any
// rolling 7-day window. The numbers don't have to sum to 7 — they're
// independent ceilings, and the selector falls through to the next
// eligible kind if today's first choice is capped out.
var kindCapPerWeek = map[ArtifactKind]int{
	KindRabbitHole: 3,
	KindPair:       2,
	KindPath:       2,
}

// rabbitHoleClipFloor is the minimum number of hook anime (across all
// hook kinds) that must each have >=3 sakuga clips for the reel kind
// to be considered viable. Below this floor, the agent struggles to
// assemble 4–6 distinct picks.
const rabbitHoleClipFloor = 4

// pickKind chooses today's artifact kind. Inputs are read fresh from
// the DB so the selector can rerun deterministically (e.g., under
// --force).
func pickKind(ctx context.Context, pool *pgxpool.Pool, bundle *HookBundle, date time.Time) (ArtifactKind, string, error) {
	// 1) Count how many hook anime have enough clips for a reel.
	clipCandidates := countClipReadyHookAnime(bundle)

	// 2) Pull rotation counts for the last 7 days.
	counts, err := recentKindCounts(ctx, pool, date, 7)
	if err != nil {
		return "", "", err
	}

	// 3) Try kinds in priority order: rabbit_hole if clip-rich,
	//    otherwise pair (more curatorial), otherwise path.
	tryOrder := []ArtifactKind{KindRabbitHole, KindPair, KindPath}
	for _, k := range tryOrder {
		reason := ""
		if k == KindRabbitHole && clipCandidates < rabbitHoleClipFloor {
			continue
		}
		if counts[k] >= kindCapPerWeek[k] {
			continue
		}
		switch k {
		case KindRabbitHole:
			reason = "clip-rich hooks available, under weekly reel cap"
		case KindPair:
			reason = "fewer clip-bearing hooks; rotating to pair"
		case KindPath:
			reason = "pair cap or rabbit_hole cap reached; falling back to path"
		}
		return k, reason, nil
	}
	// Every kind capped out? Allow path anyway — it has the smallest
	// data dependency and never fails.
	return KindPath, "all kinds at weekly cap; defaulting to path", nil
}

// countClipReadyHookAnime walks every hook kind, counts anime whose
// clip_count >= 3. Same anime appearing under multiple hooks counts
// once (de-duped).
func countClipReadyHookAnime(bundle *HookBundle) int {
	seen := map[int]bool{}
	for _, items := range bundle.Hooks {
		for _, item := range items {
			id, ok := item["anime_id"].(int)
			if !ok {
				// JSON unmarshal yields float64; tolerate both.
				if f, ok := item["anime_id"].(float64); ok {
					id = int(f)
				}
			}
			if id == 0 {
				continue
			}
			cc, _ := item["clip_count"].(int)
			if cc == 0 {
				if f, ok := item["clip_count"].(float64); ok {
					cc = int(f)
				}
			}
			if cc >= 3 {
				seen[id] = true
			}
		}
	}
	return len(seen)
}

// recentKindCounts returns count-by-kind across the prior N days
// (exclusive of `date` itself, so a re-run with --force doesn't
// double-count today).
func recentKindCounts(ctx context.Context, pool *pgxpool.Pool, date time.Time, days int) (map[ArtifactKind]int, error) {
	counts := map[ArtifactKind]int{}
	rows, err := pool.Query(ctx, `
		SELECT kind, COUNT(*)
		FROM daily_artifact
		WHERE date >= $1::date - $2::int AND date < $1::date
		GROUP BY kind
	`, date.UTC().Format("2006-01-02"), days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		counts[ArtifactKind(k)] = n
	}
	return counts, nil
}
