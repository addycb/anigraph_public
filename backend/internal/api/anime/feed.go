package anime

import (
	"context"
	"net/http"
	"sort"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
)

// ForYou onboarding feed: a continuous scroll that populates a new user's
// favorites fast so they cross the personalization gate (MinFavoritesForReranker
// = 3). It is deliberately NOT the reranker path — the XGBoost reranker is
// out-of-distribution below 3 favorites — so this does its own lightweight CF
// fold-in + retrieval, which is valid with even a single favorite.
//
// Selection is always "recommendations interleaved with diverse-popular
// discovery": CF neighbors of the user's favorites (exploitation) spliced with a
// popularity-weighted random sample (exploration). With zero favorites there is
// nothing to exploit, so the feed is pure diverse-popular; as favorites
// accumulate the exploitation slots sharpen while discovery stays mixed in.

const (
	// feedExploreEveryN: one discovery (diverse-popular) card every N slots. The
	// rest are CF recommendations. ~1/3 discovery keeps the feed from collapsing
	// into a single narrow taste band even once the user has many favorites.
	feedExploreEveryN = 3
	feedDefaultLimit  = 12
	feedMaxLimit      = 40
)

// feedFoldInWeight matches the personalize fold-in weight so the CF taste point
// sits where the rest of the stack expects it.
const feedFoldInWeight float32 = 0.8

// anime-only formats: the onboarding feed is about anime taste, so manga/novel
// formats are excluded from both the exploitation and exploration pools.
const feedAnimeFormats = `a.format IN ('TV', 'MOVIE', 'OVA', 'ONA', 'SPECIAL', 'TV_SHORT', 'MUSIC')`

// adultExcludeSQL drops adult titles (flag + Hentai/Ecchi genres). Mirrors the
// adult filter in Popular. Static (no params), safe to interpolate.
const adultExcludeSQL = `a.is_adult = false AND NOT EXISTS (
	SELECT 1 FROM anime_genre ag JOIN genre g ON ag.genre_id = g.id
	WHERE ag.anime_id = a.id AND g.name IN ('Hentai', 'Ecchi'))`

// ForYouFeed serves the onboarding "For You" scroll. Auth is required (mounted
// behind authRequired). The client accumulates the anilist ids it has already
// shown and passes them as `exclude` so each fetch returns fresh cards, letting
// the feed adapt as favorites are added mid-scroll.
func (h *Handler) ForYouFeed(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		httputil.Error(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	ctx := r.Context()

	limit := httputil.QueryInt(r, "limit", feedDefaultLimit)
	if limit < 1 {
		limit = feedDefaultLimit
	}
	if limit > feedMaxLimit {
		limit = feedMaxLimit
	}
	includeAdult := httputil.QueryBool(r, "includeAdult")
	// anilist ids the client has already shown this session.
	exclude := httputil.QueryCSVInts(r, "exclude")
	excludeSet := make(map[int]bool, len(exclude))
	for _, id := range exclude {
		excludeSet[id] = true
	}

	favInternal, err := h.feedFavorites(ctx, userID)
	if err != nil {
		logger.Warn("for-you feed: load favorites failed", "user_id", userID, "error", err)
	}
	favSet := make(map[int]bool, len(favInternal))
	for _, id := range favInternal {
		favSet[id] = true
	}

	// Over-fetch each source, then interleave and trim to `limit`. Discovery
	// alone must be able to fill a page (new user, zero favorites), and the
	// exploitation list may shrink after adult/format/exclude filtering.
	exploit := h.feedExploit(ctx, favInternal, excludeSet, includeAdult, limit)
	explore := h.feedExplore(ctx, favSet, excludeSet, includeAdult, limit)

	order := interleaveFeed(exploit, explore, feedExploreEveryN, limit)
	items := h.hydrateByIDs(ctx, order)

	eligible := h.personalize != nil && h.personalize.Eligible(ctx, userID)

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":        true,
		"data":           items,
		"eligible":       eligible,
		"favoritesCount": len(favInternal),
	})
}

