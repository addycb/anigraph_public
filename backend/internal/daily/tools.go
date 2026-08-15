package daily

// Tool implementations exposed to the agent loop. The whitelist is
// enforced by name in dispatch() — anything not in this map is
// invisible to the LLM no matter what it asks for.
//
// All tools are read-only and parameterless beyond what's declared in
// their JSONSchema. The two terminator tools (commit_thesis, finish)
// mutate run-local state in AgentState rather than touching the DB.
//
// Each tool returns a Go value that becomes the JSON "content" of the
// tool result the model sees. Keep payloads small — every byte sits in
// the agent's context window for the rest of the run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/reviewsummary"
	"anigraph/backend/internal/sakugabooru"

	"github.com/jackc/pgx/v5/pgxpool"
)

var toolsLogger = logging.Component("daily_tools")

// ToolName values are the single source of truth for the whitelist.
type ToolName string

const (
	ToolGetDailyHooks         ToolName = "get_daily_hooks"
	ToolGetRecentArtifacts    ToolName = "get_recent_artifacts"
	ToolLookupAnime           ToolName = "lookup_anime"
	ToolFindSimilar           ToolName = "find_similar"
	ToolSearchByTags          ToolName = "search_by_tags"
	ToolGetStaffWorks         ToolName = "get_staff_works"
	ToolGetStudioWorks        ToolName = "get_studio_works"
	ToolGetFranchiseRelations ToolName = "get_franchise_relations"
	ToolGetAnime              ToolName = "get_anime"
	ToolGetAnimeDeep          ToolName = "get_anime_deep"
	ToolGetStaffBio           ToolName = "get_staff_bio"
	ToolCompare               ToolName = "compare"
	ToolGetSakugaClips        ToolName = "get_sakuga_clips"
	ToolDescribeClip          ToolName = "describe_clip"
	ToolCommitThesis          ToolName = "commit_thesis"
	ToolReviseThesis          ToolName = "revise_thesis"
	ToolFinish                ToolName = "finish"
)

// toolsForKind returns the whitelist of tools exposed to the agent
// for a given artifact kind. Tools NOT in this set are invisible to
// the LLM — the schema isn't sent, and Dispatch refuses to execute
// them. Non-reel kinds (pair/path) intentionally lose access to
// sakuga tools so the agent can't get distracted by clips that won't
// appear in the artifact.
func toolsForKind(k ArtifactKind) map[ToolName]bool {
	base := map[ToolName]bool{
		ToolGetDailyHooks:         true,
		ToolGetRecentArtifacts:    true,
		ToolLookupAnime:           true,
		ToolFindSimilar:           true,
		ToolSearchByTags:          true,
		ToolGetStaffWorks:         true,
		ToolGetStudioWorks:        true,
		ToolGetFranchiseRelations: true,
		ToolGetAnime:              true,
		ToolGetAnimeDeep:          true,
		ToolGetStaffBio:           true,
		ToolCompare:               true,
		ToolCommitThesis:          true,
		ToolReviseThesis:          true,
		ToolFinish:                true,
	}
	if k == KindRabbitHole {
		base[ToolGetSakugaClips] = true
		base[ToolDescribeClip] = true
	}
	return base
}

// ToolRegistry wires DB + downloader + VLM into one struct the agent
// loop dispatches against. Construct once per run.
type ToolRegistry struct {
	pool       *pgxpool.Pool
	hooks      *HooksComputer
	downloader *sakugabooru.Downloader
	describer  *Describer
	gradient   *gradient.Client
	state      *AgentState
	date       time.Time

	// blockedAnime is the set of anime_ids picked in the last 14 days.
	// Search-style tools filter results through this so the agent
	// never sees recently-used candidates. Snapshot at construction;
	// finish() still re-validates as the safety net.
	blockedAnime map[int]bool
}

func NewToolRegistry(pool *pgxpool.Pool, dl *sakugabooru.Downloader, desc *Describer, gc *gradient.Client, state *AgentState, date time.Time) *ToolRegistry {
	blocked, err := BlockedAnimeIDs(context.Background(), pool, date, historyWindowDaysForBlocking)
	if err != nil {
		// Fail open: the finish-time validator catches anything we miss.
		blocked = map[int]bool{}
	}
	return &ToolRegistry{
		pool:         pool,
		hooks:        NewHooksComputer(pool),
		downloader:   dl,
		describer:    desc,
		gradient:     gc,
		state:        state,
		date:         date,
		blockedAnime: blocked,
	}
}

// Dispatch enforces the whitelist and routes to the impl. Returns the
// tool's JSON-serializable result, or an error result the agent can
// recover from. A returned (nil, err) means "abort the run entirely"
// — distinguish from a structured error map embedded in result.
func (r *ToolRegistry) Dispatch(ctx context.Context, name string, args json.RawMessage) (any, error) {
	tn := ToolName(name)
	result, err := r.dispatch(ctx, tn, name, args)
	if err == nil && isTerminator(tn) {
		if m, ok := result.(map[string]any); ok {
			if e, ok := m["error"].(string); ok && e != "" {
				r.state.LastTerminatorError = fmt.Sprintf("%s: %s", name, e)
				toolsLogger.Warn("terminator rejected", "tool", name, "error", e)
			}
		}
	}
	return result, err
}

func isTerminator(tn ToolName) bool {
	return tn == ToolCommitThesis || tn == ToolReviseThesis || tn == ToolFinish
}

