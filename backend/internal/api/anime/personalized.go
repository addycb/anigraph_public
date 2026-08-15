package anime

import (
	"context"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"time"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/personalize"
)

const (
	// rerankPoolK is how many CF-top candidates feed the expensive XGBoost
	// reranker. The personalized "head" of the browse feed is this long; deeper
	// scroll falls back to the default sort (browseTail).
	rerankPoolK = 400
	// rerankDailyJitterWindow: the CF+XGBoost pipeline is deterministic (same
	// favorites -> same order), so without perturbation the For You head is
	// frozen across visits until the user favorites something. A per-user,
	// per-day seeded shuffle lets each item drift up to this many slots, keeping
	// repeat visits fresh while preserving overall relevance. Deterministic
	// within the day, so cache refreshes and infinite-scroll pages agree.
	rerankDailyJitterWindow = 12
	// rerankCacheTTL keeps a user's personalized ordering stable across the
	// infinite-scroll pages of a browsing session without re-ranking per page.
	// Favorites changes bust entries explicitly (InvalidateUserRerank), so the
	// TTL only guards slow catalog drift — a long TTL avoids redoing the
	// ~100ms+ pool+rank pass every minute mid-session.
	rerankCacheTTL = 30 * time.Minute
	rerankCacheMax = 200
)

// popularSelectCols is the column list scanPopularRows expects (without the
// optional staff_count). Reused by the personalized hydrate/tail queries.
const popularSelectCols = `a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title, a.cover_image, a.cover_image_extra_large,
	a.cover_image_large, a.cover_image_medium, a.episodes, a.season,
	a.season_year, a.average_score::integer as average_score, a.popularity,
	a.format, a.description`

// servePersonalizedBrowse serves the "for-you" browse sort for a logged-in user.
// Returns true if it wrote a response; false if the gate didn't open and the
// caller should fall back to the default sort. filterParams must NOT include
// limit/offset (it is the clean filter param set at the whereClause stage) and
// is treated read-only.
func (h *Handler) servePersonalizedBrowse(ctx context.Context, w http.ResponseWriter, userID, whereClause string, filterParams []any, limit, offset int) bool {
	if h.personalize == nil {
		return false
	}

	// Cache the ranked order per (user, filter) so infinite scroll is stable and
	// the reranker runs at most once per minute per filter.
	sig := fmt.Sprintf("%s|%s|%v", userID, whereClause, filterParams)
	order, ok := h.rankedOrderFor(ctx, userID, sig, whereClause, filterParams)
	if !ok {
		return false
	}

	// Personalized head: slice [offset, offset+limit) of the ranked order.
	var headIDs []int
	headLen := len(order)
	if offset < headLen {
		end := offset + limit
		if end > headLen {
			end = headLen
		}
		headIDs = order[offset:end]
	}
	pageItems := h.hydrateByIDs(ctx, headIDs)

	// Tail fallback once the personalized head is exhausted (deep scroll or a
	// narrow filter): default popularity sort over the same filter, excluding
	// anything already in the personalized head.
	if tailNeeded := limit - len(pageItems); tailNeeded > 0 {
		tailOffset := 0
		if offset > headLen {
			tailOffset = offset - headLen
		}
		pageItems = append(pageItems, h.browseTail(ctx, whereClause, filterParams, order, tailNeeded, tailOffset)...)
	}

	if pageItems == nil {
		pageItems = []animeListItem{}
	}
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"personalized": true,
		"data":         pageItems,
	})
	return true
}

// rankedOrderFor returns the cached personalized ordering for a filter, or
// computes it (CF retrieval over the filtered pool -> XGBoost rerank) and caches
// it. Returns (nil, false) when the user isn't eligible or the pool is empty.
// Concurrent cache misses for the same signature are collapsed via singleflight
// so a burst of parallel page requests runs the expensive pass only once.
func (h *Handler) rankedOrderFor(ctx context.Context, userID, sig, whereClause string, filterParams []any) ([]int, bool) {
	if order := h.cachedRerankOrder(sig); order != nil {
		return order, true
	}

	// NOTE: singleflight shares the FIRST caller's ctx with piggybacked callers;
	// if that request is canceled mid-compute, the flight fails for everyone and
	// the next request simply recomputes. Acceptable: identical to today's
	// per-request behavior, minus the duplicate work.
	v, _, _ := h.rerankSF.Do(sig, func() (any, error) {
		// Re-check under the flight: a racing caller may have just stored it.
		if order := h.cachedRerankOrder(sig); order != nil {
			return order, nil
		}

		// Generation guard: if the user's favorites change while this compute is
		// in flight, InvalidateUserRerank bumps the generation and we must NOT
		// store the result — with the long TTL, a stale ordering (computed
		// against pre-change favorites) would otherwise live for up to 30 min.
		// The invalidation hook fires only after the favorites write commits
		// (autocommit Exec / post-tx.Commit), so a compute reading gen AFTER the
		// bump also reads the new favorites and is safe to store.
		gen := h.userRerankGen(userID)

		// Cache miss: build the personalized order. Log timing — this is the only
		// expensive branch (hits are served in microseconds and covered by the
		// http_request log), so logging only here keeps infinite scroll quiet while
		// making the slow path diagnosable in prod.
		t0 := time.Now()
		cands := h.filteredCandidates(ctx, userID, whereClause, filterParams)
		tPool := time.Since(t0)
		if len(cands) == 0 {
			return nil, nil
		}
		t1 := time.Now()
		order, ok := h.personalize.RankPool(ctx, userID, cands, rerankPoolK)
		tRank := time.Since(t1)
		if !ok || len(order) == 0 {
			return nil, nil
		}
		order = dailyJitteredOrder(order, userID, time.Now().UTC().Format("2006-01-02"))

		h.storeRerankOrder(sig, userID, gen, order)

		logger.Info("personalized browse cache miss",
			"user_id", userID,
			"pool", len(cands),
			"ranked", len(order),
			"pool_ms", tPool.Milliseconds(),
			"rank_ms", tRank.Milliseconds())
		return order, nil
	})

	if order, ok := v.([]int); ok && len(order) > 0 {
		return order, true
	}
	return nil, false
}