// feedFavorites returns the internal anime ids in the user's favorites list.
func (h *Handler) feedFavorites(ctx context.Context, userID string) ([]int, error) {
	rows, err := h.pg.Query(ctx, `
		SELECT uli.anime_id
		  FROM user_list_items uli
		  JOIN user_lists ul ON uli.list_id = ul.id
		 WHERE ul.user_id = $1 AND ul.list_type = 'favorites'`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// feedExploit returns up to n anilist ids that are CF neighbors of the user's
// favorites, best-first. Returns nil when the CF cache isn't ready or the user
// has no favorites the CF model knows about (nothing to fold in).
func (h *Handler) feedExploit(ctx context.Context, favInternal []int, exclude map[int]bool, includeAdult bool, n int) []int {
	if h.cf == nil || !h.cf.Ready() || len(favInternal) == 0 {
		return nil
	}
	scores := make(map[int]float32, len(favInternal))
	for _, id := range favInternal {
		scores[id] = feedFoldInWeight
	}
	emb := h.cf.FoldInUser(scores)
	if emb == nil {
		return nil
	}

	// Candidate pool = every CF-known item except the user's own favorites
	// (already-known, not discovery).
	favSet := make(map[int]bool, len(favInternal))
	for _, id := range favInternal {
		favSet[id] = true
	}
	pool := h.cf.AnimeIDs()
	cand := make([]int, 0, len(pool))
	for _, id := range pool {
		if !favSet[id] {
			cand = append(cand, id)
		}
	}
	// Over-fetch: adult/format/exclude filtering below drops some, so pull a
	// generous top slice before mapping to anilist ids.
	scored := h.cf.ScoreTopK(emb, cand, n*4)
	sort.Slice(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })

	internalIDs := make([]int, len(scored))
	for i, s := range scored {
		internalIDs[i] = s.AnimeID
	}
	// Map internal->anilist, applying the adult/format filter in SQL.
	i2a := h.feedResolveAnilist(ctx, internalIDs, includeAdult)

	out := make([]int, 0, n)
	for _, iid := range internalIDs { // preserves CF-score order
		aid, ok := i2a[iid]
		if !ok || exclude[aid] {
			continue
		}
		out = append(out, aid)
		if len(out) >= n {
			break
		}
	}
	return out
}

// feedResolveAnilist maps internal ids to anilist ids for rows that pass the
// anime-format and (optional) adult filter. Rows failing the filter are omitted.
func (h *Handler) feedResolveAnilist(ctx context.Context, internalIDs []int, includeAdult bool) map[int]int {
	if len(internalIDs) == 0 {
		return nil
	}
	sql := `SELECT a.id, a.anilist_id FROM anime a WHERE a.id = ANY($1) AND ` + feedAnimeFormats
	if !includeAdult {
		sql += ` AND ` + adultExcludeSQL
	}
	rows, err := h.pg.Query(ctx, sql, internalIDs)
	if err != nil {
		logger.Warn("for-you feed: resolve anilist failed", "error", err)
		return nil
	}
	defer rows.Close()
	out := make(map[int]int, len(internalIDs))
	for rows.Next() {
		var internalID, anilistID int
		if rows.Scan(&internalID, &anilistID) == nil {
			out[internalID] = anilistID
		}
	}
	return out
}

// feedExplore returns up to n anilist ids sampled from the popular catalog with
// a popularity-weighted random order (popularity * random()): biased toward
// well-known titles but varied on every load, so early cards span genres/eras
// rather than repeating the same top-N. Excludes favorites and already-shown.
func (h *Handler) feedExplore(ctx context.Context, favSet, exclude map[int]bool, includeAdult bool, n int) []int {
	// Build exclusion arrays (anilist for `exclude`, internal for favorites).
	excludeIDs := make([]int, 0, len(exclude))
	for id := range exclude {
		excludeIDs = append(excludeIDs, id)
	}
	favIDs := make([]int, 0, len(favSet))
	for id := range favSet {
		favIDs = append(favIDs, id)
	}

	sql := `SELECT a.anilist_id FROM anime a
		WHERE a.popularity IS NOT NULL AND ` + feedAnimeFormats + `
		  AND a.anilist_id <> ALL($1) AND a.id <> ALL($2)`
	if !includeAdult {
		sql += ` AND ` + adultExcludeSQL
	}
	sql += ` ORDER BY (a.popularity * random()) DESC LIMIT $3`

	rows, err := h.pg.Query(ctx, sql, excludeIDs, favIDs, n)
	if err != nil {
		logger.Warn("for-you feed: explore query failed", "error", err)
		return nil
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// interleaveFeed splices explore (diverse-popular) items into the exploit (CF
// recommendation) stream: one explore card every everyN slots, the rest from
// exploit. Falls back to explore when exploit runs dry (few/no favorites), and
// to exploit when explore runs dry. Deduplicates across both sources. Result is
// capped at limit.
func interleaveFeed(exploit, explore []int, everyN, limit int) []int {
	if everyN < 2 {
		everyN = 2
	}
	seen := make(map[int]bool, limit)
	out := make([]int, 0, limit)
	ei, xi := 0, 0

	take := func(id int) bool {
		if seen[id] {
			return false
		}
		seen[id] = true
		out = append(out, id)
		return true
	}
	// advance helpers skip already-seen ids in each source.
	nextExploit := func() (int, bool) {
		for ei < len(exploit) {
			id := exploit[ei]
			ei++
			if !seen[id] {
				return id, true
			}
		}
		return 0, false
	}
	nextExplore := func() (int, bool) {
		for xi < len(explore) {
			id := explore[xi]
			xi++
			if !seen[id] {
				return id, true
			}
		}
		return 0, false
	}

	slot := 0
	for len(out) < limit {
		isExploreSlot := slot%everyN == everyN-1
		var id int
		var ok bool
		if isExploreSlot {
			if id, ok = nextExplore(); !ok {
				id, ok = nextExploit()
			}
		} else {
			if id, ok = nextExploit(); !ok {
				id, ok = nextExplore()
			}
		}
		if !ok {
			break // both sources exhausted
		}
		take(id)
		slot++
	}
	return out
}