func (r *ToolRegistry) dispatch(ctx context.Context, tn ToolName, name string, args json.RawMessage) (any, error) {

	// Cap first, BEFORE whitelist check. Otherwise a misbehaving
	// model could spam unknown tool names indefinitely (each
	// rejected, none counted) and burn the loop-iteration budget.
	// Every dispatch attempt counts.
	if r.state.ToolCalls >= MaxToolCalls && tn != ToolFinish {
		return map[string]any{
			"error": fmt.Sprintf("hard cap of %d tool calls reached; you must call finish now", MaxToolCalls),
		}, nil
	}
	r.state.ToolCalls++
	r.state.ToolCallsByName[name]++

	// Per-kind whitelist. Tools not in the kind's set return an error
	// result — the LLM may try once, see the error, and move on.
	if !toolsForKind(r.state.Kind)[tn] {
		return map[string]any{
			"error": fmt.Sprintf("tool %q is not available for kind %q", name, r.state.Kind),
		}, nil
	}

	switch tn {
	case ToolGetDailyHooks:
		return r.runGetDailyHooks(ctx)
	case ToolGetRecentArtifacts:
		return r.runGetRecentArtifacts(ctx, args)
	case ToolLookupAnime:
		return r.runLookupAnime(ctx, args)
	case ToolFindSimilar:
		return r.runFindSimilar(ctx, args)
	case ToolSearchByTags:
		return r.runSearchByTags(ctx, args)
	case ToolGetStaffWorks:
		return r.runGetStaffWorks(ctx, args)
	case ToolGetStudioWorks:
		return r.runGetStudioWorks(ctx, args)
	case ToolGetFranchiseRelations:
		return r.runGetFranchiseRelations(ctx, args)
	case ToolGetAnime:
		return r.runGetAnime(ctx, args)
	case ToolGetAnimeDeep:
		return r.runGetAnimeDeep(ctx, args)
	case ToolGetStaffBio:
		return r.runGetStaffBio(ctx, args)
	case ToolCompare:
		return r.runCompare(ctx, args)
	case ToolGetSakugaClips:
		return r.runGetSakugaClips(ctx, args)
	case ToolDescribeClip:
		return r.runDescribeClip(ctx, args)
	case ToolCommitThesis:
		return r.runCommitThesis(args)
	case ToolReviseThesis:
		return r.runReviseThesis(args)
	case ToolFinish:
		return r.runFinish(ctx, args)
	}
	// Whitelist miss — tell the model, don't execute anything.
	return map[string]any{
		"error": fmt.Sprintf("unknown tool %q; available tools are listed in the tools field", name),
	}, nil
}

// ---------------------------------------------------------------------------
// JSONSchema definitions (OpenAI tool format)
// ---------------------------------------------------------------------------

// ToolSchemas returns the full schema set. Callers pass it through
// ToolSchemasFor(kind) to drop schemas for tools that kind doesn't
// expose — keeps the model from "discovering" tools it isn't allowed
// to call.
func ToolSchemasFor(kind ArtifactKind) []map[string]any {
	allowed := toolsForKind(kind)
	out := []map[string]any{}
	for _, s := range ToolSchemas() {
		fn, ok := s["function"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := fn["name"].(string)
		if allowed[ToolName(name)] {
			out = append(out, s)
		}
	}
	return out
}

// ToolSchemas returns the schema list passed to the model's `tools`
// field. Schemas are intentionally tight — every property is documented
// so the LLM doesn't have to guess.
func ToolSchemas() []map[string]any {
	type prop map[string]any
	objSchema := func(props prop, required ...string) map[string]any {
		s := map[string]any{
			"type":       "object",
			"properties": props,
		}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	}
	tool := func(name, desc string, params map[string]any) map[string]any {
		return map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": desc,
				"parameters":  params,
			},
		}
	}

	intProp := prop{"type": "integer"}
	strProp := prop{"type": "string"}
	strArr := prop{"type": "array", "items": prop{"type": "string"}}
	intArr := prop{"type": "array", "items": prop{"type": "integer"}}

	return []map[string]any{
		tool(string(ToolGetDailyHooks),
			"Returns today's pre-computed hook menu (anniversaries, staff birthdays, debuts, etc.). Call exactly once at the start of phase 1.",
			objSchema(prop{})),
		tool(string(ToolGetRecentArtifacts),
			"Returns the last 14 days of published artifacts: title, audience, thesis, anime_ids picked. Call once before commit_thesis to make sure your angle isn't a repeat. Anime that appeared in any of these are BLOCKED from today's picks (server-side); using one will fail finish.",
			objSchema(prop{})),
		tool(string(ToolLookupAnime),
			"Look up an anime by title (English, romaji, or native). Returns up to 5 candidates with id, titles, year, format.",
			objSchema(prop{"query": strProp}, "query")),
		tool(string(ToolFindSimilar),
			"Return up to k anime most similar to the given anime, by cosine over description embeddings.",
			objSchema(prop{
				"anime_id":    intProp,
				"k":           prop{"type": "integer", "minimum": 1, "maximum": 10},
				"exclude_ids": intArr,
			}, "anime_id")),
		tool(string(ToolSearchByTags),
			"Filter anime by tag and genre constraints. any_of and all_of are tag name lists. Optional decade is the start-year decade (e.g. 2000 for the 2000s).",
			objSchema(prop{
				"any_of":    strArr,
				"all_of":    strArr,
				"exclude":   strArr,
				"decade":    intProp,
				"min_score": prop{"type": "number"},
				"limit":     prop{"type": "integer", "minimum": 1, "maximum": 20},
			})),
		tool(string(ToolGetStaffWorks),
			"List the anime a staff person worked on, ordered by weight (more significant roles first).",
			objSchema(prop{"staff_id": intProp}, "staff_id")),
		tool(string(ToolGetStudioWorks),
			"List the anime a studio produced, ordered by year then mean_score.",
			objSchema(prop{"studio_id": intProp}, "studio_id")),
		tool(string(ToolGetFranchiseRelations),
			"Return franchise relatives (prequel, sequel, side_story, spin_off, etc.) for an anime. Use this to avoid picking trivially related shows.",
			objSchema(prop{"anime_id": intProp}, "anime_id")),
		tool(string(ToolGetAnime),
			"Return a single anime's enriched record: titles, year, format, status, episodes, duration, popularity, mean_score, genres, top 8 tags (each with a 1-line description), studios with brief bios, sakugabooru_clip_count, and a truncated synopsis (~500 chars). Use this as the FIRST look at any candidate.",
			objSchema(prop{"anime_id": intProp}, "anime_id")),
		tool(string(ToolGetAnimeDeep),
			"Deep dive: full synopsis (~1500 chars), top 12 tags WITH descriptions, full studio bios, stripped wikipedia_production_html snippet, and reviewer_summary {loved, criticized, adjectives, compared_to, consensus, n_reviews}. EXPENSIVE in tokens — call ONLY on candidates you're seriously considering picking (typically 3–6 per run). The reviewer_summary is the strongest signal for what a real audience says about the show.",
			objSchema(prop{"anime_id": intProp}, "anime_id")),
		tool(string(ToolGetStaffBio),
			"Return a staff person's bio: name (en/ja/pen names), primary occupations, gender, a description snippet, top works summary. Use when building a thesis around a director / animator / composer.",
			objSchema(prop{"staff_id": intProp}, "staff_id")),
		tool(string(ToolCompare),
			"Compare two anime: similarity score and shared/distinct tags.",
			objSchema(prop{"id_a": intProp, "id_b": intProp}, "id_a", "id_b")),
		tool(string(ToolGetSakugaClips),
			"Return up to k sakuga clips for an anime, with staff_credits and any cached vlm_caption/motion_tags. file_url is NOT for the user — it's only used by describe_clip and reel assembly.",
			objSchema(prop{
				"anime_id": intProp,
				"k":        prop{"type": "integer", "minimum": 1, "maximum": 8},
			}, "anime_id")),
		tool(string(ToolDescribeClip),
			"Caption a sakuga clip with a VLM. Returns {one_line, motion_tags}. EXPENSIVE — capped at 8 per session. Use only when sakuga staff_credits aren't enough to judge whether a clip fits the thesis.",
			objSchema(prop{"post_id": intProp}, "post_id")),
		tool(string(ToolCommitThesis),
			"Phase-1 terminator. Commit to one audience + thesis. After this call, every pick must support the thesis.",
			objSchema(prop{
				"audience": strProp,
				"thesis":   strProp,
			}, "audience", "thesis")),
		tool(string(ToolReviseThesis),
			"Replace the committed thesis after curation revealed it doesn't hold. Max 2 revisions per session. Include why.",
			objSchema(prop{
				"new_audience": strProp,
				"new_thesis":   strProp,
				"reason":       strProp,
			}, "new_audience", "new_thesis", "reason")),
		tool(string(ToolFinish),
			"Publish the artifact. picks must be 4-6 entries. Each pick's clip_post_id and anime_id must have appeared in prior tool results.",
			objSchema(prop{
				"title":            strProp,
				"audience":         strProp,
				"thesis_paragraph": strProp,
				"picks": prop{
					"type":     "array",
					"minItems": 4,
					"maxItems": 6,
					"items": objSchema(prop{
						"anime_id":        intProp,
						"bridge_sentence": strProp,
						"clip_post_id":    intProp,
					}, "anime_id", "bridge_sentence", "clip_post_id"),
				},
			}, "title", "audience", "thesis_paragraph", "picks")),
	}
}