// dailyJitteredOrder reshuffles a ranked order with a deterministic per-user,
// per-day perturbation: each item's sort key is its rank plus uniform noise in
// [0, rerankDailyJitterWindow), so an item moves strictly fewer than
// rerankDailyJitterWindow slots in either direction. Same (userID, day) always
// yields the same result.
func dailyJitteredOrder(order []int, userID, day string) []int {
	if len(order) < 2 {
		return order
	}
	fh := fnv.New64a()
	fh.Write([]byte(userID))
	fh.Write([]byte(day))
	seed := fh.Sum64()
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

	keys := make([]float64, len(order))
	for i := range keys {
		keys[i] = float64(i) + rng.Float64()*rerankDailyJitterWindow
	}
	idx := make([]int, len(order))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return keys[idx[a]] < keys[idx[b]] })
	out := make([]int, len(order))
	for i, j := range idx {
		out[i] = order[j]
	}
	return out
}

// cachedRerankOrder returns the cached ordering for sig if present and fresh.
func (h *Handler) cachedRerankOrder(sig string) []int {
	h.rerankCacheMu.RLock()
	e := h.rerankCache[sig]
	h.rerankCacheMu.RUnlock()
	if e != nil && time.Since(e.timestamp) < rerankCacheTTL {
		return e.order
	}
	return nil
}

// userRerankGen returns the user's current invalidation generation. Read it
// BEFORE computing an ordering and pass it to storeRerankOrder.
func (h *Handler) userRerankGen(userID string) uint64 {
	h.rerankCacheMu.RLock()
	defer h.rerankCacheMu.RUnlock()
	return h.rerankGen[userID]
}

// storeRerankOrder caches order for sig unless the user's generation moved
// since gen was read (a favorites change invalidated mid-compute). The check
// and the store share the invalidator's mutex, so exactly one of two orders is
// possible: store-then-invalidate (the entry is deleted by the invalidation) or
// invalidate-then-store (the gen mismatch rejects the store). Either way no
// stale entry survives. Reports whether the order was stored.
func (h *Handler) storeRerankOrder(sig, userID string, gen uint64, order []int) bool {
	h.rerankCacheMu.Lock()
	defer h.rerankCacheMu.Unlock()
	if h.rerankGen[userID] != gen {
		return false
	}
	h.rerankCache[sig] = &rerankCacheEntry{order: order, timestamp: time.Now()}
	if len(h.rerankCache) > rerankCacheMax {
		h.pruneRerankCache()
	}
	return true
}

// filteredCandidates returns the filter-matched anime that also have a CF
// embedding — the only items the CF stage can score — with both their internal
// and anilist ids resolved in a single scan. The cf_item_embedding JOIN both
// restricts the pool to scorable items and replaces the old popularity-capped
// scan: there is no cutoff, so a niche taste-match that sits outside the
// top-N-popular within a filter can now surface (full recall). Folding the
// id resolution in here also saves RankPool a second anilist->internal scan.
func (h *Handler) filteredCandidates(ctx context.Context, userID, whereClause string, params []any) []personalize.PoolCandidate {
	// Exclude the user's own favorites from the discovery pool: "For You" is a
	// discovery surface, and a favorite is the strongest "already know this"
	// signal — leaving them in only wastes slots (the reranker buries them
	// unpredictably anyway, since it was trained with favorites excluded). This is
	// scoped to the browse path only: search (/search/unified) and the staff/studio
	// RankIDs path never call filteredCandidates, so they keep favorites. The
	// rerank cache is keyed by userID, and a favorites change busts it (see
	// InvalidateUserRerank), so this exclusion set always reflects current favorites.
	params = append(append([]any{}, params...), userID)
	joiner := "AND"
	if whereClause == "" {
		joiner = "WHERE"
	}
	sql := fmt.Sprintf(
		`SELECT a.id, a.anilist_id FROM anime a
		 JOIN cf_item_embedding ci ON ci.anime_id = a.id
		 %s %s a.id NOT IN (
			SELECT uli.anime_id FROM user_list_items uli
			JOIN user_lists ul ON uli.list_id = ul.id
			WHERE ul.user_id = $%d AND ul.list_type = 'favorites')`,
		whereClause, joiner, len(params))
	rows, err := h.pg.Query(ctx, sql, params...)
	if err != nil {
		logger.Warn("personalized browse: candidate query failed", "error", err)
		return nil
	}
	defer rows.Close()
	var cands []personalize.PoolCandidate
	for rows.Next() {
		var c personalize.PoolCandidate
		if rows.Scan(&c.InternalID, &c.AnilistID) == nil {
			cands = append(cands, c)
		}
	}
	return cands
}

