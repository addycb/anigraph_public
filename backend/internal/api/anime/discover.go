package anime

import (
	"math"
	"math/rand"
	"net/http"
	"sort"
	"time"

	"anigraph/backend/internal/api/httputil"
)

// Discover handles GET /api/recommendations/discover.
// Returns diverse recommendations from multiple CF clusters for anonymous users.
// Falls back to popular anime if CF is not available.
func (h *Handler) Discover(w http.ResponseWriter, r *http.Request) {
	limit := httputil.QueryInt(r, "limit", 24)
	if limit < 4 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": true,
			"data":    []animeRecommendationItem{},
		})
		return
	}
	ctx := r.Context()

	if h.cf == nil || !h.cf.Ready() {
		// Fallback: return popular anime.
		h.popularFallback(w, r, limit)
		return
	}

	numClusters := h.cf.NumClusters()
	if numClusters == 0 {
		h.popularFallback(w, r, limit)
		return
	}

	// Sample from diverse clusters: pick ceil(limit/itemsPerCluster) clusters,
	// take a few items from each, interleave.
	itemsPerCluster := 4
	clustersNeeded := (limit + itemsPerCluster - 1) / itemsPerCluster
	if clustersNeeded > numClusters {
		clustersNeeded = numClusters
	}

	// ~12.5% bridge ratio: 3 bridge items per 24 (default page).
	totalBridge := max(1, (limit+7)/8)
	totalCore := limit - totalBridge

	// Popularity-weighted cluster selection, seeded by day for consistency.
	daySeed := time.Now().Unix() / 86400
	rng := rand.New(rand.NewSource(daySeed))

	clusterSizes := h.cf.ClusterSizes()
	type weightedCluster struct {
		id   int
		size int
	}
	clusters := make([]weightedCluster, 0, numClusters)
	totalSize := 0
	for cid, sz := range clusterSizes {
		clusters = append(clusters, weightedCluster{id: cid, size: sz})
		totalSize += sz
	}

	// Weighted sampling without replacement.
	// Swap-remove picked clusters to shrink the candidate set each iteration
	// instead of re-scanning the full slice with a map lookup per element.
	clusterOrder := make([]int, 0, clustersNeeded)
	remaining := make([]weightedCluster, len(clusters))
	copy(remaining, clusters)
	for len(clusterOrder) < clustersNeeded && len(remaining) > 0 {
		r := rng.Intn(totalSize)
		cumulative := 0
		for i, wc := range remaining {
			cumulative += wc.size
			if r < cumulative {
				clusterOrder = append(clusterOrder, wc.id)
				totalSize -= wc.size
				remaining[i] = remaining[len(remaining)-1]
				remaining = remaining[:len(remaining)-1]
				break
			}
		}
	}

	type scoredAnime struct {
		animeID int
		score   float32
		cluster int
	}

	var coreItems []scoredAnime
	var bridgeItems []scoredAnime
	seen := map[int]bool{}

	corePerCluster := (totalCore + clustersNeeded - 1) / clustersNeeded

	// 4x over-fetch per cluster gives the per-franchise cap below enough headroom
	// to absorb a single dominant franchise without truncating the rail.
	for _, cid := range clusterOrder {
		neighbors := h.cf.ClusterNeighbors(cid, corePerCluster*4)
		count := 0
		for _, n := range neighbors {
			if seen[n.AnimeID] {
				continue
			}
			seen[n.AnimeID] = true
			coreItems = append(coreItems, scoredAnime{animeID: n.AnimeID, score: n.Score, cluster: cid})
			count++
			if count >= corePerCluster*4 {
				break
			}
		}
	}

	// Distribute bridge items across clusters (round-robin until budget met).
	bridgeRemaining := totalBridge
	for _, cid := range clusterOrder {
		if bridgeRemaining <= 0 {
			break
		}
		bridges := h.cf.BridgeNeighbors(cid, 3)
		for _, b := range bridges {
			if bridgeRemaining <= 0 {
				break
			}
			if seen[b.AnimeID] {
				continue
			}
			seen[b.AnimeID] = true
			bridgeItems = append(bridgeItems, scoredAnime{animeID: b.AnimeID, score: b.Score, cluster: cid})
			bridgeRemaining--
			break // 1 bridge per cluster, then move to next cluster
		}
	}

	allItems := append(coreItems, bridgeItems...)

	// Interleave: round-robin by cluster for diversity.
	byCluster := map[int][]scoredAnime{}
	for _, item := range allItems {
		byCluster[item.cluster] = append(byCluster[item.cluster], item)
	}

	var interleaved []scoredAnime
	maxLen := 0
	for _, items := range byCluster {
		if len(items) > maxLen {
			maxLen = len(items)
		}
	}
	// Interleave the full pool (no `< limit` cap here) so the per-franchise cap
	// below has a wide candidate set to draw from. Capped items become overflow
	// rather than getting dropped, so the rail still fills to `limit`.
	for i := 0; i < maxLen; i++ {
		for _, cid := range clusterOrder {
			items := byCluster[cid]
			if i < len(items) {
				interleaved = append(interleaved, items[i])
			}
		}
	}

	if len(interleaved) == 0 {
		h.popularFallback(w, r, limit)
		return
	}

	// Fetch display info (incl. franchise_id for the per-franchise cap).
	animeIDs := make([]int, len(interleaved))
	for i, item := range interleaved {
		animeIDs[i] = item.animeID
	}

	rows, err := h.pg.Query(ctx, `
		SELECT id, anilist_id, COALESCE(NULLIF(title_english, ''), title_romaji) as title,
			cover_image_large, cover_image_extra_large,
			average_score::integer as average_score, description, format, season_year,
			franchise_id
		FROM anime WHERE id = ANY($1)`, animeIDs)
	if err != nil {
		httputil.DBError(w, err, "fetch discover anime")
		return
	}
	defer rows.Close()

	type info struct {
		anilistID   int
		title       string
		coverL      *string
		coverXL     *string
		avgScore    *int
		description *string
		format      *string
		seasonYear  *int
		franchiseID *int
	}
	infoMap := map[int]info{}
	for rows.Next() {
		var dbID int
		var i info
		if rows.Scan(&dbID, &i.anilistID, &i.title, &i.coverL, &i.coverXL,
			&i.avgScore, &i.description, &i.format, &i.seasonYear, &i.franchiseID) == nil {
			infoMap[dbID] = i
		}
	}

	const maxPerFranchise = 3
	franchiseCount := map[int]int{}
	primary := make([]animeRecommendationItem, 0, limit)
	overflow := make([]animeRecommendationItem, 0)
	for _, item := range interleaved {
		i, ok := infoMap[item.animeID]
		if !ok {
			continue
		}
		var coverImage any
		if i.coverXL != nil {
			coverImage = *i.coverXL
		} else if i.coverL != nil {
			coverImage = *i.coverL
		}

		// Freshness boost: exponential half-life decay.
		// Half-life of 3 years: a show from this year gets ~1.26x boost,
		// 3 years ago gets 1.0x (neutral), 6 years ago gets ~0.79x.
		score := float64(item.score)
		if i.seasonYear != nil {
			yearsAgo := float64(time.Now().Year()) - float64(*i.seasonYear)
			halfLife := 3.0
			score *= math.Pow(2.0, -yearsAgo/halfLife)
		}

		rec := animeRecommendationItem{
			AnilistID:    i.anilistID,
			Title:        i.title,
			CoverImage:   coverImage,
			Similarity:   score,
			AverageScore: i.avgScore,
			Description:  i.description,
			Format:       i.format,
			SeasonYear:   i.seasonYear,
		}
		if i.franchiseID != nil {
			if franchiseCount[*i.franchiseID] >= maxPerFranchise {
				overflow = append(overflow, rec)
				continue
			}
			franchiseCount[*i.franchiseID]++
		}
		primary = append(primary, rec)
		if len(primary) >= limit {
			break
		}
	}

	recs := primary
	if len(recs) < limit && len(overflow) > 0 {
		need := limit - len(recs)
		if need > len(overflow) {
			need = len(overflow)
		}
		recs = append(recs, overflow[:need]...)
	}
	if recs == nil {
		recs = []animeRecommendationItem{}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data":    recs,
	})
}