// ---------------------------------------------------------------------------
// Tool implementations
// ---------------------------------------------------------------------------

func (r *ToolRegistry) runGetDailyHooks(ctx context.Context) (any, error) {
	bundle, err := r.hooks.LoadBundle(ctx, r.date)
	if err != nil {
		return errResult(err), nil
	}
	return bundle, nil
}

// runGetRecentArtifacts returns the last 14 days. Anime appearing in
// these are also blocked server-side at finish, but we surface the
// list so the agent can plan around it instead of crashing into a
// finish-rejection.
func (r *ToolRegistry) runGetRecentArtifacts(ctx context.Context, _ json.RawMessage) (any, error) {
	recent, err := LoadRecent(ctx, r.pool, r.date, historyWindowDaysForAgent)
	if err != nil {
		return errResult(err), nil
	}
	return map[string]any{"recent": recent}, nil
}

func (r *ToolRegistry) runLookupAnime(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if strings.TrimSpace(args.Query) == "" {
		return errResult(errors.New("query is empty")), nil
	}
	q := "%" + strings.ToLower(args.Query) + "%"
	rows, err := r.pool.Query(ctx, `
		SELECT id, COALESCE(title_english, title_romaji, title) AS title,
		       EXTRACT(YEAR FROM start_date)::int AS year, format
		FROM anime
		WHERE LOWER(COALESCE(title, '')) LIKE $1
		   OR LOWER(COALESCE(title_english, '')) LIKE $1
		   OR LOWER(COALESCE(title_romaji, '')) LIKE $1
		ORDER BY COALESCE(popularity, 0) DESC NULLS LAST
		LIMIT 5
	`, q)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id int
		var title, format string
		var year *int
		if err := rows.Scan(&id, &title, &year, &format); err != nil {
			return errResult(err), nil
		}
		if r.blockedAnime[id] {
			continue
		}
		entry := map[string]any{"anime_id": id, "title": title, "format": format}
		if year != nil {
			entry["year"] = *year
		}
		r.state.recordAnime(id)
		out = append(out, entry)
	}
	return map[string]any{"results": out}, nil
}

