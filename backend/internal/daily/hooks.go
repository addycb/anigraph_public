// Package daily implements the "Daily Rabbit Hole" feature: an
// LLM-curated reel where 4–6 sakuga clips play in sequence to support
// a thesis the agent committed to before picking anything.
//
// This file (hooks.go) is Stage 0 of the nightly pipeline. It
// pre-computes the menu of "why today" anchors the agent can build a
// thesis from. Every hook is filtered to anime with at least one
// sakuga clip — otherwise the agent burns turns on candidates it
// could never use.
package daily

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"anigraph/backend/internal/logging"

	"github.com/jackc/pgx/v5/pgxpool"
)

var hooksLogger = logging.Component("daily_hooks")

// HookKind values are the menu entries the agent sees via the
// get_daily_hooks tool. Keep this list narrow — every kind here is
// something the agent has been instructed how to riff on.
type HookKind string

const (
	HookAnniversary          HookKind = "anniversary"
	HookStaffBirthday        HookKind = "staff_birthday"
	HookDebutThisWeek        HookKind = "debut_this_week"
	HookRecentlyCompleted    HookKind = "recently_completed"
	HookTrending             HookKind = "trending"
	HookNeglectedAnniversary HookKind = "neglected_anniversary"
)

// AllHookKinds is the registration order; the agent receives hooks in
// this sequence which biases (without forcing) what it picks first.
var AllHookKinds = []HookKind{
	HookAnniversary,
	HookStaffBirthday,
	HookNeglectedAnniversary,
	HookDebutThisWeek,
	HookRecentlyCompleted,
	HookTrending,
}

// HookBundle is what the get_daily_hooks tool returns to the agent —
// shape is intentionally simple (kind → list of records) so the LLM
// can parse it without scaffolding.
type HookBundle struct {
	Date  string                        `json:"date"`
	Hooks map[HookKind][]map[string]any `json:"hooks"`
}

// HooksComputer refreshes daily_hook_cache for a given date.
type HooksComputer struct {
	pool *pgxpool.Pool
}

func NewHooksComputer(pool *pgxpool.Pool) *HooksComputer {
	return &HooksComputer{pool: pool}
}

// Refresh recomputes every hook kind for the date and upserts into
// daily_hook_cache. Idempotent — safe to re-run.
//
// Blocked anime (those that appeared in the prior 14 days of
// artifacts) are filtered out of each hook list AFTER the DB query so
// the agent never even sees them. This is the strongest anti-repetition
// layer — the model can't be tempted by candidates it can't reach.
func (h *HooksComputer) Refresh(ctx context.Context, date time.Time) (*HookBundle, error) {
	date = date.UTC()
	bundle := &HookBundle{
		Date:  date.Format("2006-01-02"),
		Hooks: map[HookKind][]map[string]any{},
	}

	blocked, err := BlockedAnimeIDs(ctx, h.pool, date, historyWindowDaysForBlocking)
	if err != nil {
		hooksLogger.Warn("blocked-anime lookup failed; proceeding unfiltered", "error", err)
		blocked = map[int]bool{}
	}

	computers := map[HookKind]func(context.Context, time.Time) ([]map[string]any, error){
		HookAnniversary:          h.computeAnniversaries,
		HookStaffBirthday:        h.computeStaffBirthdays,
		HookDebutThisWeek:        h.computeDebuts,
		HookRecentlyCompleted:    h.computeRecentlyCompleted,
		HookTrending:             h.computeTrending,
		HookNeglectedAnniversary: h.computeNeglectedAnniversaries,
	}

	for _, kind := range AllHookKinds {
		fn := computers[kind]
		rows, err := fn(ctx, date)
		if err != nil {
			hooksLogger.Warn("hook compute failed", "kind", kind, "error", err)
			rows = nil // keep going; partial hook menu is better than no menu
		}
		rows = filterBlocked(rows, blocked)
		bundle.Hooks[kind] = rows
		if err := h.upsertCache(ctx, date, kind, rows); err != nil {
			return nil, fmt.Errorf("upsert %s: %w", kind, err)
		}
	}

	return bundle, nil
}