func (h *Handler) popularFallback(w http.ResponseWriter, r *http.Request, limit int) {
	ctx := r.Context()
	rows, err := h.pg.Query(ctx, `
		SELECT anilist_id, COALESCE(NULLIF(title_english, ''), title_romaji) as title,
			cover_image_large, cover_image_extra_large,
			average_score::integer as average_score, description, format, season_year
		FROM anime
		WHERE average_score IS NOT NULL
		ORDER BY average_score DESC
		LIMIT $1`, limit)
	if err != nil {
		httputil.DBError(w, err, "fetch popular anime")
		return
	}
	defer rows.Close()

	var recs []animeRecommendationItem
	for rows.Next() {
		var anilistID int
		var title string
		var coverL, coverXL, description, formatVal *string
		var avgScore, seasonYear *int
		if rows.Scan(&anilistID, &title, &coverL, &coverXL, &avgScore, &description, &formatVal, &seasonYear) != nil {
			continue
		}
		var coverImage any
		if coverXL != nil {
			coverImage = *coverXL
		} else if coverL != nil {
			coverImage = *coverL
		}
		recs = append(recs, animeRecommendationItem{
			AnilistID:    anilistID,
			Title:        title,
			CoverImage:   coverImage,
			AverageScore: avgScore,
			Description:  description,
			Format:       formatVal,
			SeasonYear:   seasonYear,
		})
	}
	if recs == nil {
		recs = []animeRecommendationItem{}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data":    recs,
	})
}

// Suppress unused import warnings.
var _ = sort.Slice