func (r *ToolRegistry) runFindSimilar(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		AnimeID    int   `json:"anime_id"`
		K          int   `json:"k"`
		ExcludeIDs []int `json:"exclude_ids"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if args.AnimeID == 0 {
		return errResult(errors.New("anime_id required")), nil
	}
	if args.K <= 0 || args.K > 10 {
		args.K = 6
	}
	rows, err := r.pool.Query(ctx, `
		SELECT ar.recommended_anime_id, a.title,
		       COALESCE(a.title_english, a.title_romaji, a.title) AS display_title,
		       EXTRACT(YEAR FROM a.start_date)::int AS year,
		       ar.similarity::float,
		       COALESCE(a.sakugabooru_clip_count, 0)
		FROM anime_recommendation ar
		JOIN anime a ON a.id = ar.recommended_anime_id
		WHERE ar.anime_id = $1
		  AND ($2::int[] IS NULL OR ar.recommended_anime_id <> ALL($2))
		ORDER BY ar.similarity DESC
		LIMIT $3
	`, args.AnimeID, int32SliceOrNil(args.ExcludeIDs), args.K)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, clipCount int
		var title, displayTitle string
		var year *int
		var similarity float64
		if err := rows.Scan(&id, &title, &displayTitle, &year, &similarity, &clipCount); err != nil {
			return errResult(err), nil
		}
		if r.blockedAnime[id] {
			continue
		}
		entry := map[string]any{
			"anime_id":   id,
			"title":      displayTitle,
			"cosine":     similarity,
			"clip_count": clipCount,
		}
		if year != nil {
			entry["year"] = *year
		}
		r.state.recordAnime(id)
		out = append(out, entry)
	}
	return map[string]any{"results": out}, nil
}

func (r *ToolRegistry) runSearchByTags(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		AnyOf    []string `json:"any_of"`
		AllOf    []string `json:"all_of"`
		Exclude  []string `json:"exclude"`
		Decade   int      `json:"decade"`
		MinScore float64  `json:"min_score"`
		Limit    int      `json:"limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if args.Limit <= 0 || args.Limit > 20 {
		args.Limit = 20
	}

	// Resolve tag/genre names → ids. Tags and genres share namespace
	// for the LLM's convenience — it doesn't need to know which is which.
	resolveIDs := func(names []string) ([]int, error) {
		if len(names) == 0 {
			return nil, nil
		}
		ids := []int{}
		rows, err := r.pool.Query(ctx, `
			SELECT id FROM tag WHERE LOWER(name) = ANY($1)
			UNION
			SELECT id FROM genre WHERE LOWER(name) = ANY($1)
		`, lowerSlice(names))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return ids, nil
	}

	anyIDs, err := resolveIDs(args.AnyOf)
	if err != nil {
		return errResult(err), nil
	}
	allIDs, err := resolveIDs(args.AllOf)
	if err != nil {
		return errResult(err), nil
	}
	excludeIDs, err := resolveIDs(args.Exclude)
	if err != nil {
		return errResult(err), nil
	}

	// Build a dynamic query — pgx is fine with $N placeholders.
	conds := []string{"COALESCE(a.sakugabooru_clip_count, 0) >= 1"}
	pgArgs := []any{}
	push := func(v any) string {
		pgArgs = append(pgArgs, v)
		return fmt.Sprintf("$%d", len(pgArgs))
	}
	if len(anyIDs) > 0 {
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM anime_tag at WHERE at.anime_id = a.id AND at.tag_id = ANY(%s)) "+
				"OR EXISTS (SELECT 1 FROM anime_genre ag WHERE ag.anime_id = a.id AND ag.genre_id = ANY(%s))",
			push(anyIDs), push(anyIDs)))
	}
	for _, id := range allIDs {
		conds = append(conds, fmt.Sprintf(
			"(EXISTS (SELECT 1 FROM anime_tag at WHERE at.anime_id = a.id AND at.tag_id = %s) "+
				"OR EXISTS (SELECT 1 FROM anime_genre ag WHERE ag.anime_id = a.id AND ag.genre_id = %s))",
			push(id), push(id)))
	}
	if len(excludeIDs) > 0 {
		conds = append(conds, fmt.Sprintf(
			"NOT EXISTS (SELECT 1 FROM anime_tag at WHERE at.anime_id = a.id AND at.tag_id = ANY(%s)) "+
				"AND NOT EXISTS (SELECT 1 FROM anime_genre ag WHERE ag.anime_id = a.id AND ag.genre_id = ANY(%s))",
			push(excludeIDs), push(excludeIDs)))
	}
	if args.Decade > 0 {
		conds = append(conds, fmt.Sprintf(
			"EXTRACT(YEAR FROM a.start_date) BETWEEN %s AND %s",
			push(args.Decade), push(args.Decade+9)))
	}
	if args.MinScore > 0 {
		conds = append(conds, fmt.Sprintf("COALESCE(a.mean_score, 0) >= %s", push(args.MinScore)))
	}

	query := fmt.Sprintf(`
		SELECT a.id, COALESCE(a.title_english, a.title_romaji, a.title) AS title,
		       EXTRACT(YEAR FROM a.start_date)::int, COALESCE(a.mean_score, 0)::float,
		       COALESCE(a.sakugabooru_clip_count, 0)
		FROM anime a
		WHERE %s
		ORDER BY COALESCE(a.mean_score, 0) DESC, COALESCE(a.popularity, 0) DESC
		LIMIT %s
	`, strings.Join(conds, " AND "), push(args.Limit))

	rows, err := r.pool.Query(ctx, query, pgArgs...)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, clipCount int
		var title string
		var year *int
		var meanScore float64
		if err := rows.Scan(&id, &title, &year, &meanScore, &clipCount); err != nil {
			return errResult(err), nil
		}
		if r.blockedAnime[id] {
			continue
		}
		entry := map[string]any{
			"anime_id":   id,
			"title":      title,
			"mean_score": meanScore,
			"clip_count": clipCount,
		}
		if year != nil {
			entry["year"] = *year
		}
		r.state.recordAnime(id)
		out = append(out, entry)
	}
	return map[string]any{"results": out}, nil
}

func (r *ToolRegistry) runGetStaffWorks(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		StaffID int `json:"staff_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT a.id, COALESCE(a.title_english, a.title_romaji, a.title) AS title,
		       EXTRACT(YEAR FROM a.start_date)::int AS year,
		       ans.role, COALESCE(ans.weight, 0)::float,
		       COALESCE(a.sakugabooru_clip_count, 0)
		FROM anime_staff ans
		JOIN anime a ON a.id = ans.anime_id
		WHERE ans.staff_id = $1
		ORDER BY ans.weight DESC NULLS LAST, a.start_date DESC NULLS LAST
		LIMIT 30
	`, args.StaffID)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, clipCount int
		var title string
		var year *int
		var role []string
		var weight float64
		if err := rows.Scan(&id, &title, &year, &role, &weight, &clipCount); err != nil {
			return errResult(err), nil
		}
		if r.blockedAnime[id] {
			continue
		}
		entry := map[string]any{
			"anime_id":   id,
			"title":      title,
			"role":       role,
			"weight":     weight,
			"clip_count": clipCount,
		}
		if year != nil {
			entry["year"] = *year
		}
		r.state.recordAnime(id)
		out = append(out, entry)
	}
	return map[string]any{"results": out}, nil
}