// filterBlocked drops hook entries whose anime_id was used in the
// recent window. Entries without an anime_id (staff_birthday) pass
// through untouched.
func filterBlocked(rows []map[string]any, blocked map[int]bool) []map[string]any {
	if len(blocked) == 0 {
		return rows
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		id := 0
		if v, ok := r["anime_id"].(int); ok {
			id = v
		}
		if id != 0 && blocked[id] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// LoadBundle reads what Refresh wrote — used by the get_daily_hooks
// tool so the agent doesn't recompute on every call.
func (h *HooksComputer) LoadBundle(ctx context.Context, date time.Time) (*HookBundle, error) {
	date = date.UTC()
	bundle := &HookBundle{
		Date:  date.Format("2006-01-02"),
		Hooks: map[HookKind][]map[string]any{},
	}
	rows, err := h.pool.Query(ctx, `
		SELECT kind, payload FROM daily_hook_cache WHERE date = $1
	`, date.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var raw []byte
		if err := rows.Scan(&kind, &raw); err != nil {
			return nil, err
		}
		var items []map[string]any
		if err := json.Unmarshal(raw, &items); err != nil {
			hooksLogger.Warn("bad cached hook json", "kind", kind, "error", err)
			continue
		}
		bundle.Hooks[HookKind(kind)] = items
	}
	return bundle, nil
}

func (h *HooksComputer) upsertCache(ctx context.Context, date time.Time, kind HookKind, items []map[string]any) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = h.pool.Exec(ctx, `
		INSERT INTO daily_hook_cache (date, kind, payload)
		VALUES ($1, $2, $3)
		ON CONFLICT (date, kind) DO UPDATE SET payload = EXCLUDED.payload
	`, date.Format("2006-01-02"), string(kind), raw)
	return err
}

// ---------------------------------------------------------------------------
// Individual hook computers — all filter to anime with sakuga clips.
// ---------------------------------------------------------------------------

const minClipsRequired = 1

// computeAnniversaries: shows whose start_date matches today's month/day,
// milestone years preferred (1, 5, 10, 15, 20, 25, 30+). Returns up
// to 20 candidates ranked by mean_score.
func (h *HooksComputer) computeAnniversaries(ctx context.Context, date time.Time) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT id, COALESCE(title_english, title_romaji, title) AS title,
		       EXTRACT(YEAR FROM start_date)::int AS year,
		       COALESCE(mean_score, 0)::float AS mean_score,
		       COALESCE(sakugabooru_clip_count, 0) AS clip_count,
		       $1 - EXTRACT(YEAR FROM start_date)::int AS years_ago
		FROM anime
		WHERE start_date IS NOT NULL
		  AND EXTRACT(MONTH FROM start_date) = $2
		  AND EXTRACT(DAY FROM start_date) = $3
		  AND COALESCE(sakugabooru_clip_count, 0) >= $4
		  AND start_date < CURRENT_DATE
		ORDER BY
		  CASE WHEN ($1 - EXTRACT(YEAR FROM start_date)::int) IN (1,5,10,15,20,25,30,35,40)
		       THEN 0 ELSE 1 END,
		  mean_score DESC NULLS LAST,
		  popularity DESC NULLS LAST
		LIMIT 20
	`, date.Year(), int(date.Month()), date.Day(), minClipsRequired)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, year, clipCount, yearsAgo int
		var title string
		var meanScore float64
		if err := rows.Scan(&id, &title, &year, &meanScore, &clipCount, &yearsAgo); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"anime_id":   id,
			"title":      title,
			"year":       year,
			"years_ago":  yearsAgo,
			"mean_score": meanScore,
			"clip_count": clipCount,
		})
	}
	return out, nil
}

// computeStaffBirthdays: staff whose date_of_birth_month/day matches
// today, ranked by total sakugabooru clip count (proxy for "notable
// to the sakuga audience"). Excludes staff already dead.
func (h *HooksComputer) computeStaffBirthdays(ctx context.Context, date time.Time) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT s.staff_id,
		       COALESCE(s.name_en, s.name_ja, s.pen_name_en, s.pen_name_ja) AS name,
		       s.date_of_birth_year,
		       COUNT(ssp.post_id) AS clip_count
		FROM staff s
		LEFT JOIN staff_sakugabooru_post ssp ON ssp.staff_id = s.staff_id
		WHERE s.date_of_birth_month = $1
		  AND s.date_of_birth_day = $2
		  AND s.date_of_death_year IS NULL
		GROUP BY s.staff_id, s.name_en, s.name_ja, s.pen_name_en, s.pen_name_ja, s.date_of_birth_year
		HAVING COUNT(ssp.post_id) > 0
		ORDER BY clip_count DESC
		LIMIT 10
	`, int(date.Month()), date.Day())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var staffID, clipCount int
		var name string
		var birthYear *int
		if err := rows.Scan(&staffID, &name, &birthYear, &clipCount); err != nil {
			return nil, err
		}
		entry := map[string]any{
			"staff_id":   staffID,
			"name":       name,
			"clip_count": clipCount,
		}
		if birthYear != nil {
			entry["age_today"] = date.Year() - *birthYear
		}
		out = append(out, entry)
	}
	return out, nil
}