// hydrateByIDs loads full rows for the given ids and returns them in the SAME
// order as ids (ANY($1) does not preserve order, so we reorder in Go).
func (h *Handler) hydrateByIDs(ctx context.Context, ids []int) []animeListItem {
	if len(ids) == 0 {
		return nil
	}
	rows, err := h.pg.Query(ctx,
		"SELECT "+popularSelectCols+" FROM anime a WHERE a.anilist_id = ANY($1)", ids)
	if err != nil {
		logger.Warn("personalized browse: hydrate query failed", "error", err)
		return nil
	}
	defer rows.Close()
	scanned := h.scanPopularRows(rows, "for-you", false)
	byID := make(map[int]animeListItem, len(scanned))
	for _, it := range scanned {
		byID[it.AnilistID] = it
	}
	out := make([]animeListItem, 0, len(ids))
	for _, id := range ids {
		if it, ok := byID[id]; ok {
			out = append(out, it)
		}
	}
	return out
}

// browseTail returns default popularity-sorted rows for the same filter,
// excluding ids already shown in the personalized head.
func (h *Handler) browseTail(ctx context.Context, whereClause string, filterParams []any, excludeIDs []int, limit, offset int) []animeListItem {
	params := append([]any{}, filterParams...)
	where := whereClause
	idx := len(params) + 1
	if len(excludeIDs) > 0 {
		if where == "" {
			where = "WHERE "
		} else {
			where += " AND "
		}
		where += fmt.Sprintf("a.anilist_id <> ALL($%d)", idx)
		params = append(params, excludeIDs)
		idx++
	}
	limitP := fmt.Sprintf("$%d", idx)
	params = append(params, limit)
	idx++
	offsetP := fmt.Sprintf("$%d", idx)
	params = append(params, offset)

	sql := fmt.Sprintf("SELECT "+popularSelectCols+
		" FROM anime a %s ORDER BY a.popularity DESC NULLS LAST LIMIT %s OFFSET %s",
		where, limitP, offsetP)
	rows, err := h.pg.Query(ctx, sql, params...)
	if err != nil {
		logger.Warn("personalized browse: tail query failed", "error", err)
		return nil
	}
	defer rows.Close()
	return h.scanPopularRows(rows, "for-you", false)
}

// InvalidateUserRerank drops every cached personalized-browse ordering for a
// user. Called when the user's taste signal changes (a favorite added or
// removed) so the next browse request recomputes the pool against the updated
// favorites — including the favorites-exclusion in filteredCandidates. Safe for
// concurrent use.
//
// Infinite scroll stays smooth across a bust: the frontend merges pages by key
// (mergeUniqueAnime in home.vue), so a recompute mid-scroll can never surface a
// duplicate card. At worst, one not-yet-seen item shifts by a slot on the next
// page fetch — an acceptable, near-invisible consequence of the user's own
// deliberate favorite action.
func (h *Handler) InvalidateUserRerank(userID string) {
	if userID == "" {
		return
	}
	// Cache keys are "userID|whereClause|filterParams" (see rankedOrderFor). The
	// userID is a UUID (no '|'), so this prefix matches exactly this user's rows.
	prefix := userID + "|"
	h.rerankCacheMu.Lock()
	for k := range h.rerankCache {
		if strings.HasPrefix(k, prefix) {
			delete(h.rerankCache, k)
		}
	}
	// Bump the generation so an in-flight compute (started against the old
	// favorites) skips its store instead of resurrecting a stale ordering.
	h.rerankGen[userID]++
	h.rerankCacheMu.Unlock()
}

// pruneRerankCache evicts the oldest entries when the cache grows too large.
func (h *Handler) pruneRerankCache() {
	if len(h.rerankCache) <= rerankCacheMax {
		return
	}
	type kv struct {
		key string
		ts  time.Time
	}
	entries := make([]kv, 0, len(h.rerankCache))
	for k, v := range h.rerankCache {
		entries = append(entries, kv{k, v.timestamp})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ts.Before(entries[j].ts) })
	evict := 40
	if evict > len(entries) {
		evict = len(entries)
	}
	for i := 0; i < evict; i++ {
		delete(h.rerankCache, entries[i].key)
	}
}