func (r *ToolRegistry) runGetStudioWorks(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		StudioID int `json:"studio_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT a.id, COALESCE(a.title_english, a.title_romaji, a.title) AS title,
		       EXTRACT(YEAR FROM a.start_date)::int, COALESCE(a.mean_score, 0)::float,
		       COALESCE(a.sakugabooru_clip_count, 0), ast.is_main
		FROM anime_studio ast
		JOIN anime a ON a.id = ast.anime_id
		WHERE ast.studio_id = $1
		ORDER BY a.start_date DESC NULLS LAST, a.mean_score DESC NULLS LAST
		LIMIT 30
	`, args.StudioID)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id, clipCount int
		var title string
		var year *int
		var meanScore float64
		var isMain bool
		if err := rows.Scan(&id, &title, &year, &meanScore, &clipCount, &isMain); err != nil {
			return errResult(err), nil
		}
		if r.blockedAnime[id] {
			continue
		}
		entry := map[string]any{
			"anime_id":   id,
			"title":      title,
			"mean_score": meanScore,
			"clip_count": clipCount,
			"is_main":    isMain,
		}
		if year != nil {
			entry["year"] = *year
		}
		r.state.recordAnime(id)
		out = append(out, entry)
	}
	return map[string]any{"results": out}, nil
}

func (r *ToolRegistry) runGetFranchiseRelations(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		AnimeID int `json:"anime_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT ar.related_anime_id, COALESCE(a.title_english, a.title_romaji, a.title),
		       ar.relation_type
		FROM anime_relation ar
		JOIN anime a ON a.id = ar.related_anime_id
		WHERE ar.anime_id = $1
		ORDER BY ar.relation_type_rank NULLS LAST
		LIMIT 30
	`, args.AnimeID)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	out := []map[string]any{}
	for rows.Next() {
		var id int
		var title, relation string
		if err := rows.Scan(&id, &title, &relation); err != nil {
			return errResult(err), nil
		}
		out = append(out, map[string]any{
			"related_anime_id": id,
			"title":            title,
			"relation_type":    relation,
		})
	}
	return map[string]any{"relations": out}, nil
}

// runGetAnime is the lean default record. The agent should call this
// when first considering a candidate — it carries enough to judge fit
// (synopsis snippet, real engagement stats, tag descriptions) without
// blowing the token budget on long-form content.
func (r *ToolRegistry) runGetAnime(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		AnimeID int `json:"anime_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	row, err := r.scanAnimeCore(ctx, args.AnimeID)
	if err != nil {
		return errResult(err), nil
	}
	row["synopsis"] = truncateSynopsis(row["_synopsis_full"].(string), 500)
	delete(row, "_synopsis_full")

	row["tags"] = r.fetchTags(ctx, args.AnimeID, 8, true)
	row["genres"] = r.fetchGenres(ctx, args.AnimeID)
	row["studios"] = r.fetchStudios(ctx, args.AnimeID, 120) // brief bios

	r.state.recordAnime(row["anime_id"].(int))
	return row, nil
}

// runGetAnimeDeep is the heavy version. Carries the synopsis in full,
// every studio's bio, 12 tags with descriptions, the wikipedia
// production notes snippet, and the synthesized reviewer_summary —
// the strongest "what do real watchers say" signal we have.
//
// Expensive in tokens. The schema description warns the model to use
// it sparingly (3–6 calls per run, on candidates it's serious about).
func (r *ToolRegistry) runGetAnimeDeep(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		AnimeID int `json:"anime_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	row, err := r.scanAnimeCore(ctx, args.AnimeID)
	if err != nil {
		return errResult(err), nil
	}
	row["synopsis"] = truncateSynopsis(row["_synopsis_full"].(string), 1500)
	delete(row, "_synopsis_full")

	row["tags"] = r.fetchTags(ctx, args.AnimeID, 12, true)
	row["genres"] = r.fetchGenres(ctx, args.AnimeID)
	row["studios"] = r.fetchStudios(ctx, args.AnimeID, 400) // full bios

	if note := r.fetchProductionNotes(ctx, args.AnimeID, 1500); note != "" {
		row["production_notes"] = note
	}
	if summary := r.fetchReviewSummary(ctx, args.AnimeID); summary != nil {
		row["reviewer_summary"] = summary
	}

	r.state.recordAnime(row["anime_id"].(int))
	return row, nil
}