// computeDebuts: currently-airing shows that started in the last 7
// days. Strong signal for "new thing people are discovering."
func (h *HooksComputer) computeDebuts(ctx context.Context, date time.Time) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT id, COALESCE(title_english, title_romaji, title) AS title,
		       start_date, COALESCE(sakugabooru_clip_count, 0)
		FROM anime
		WHERE status IN ('RELEASING', 'NOT_YET_RELEASED')
		  AND start_date IS NOT NULL
		  AND start_date BETWEEN $1::date - INTERVAL '7 days' AND $1::date
		ORDER BY COALESCE(popularity, 0) DESC NULLS LAST
		LIMIT 10
	`, date.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, clipCount int
		var title string
		var startDate time.Time
		if err := rows.Scan(&id, &title, &startDate, &clipCount); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"anime_id":   id,
			"title":      title,
			"start_date": startDate.Format("2006-01-02"),
			"clip_count": clipCount,
		})
	}
	return out, nil
}

// computeRecentlyCompleted: shows that finished airing in the last 14
// days. People who just finished are looking for "what's next."
func (h *HooksComputer) computeRecentlyCompleted(ctx context.Context, date time.Time) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT id, COALESCE(title_english, title_romaji, title) AS title,
		       end_date, COALESCE(mean_score, 0)::float,
		       COALESCE(sakugabooru_clip_count, 0)
		FROM anime
		WHERE status = 'FINISHED'
		  AND end_date IS NOT NULL
		  AND end_date BETWEEN $1::date - INTERVAL '14 days' AND $1::date
		  AND COALESCE(sakugabooru_clip_count, 0) >= $2
		ORDER BY mean_score DESC NULLS LAST, popularity DESC NULLS LAST
		LIMIT 10
	`, date.Format("2006-01-02"), minClipsRequired)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, clipCount int
		var title string
		var endDate time.Time
		var meanScore float64
		if err := rows.Scan(&id, &title, &endDate, &meanScore, &clipCount); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"anime_id":   id,
			"title":      title,
			"end_date":   endDate.Format("2006-01-02"),
			"mean_score": meanScore,
			"clip_count": clipCount,
		})
	}
	return out, nil
}

// computeTrending: top by AniList trending column. No date filter —
// pure "what's hot now." Limited to shows with clips so the agent has
// something to build the reel from.
func (h *HooksComputer) computeTrending(ctx context.Context, date time.Time) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT id, COALESCE(title_english, title_romaji, title) AS title,
		       EXTRACT(YEAR FROM start_date)::int AS year,
		       COALESCE(trending, 0), COALESCE(sakugabooru_clip_count, 0)
		FROM anime
		WHERE COALESCE(trending, 0) > 0
		  AND COALESCE(sakugabooru_clip_count, 0) >= $1
		ORDER BY trending DESC
		LIMIT 20
	`, minClipsRequired)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, trending, clipCount int
		var title string
		var year *int
		if err := rows.Scan(&id, &title, &year, &trending, &clipCount); err != nil {
			return nil, err
		}
		entry := map[string]any{
			"anime_id":   id,
			"title":      title,
			"trending":   trending,
			"clip_count": clipCount,
		}
		if year != nil {
			entry["year"] = *year
		}
		out = append(out, entry)
	}
	return out, nil
}

// computeNeglectedAnniversaries: anniversary anime that scored well
// but aren't currently popular. Lets the agent pitch "forgotten
// classic" theses — its own kind of bait for the "I've seen everything
// new" subset of viewers.
func (h *HooksComputer) computeNeglectedAnniversaries(ctx context.Context, date time.Time) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT id, COALESCE(title_english, title_romaji, title) AS title,
		       EXTRACT(YEAR FROM start_date)::int AS year,
		       COALESCE(mean_score, 0)::float,
		       COALESCE(popularity, 0),
		       COALESCE(sakugabooru_clip_count, 0),
		       $1 - EXTRACT(YEAR FROM start_date)::int AS years_ago
		FROM anime
		WHERE start_date IS NOT NULL
		  AND EXTRACT(MONTH FROM start_date) = $2
		  AND EXTRACT(DAY FROM start_date) = $3
		  AND COALESCE(mean_score, 0) >= 7.5
		  AND COALESCE(trending, 0) = 0
		  AND COALESCE(popularity, 0) < 50000
		  AND COALESCE(sakugabooru_clip_count, 0) >= $4
		  AND start_date < CURRENT_DATE
		ORDER BY mean_score DESC
		LIMIT 10
	`, date.Year(), int(date.Month()), date.Day(), minClipsRequired)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, popularity, clipCount, yearsAgo int
		var title string
		var year int
		var meanScore float64
		if err := rows.Scan(&id, &title, &year, &meanScore, &popularity, &clipCount, &yearsAgo); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"anime_id":   id,
			"title":      title,
			"year":       year,
			"years_ago":  yearsAgo,
			"mean_score": meanScore,
			"popularity": popularity,
			"clip_count": clipCount,
		})
	}
	return out, nil
}