// runGetStaffBio surfaces a person's bio + light filmography roll-up.
// Use case: the agent wants to argue about a director's signature
// before walking their works in get_staff_works.
func (r *ToolRegistry) runGetStaffBio(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		StaffID int `json:"staff_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	var (
		staffID           int
		nameEn, nameJa    *string
		penEn, penJa      *string
		occupations       []string
		gender            *string
		description       *string
		dobYear, dobMonth *int
	)
	err := r.pool.QueryRow(ctx, `
		SELECT staff_id, name_en, name_ja, pen_name_en, pen_name_ja,
		       primary_occupations, gender, description,
		       date_of_birth_year, date_of_birth_month
		FROM staff WHERE staff_id = $1
	`, args.StaffID).Scan(&staffID, &nameEn, &nameJa, &penEn, &penJa,
		&occupations, &gender, &description, &dobYear, &dobMonth)
	if err != nil {
		return errResult(err), nil
	}

	out := map[string]any{"staff_id": staffID, "primary_occupations": occupations}
	addStr := func(k string, v *string) {
		if v != nil && *v != "" {
			out[k] = *v
		}
	}
	addStr("name_en", nameEn)
	addStr("name_ja", nameJa)
	addStr("pen_name_en", penEn)
	addStr("pen_name_ja", penJa)
	addStr("gender", gender)
	if description != nil && *description != "" {
		out["description"] = truncateSynopsis(*description, 500)
	}
	if dobYear != nil {
		out["birth_year"] = *dobYear
	}

	// Top 5 works with role + year as a teaser.
	wrows, err := r.pool.Query(ctx, `
		SELECT a.id, COALESCE(a.title_english, a.title_romaji, a.title),
		       EXTRACT(YEAR FROM a.start_date)::int, ans.role
		FROM anime_staff ans
		JOIN anime a ON a.id = ans.anime_id
		WHERE ans.staff_id = $1
		ORDER BY ans.weight DESC NULLS LAST, a.start_date DESC NULLS LAST
		LIMIT 5
	`, args.StaffID)
	if err == nil {
		works := []map[string]any{}
		for wrows.Next() {
			var id int
			var title string
			var year *int
			var role []string
			if err := wrows.Scan(&id, &title, &year, &role); err != nil {
				continue
			}
			w := map[string]any{"anime_id": id, "title": title, "role": role}
			if year != nil {
				w["year"] = *year
			}
			works = append(works, w)
		}
		wrows.Close()
		out["top_works"] = works
	}

	return out, nil
}

// ---------------------------------------------------------------------------
// shared accessors used by both lean + deep paths
// ---------------------------------------------------------------------------

// scanAnimeCore reads the columns shared by get_anime and get_anime_deep.
// Returns a map with `_synopsis_full` as a private key — caller decides
// how much of it to expose.
func (r *ToolRegistry) scanAnimeCore(ctx context.Context, animeID int) (map[string]any, error) {
	var (
		id             int
		title          string
		year           *int
		format, status string
		meanScore      float64
		clipCount      int
		episodes       *int
		duration       *int
		popularity     *int
		favourites     *int
		trending       *int
		description    *string
	)
	err := r.pool.QueryRow(ctx, `
		SELECT a.id,
		       COALESCE(a.title_english, a.title_romaji, a.title) AS title,
		       EXTRACT(YEAR FROM a.start_date)::int,
		       COALESCE(a.format, ''), COALESCE(a.status, ''),
		       COALESCE(a.mean_score, 0)::float,
		       COALESCE(a.sakugabooru_clip_count, 0),
		       a.episodes, a.duration, a.popularity, a.favourites, a.trending,
		       a.description
		FROM anime a WHERE a.id = $1
	`, animeID).Scan(&id, &title, &year, &format, &status, &meanScore, &clipCount,
		&episodes, &duration, &popularity, &favourites, &trending, &description)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"anime_id":   id,
		"title":      title,
		"format":     format,
		"status":     status,
		"mean_score": meanScore,
		"clip_count": clipCount,
	}
	if year != nil {
		out["year"] = *year
	}
	if episodes != nil {
		out["episodes"] = *episodes
	}
	if duration != nil {
		out["duration_min"] = *duration
	}
	if popularity != nil {
		out["popularity"] = *popularity
	}
	if favourites != nil {
		out["favourites"] = *favourites
	}
	if trending != nil {
		out["trending"] = *trending
	}
	full := ""
	if description != nil {
		full = stripHTMLish(*description)
	}
	out["_synopsis_full"] = full
	return out, nil
}

// fetchTags returns top-K tags. When withDescriptions is true, each
// entry carries name + 1-line description (truncated to 140 chars).
func (r *ToolRegistry) fetchTags(ctx context.Context, animeID, k int, withDescriptions bool) []map[string]any {
	out := []map[string]any{}
	rows, err := r.pool.Query(ctx, `
		SELECT t.name, COALESCE(t.description, '')
		FROM anime_tag at
		JOIN tag t ON t.id = at.tag_id
		WHERE at.anime_id = $1
		ORDER BY at.rank NULLS LAST, at.score DESC NULLS LAST
		LIMIT $2
	`, animeID, k)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name, desc string
		if err := rows.Scan(&name, &desc); err != nil {
			continue
		}
		entry := map[string]any{"name": name}
		if withDescriptions && desc != "" {
			entry["description"] = truncateSynopsis(desc, 140)
		}
		out = append(out, entry)
	}
	return out
}

func (r *ToolRegistry) fetchGenres(ctx context.Context, animeID int) []string {
	out := []string{}
	rows, err := r.pool.Query(ctx, `
		SELECT g.name FROM anime_genre ag JOIN genre g ON g.id = ag.genre_id WHERE ag.anime_id = $1
	`, animeID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// fetchStudios returns studios with optional bio truncation. bioMax
// 0 means "name only", >0 means truncate description to that length.
func (r *ToolRegistry) fetchStudios(ctx context.Context, animeID, bioMax int) []map[string]any {
	out := []map[string]any{}
	rows, err := r.pool.Query(ctx, `
		SELECT s.id, s.name, COALESCE(s.description, ''), ast.is_main
		FROM anime_studio ast
		JOIN studio s ON s.id = ast.studio_id
		WHERE ast.anime_id = $1
		ORDER BY ast.is_main DESC, s.name
	`, animeID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sid int
		var name, desc string
		var isMain bool
		if err := rows.Scan(&sid, &name, &desc, &isMain); err != nil {
			continue
		}
		entry := map[string]any{"studio_id": sid, "name": name, "is_main": isMain}
		if bioMax > 0 && desc != "" {
			entry["description"] = truncateSynopsis(stripHTMLish(desc), bioMax)
		}
		out = append(out, entry)
	}
	return out
}

// fetchProductionNotes reads the precomputed prose from
// anime_production_notes (populated by cmd/extract-production-notes)
// and truncates. Returns empty string if extraction hasn't run yet
// for this anime — get_anime_deep just omits the production_notes
// field in that case rather than blocking the agent.
//
// We deliberately don't fall back to live-stripping the HTML column:
// the per-call regex pass was wasteful on big articles AND silently
// truncated information. Better to require the precompute job and
// let the field simply not appear until it's been run.
func (r *ToolRegistry) fetchProductionNotes(ctx context.Context, animeID, maxChars int) string {
	var text string
	if err := r.pool.QueryRow(ctx, `
		SELECT text FROM anime_production_notes WHERE anime_id = $1
	`, animeID).Scan(&text); err != nil {
		return ""
	}
	return truncateSynopsis(text, maxChars)
}

// fetchReviewSummary returns the review summary for an anime. If no
// cached row exists, it generates one via the LLM and persists it so
// later runs (and other features) hit the cache. ErrNoReviews from the
// summarizer is treated as a soft miss — the agent just gets no
// reviewer_summary key, same shape as before.
func (r *ToolRegistry) fetchReviewSummary(ctx context.Context, animeID int) map[string]any {
	if r.gradient == nil {
		// Test/stub paths without a gradient client: read-only fallback.
		sum, n, ok, err := reviewsummary.Get(ctx, r.pool, animeID)
		if err != nil || !ok {
			return nil
		}
		return reviewSummaryToMap(sum, n)
	}
	sum, n, err := reviewsummary.Ensure(ctx, r.pool, r.gradient, animeID)
	if err != nil {
		if !errors.Is(err, reviewsummary.ErrNoReviews) {
			toolsLogger.Warn("review summary on-demand failed", "anime_id", animeID, "error", err)
		}
		return nil
	}
	return reviewSummaryToMap(sum, n)
}

func reviewSummaryToMap(s reviewsummary.Summary, nReviews int) map[string]any {
	toAny := func(in []string) []any {
		if len(in) == 0 {
			return nil
		}
		out := make([]any, len(in))
		for i, v := range in {
			out[i] = v
		}
		return out
	}
	out := map[string]any{
		"loved":          toAny(s.Loved),
		"criticized":     toAny(s.Criticized),
		"adjectives":     toAny(s.Adjectives),
		"compared_to":    toAny(s.ComparedTo),
		"n_reviews_used": nReviews,
	}
	if s.Consensus != "" {
		out["consensus"] = s.Consensus
	}
	return out
}

// truncateSynopsis cuts at word boundary then appends "…" if cut.
// Returns the input unchanged if already short enough.
func truncateSynopsis(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	// back up to last space to avoid mid-word cuts
	cut := maxChars
	for cut > 0 && s[cut] != ' ' {
		cut--
	}
	if cut < maxChars/2 {
		cut = maxChars
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

// stripHTMLish removes HTML tags and BBCode-ish markers AniList likes
// to embed in descriptions ("<br>", "~!spoiler!~", "__bold__"). Not
// a full parser — just enough to make text readable as plain prose.
//
// Input is capped at stripHTMLishInputCap before any regex pass: a
// wikipedia_production_html row can be several hundred KB, and the
// caller always truncates the output to a few thousand chars anyway,
// so processing the whole blob is wasted allocation.
const stripHTMLishInputCap = 32 * 1024

func stripHTMLish(s string) string {
	if len(s) > stripHTMLishInputCap {
		s = s[:stripHTMLishInputCap]
	}
	s = htmlTagRE.ReplaceAllString(s, "")
	s = aniListSpoilerRE.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	s = wsRE.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

var (
	htmlTagRE        = regexp.MustCompile(`<[^>]+>`)
	aniListSpoilerRE = regexp.MustCompile(`~!(.*?)!~`)
	wsRE             = regexp.MustCompile(`\s+`)
)

func (r *ToolRegistry) runCompare(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		IDA int `json:"id_a"`
		IDB int `json:"id_b"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}

	var similarity float64
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(similarity, 0)::float FROM anime_recommendation
		WHERE anime_id = $1 AND recommended_anime_id = $2
	`, args.IDA, args.IDB).Scan(&similarity)

	tagsFor := func(id int) (map[string]bool, error) {
		out := map[string]bool{}
		rows, err := r.pool.Query(ctx, `
			SELECT t.name FROM anime_tag at
			JOIN tag t ON t.id = at.tag_id
			WHERE at.anime_id = $1
			ORDER BY at.rank NULLS LAST LIMIT 15
		`, id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return nil, err
			}
			out[n] = true
		}
		return out, nil
	}
	tA, err := tagsFor(args.IDA)
	if err != nil {
		return errResult(err), nil
	}
	tB, err := tagsFor(args.IDB)
	if err != nil {
		return errResult(err), nil
	}
	shared := []string{}
	distA := []string{}
	distB := []string{}
	for t := range tA {
		if tB[t] {
			shared = append(shared, t)
		} else {
			distA = append(distA, t)
		}
	}
	for t := range tB {
		if !tA[t] {
			distB = append(distB, t)
		}
	}
	return map[string]any{
		"cosine":      similarity,
		"shared_tags": shared,
		"distinct_a":  distA,
		"distinct_b":  distB,
	}, nil
}

func (r *ToolRegistry) runGetSakugaClips(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		AnimeID int `json:"anime_id"`
		K       int `json:"k"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if args.K <= 0 || args.K > 8 {
		args.K = 5
	}

	rows, err := r.pool.Query(ctx, `
		SELECT sp.post_id, sp.source,
		       sl.vlm_caption, sl.vlm_motion_tags
		FROM anime_sakugabooru_post asp
		JOIN sakugabooru_post sp ON sp.post_id = asp.post_id
		LEFT JOIN sakugabooru_local sl ON sl.post_id = sp.post_id
		WHERE asp.anime_id = $1
		  AND sp.rating = 's'
		ORDER BY sp.post_id DESC
		LIMIT $2
	`, args.AnimeID, args.K)
	if err != nil {
		return errResult(err), nil
	}
	defer rows.Close()

	clips := []map[string]any{}
	postIDs := []int{}
	for rows.Next() {
		var postID int
		var source, vlmCaption *string
		var motionTags []string
		if err := rows.Scan(&postID, &source, &vlmCaption, &motionTags); err != nil {
			return errResult(err), nil
		}
		entry := map[string]any{"post_id": postID, "anime_id": args.AnimeID}
		if source != nil && *source != "" {
			entry["source"] = *source
		}
		if vlmCaption != nil && *vlmCaption != "" {
			entry["vlm_caption"] = *vlmCaption
			entry["vlm_motion_tags"] = motionTags
		}
		clips = append(clips, entry)
		postIDs = append(postIDs, postID)
		r.state.recordClipForAnime(args.AnimeID, postID)
	}

	// Attach staff credits in one query.
	if len(postIDs) > 0 {
		credRows, err := r.pool.Query(ctx, `
			SELECT ssp.post_id, s.staff_id,
			       COALESCE(s.name_en, s.name_ja, s.pen_name_en, s.pen_name_ja) AS name
			FROM staff_sakugabooru_post ssp
			JOIN staff s ON s.staff_id = ssp.staff_id
			WHERE ssp.post_id = ANY($1)
		`, postIDs)
		if err == nil {
			byPost := map[int][]map[string]any{}
			for credRows.Next() {
				var pid, sid int
				var name string
				if err := credRows.Scan(&pid, &sid, &name); err == nil {
					byPost[pid] = append(byPost[pid], map[string]any{"staff_id": sid, "name": name})
				}
			}
			credRows.Close()
			for i, c := range clips {
				pid := c["post_id"].(int)
				if creds, ok := byPost[pid]; ok {
					clips[i]["staff_credits"] = creds
				}
			}
		}
	}

	return map[string]any{"clips": clips}, nil
}

func (r *ToolRegistry) runDescribeClip(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		PostID int `json:"post_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if r.state.DescribeCalls >= MaxDescribeCalls {
		return errResult(fmt.Errorf("describe_clip cap reached (%d/run)", MaxDescribeCalls)), nil
	}
	r.state.DescribeCalls++

	out, err := r.describer.Describe(ctx, args.PostID)
	if err != nil {
		return errResult(err), nil
	}
	return out, nil
}

func (r *ToolRegistry) runCommitThesis(raw json.RawMessage) (any, error) {
	var args struct {
		Audience string `json:"audience"`
		Thesis   string `json:"thesis"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if strings.TrimSpace(args.Audience) == "" || strings.TrimSpace(args.Thesis) == "" {
		return errResult(errors.New("audience and thesis are required")), nil
	}
	if r.state.ThesisCommitted {
		return errResult(errors.New("thesis already committed; use revise_thesis")), nil
	}
	r.state.Audience = args.Audience
	r.state.Thesis = args.Thesis
	r.state.ThesisCommitted = true
	return map[string]any{
		"ok":      true,
		"message": "Thesis committed. Every pick from here must support it; otherwise call revise_thesis.",
	}, nil
}

func (r *ToolRegistry) runReviseThesis(raw json.RawMessage) (any, error) {
	var args struct {
		NewAudience string `json:"new_audience"`
		NewThesis   string `json:"new_thesis"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}
	if !r.state.ThesisCommitted {
		return errResult(errors.New("no thesis to revise; call commit_thesis first")), nil
	}
	if r.state.Revisions >= MaxRevisions {
		return errResult(fmt.Errorf("revision cap reached (%d/run)", MaxRevisions)), nil
	}
	r.state.Revisions++
	r.state.RevisionLog = append(r.state.RevisionLog, RevisionEntry{
		PriorAudience: r.state.Audience,
		PriorThesis:   r.state.Thesis,
		NewAudience:   args.NewAudience,
		NewThesis:     args.NewThesis,
		Reason:        args.Reason,
	})
	r.state.Audience = args.NewAudience
	r.state.Thesis = args.NewThesis
	return map[string]any{"ok": true, "revisions_used": r.state.Revisions, "revisions_left": MaxRevisions - r.state.Revisions}, nil
}

func (r *ToolRegistry) runFinish(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Title           string `json:"title"`
		Audience        string `json:"audience"`
		ThesisParagraph string `json:"thesis_paragraph"`
		Picks           []struct {
			AnimeID        int    `json:"anime_id"`
			BridgeSentence string `json:"bridge_sentence"`
			ClipPostID     int    `json:"clip_post_id"`
		} `json:"picks"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errResult(err), nil
	}

	if !r.state.ThesisCommitted {
		return errResult(errors.New("no thesis committed; call commit_thesis first")), nil
	}

	// Per-kind expected pick count + whether clip_post_id is required.
	minPicks, maxPicks, requireClip := pickRulesFor(r.state.Kind)
	if len(args.Picks) < minPicks || len(args.Picks) > maxPicks {
		if minPicks == maxPicks {
			return errResult(fmt.Errorf("kind %q requires exactly %d picks, got %d", r.state.Kind, minPicks, len(args.Picks))), nil
		}
		return errResult(fmt.Errorf("kind %q requires %d–%d picks, got %d", r.state.Kind, minPicks, maxPicks, len(args.Picks))), nil
	}

	seenAnime := map[int]bool{}
	animeIDs := make([]int, 0, len(args.Picks))
	for i, p := range args.Picks {
		if p.AnimeID == 0 {
			return errResult(fmt.Errorf("pick %d: anime_id required", i+1)), nil
		}
		if requireClip && p.ClipPostID == 0 {
			return errResult(fmt.Errorf("pick %d: clip_post_id required for kind %q", i+1, r.state.Kind)), nil
		}
		if seenAnime[p.AnimeID] {
			return errResult(fmt.Errorf("pick %d: duplicate anime_id %d", i+1, p.AnimeID)), nil
		}
		seenAnime[p.AnimeID] = true
		if len(p.BridgeSentence) < 40 || len(p.BridgeSentence) > 220 {
			return errResult(fmt.Errorf("pick %d: bridge_sentence length must be 40–220 chars (got %d)", i+1, len(p.BridgeSentence))), nil
		}
		if !r.state.sawAnime(p.AnimeID) {
			return errResult(fmt.Errorf("pick %d: anime_id %d never appeared in a tool result", i+1, p.AnimeID)), nil
		}
		if requireClip && !r.state.sawClipForAnime(p.AnimeID, p.ClipPostID) {
			return errResult(fmt.Errorf("pick %d: clip_post_id %d never appeared in a get_sakuga_clips result for anime_id %d", i+1, p.ClipPostID, p.AnimeID)), nil
		}
		animeIDs = append(animeIDs, p.AnimeID)
	}

	// Anti-repetition: reject reused anime + theses too similar to
	// recent days. Feedback goes back to the LLM as a tool error so
	// it can revise and retry within the same run.
	if err := ValidateNoRepeats(ctx, r.pool, r.date, args.ThesisParagraph, animeIDs); err != nil {
		return errResult(err), nil
	}

	r.state.Final = &FinishedArtifact{
		Title:           args.Title,
		Audience:        args.Audience,
		ThesisParagraph: args.ThesisParagraph,
	}
	for _, p := range args.Picks {
		r.state.Final.Picks = append(r.state.Final.Picks, FinishedPick{
			AnimeID:        p.AnimeID,
			BridgeSentence: p.BridgeSentence,
			ClipPostID:     p.ClipPostID,
		})
	}
	return map[string]any{"ok": true, "message": "Artifact accepted. The runner will now assemble the artifact."}, nil
}

// pickRulesFor encodes the per-kind constraints checked by runFinish.
func pickRulesFor(k ArtifactKind) (minPicks, maxPicks int, requireClip bool) {
	switch k {
	case KindRabbitHole:
		return 4, 6, true
	case KindPair:
		return 2, 2, false
	case KindPath:
		return 5, 5, false
	}
	return 4, 6, true
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func errResult(err error) map[string]any {
	return map[string]any{"error": err.Error()}
}

func int32SliceOrNil(in []int) any {
	if len(in) == 0 {
		return nil
	}
	return in
}

func lowerSlice(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(strings.TrimSpace(s))
	}
	return out
}
