// Package cfcache provides an in-memory cache of collaborative filtering
// embeddings for fast scoring during recommendation serving.
package cfcache

import (
	"container/heap"
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/logging"
)

var logger = logging.Component("cfcache")

// Cache holds item CF embeddings and cluster data in memory.
type Cache struct {
	mu           sync.RWMutex
	modelVersion int

	// anime_id -> embedding (L2-normalized float32 slice)
	itemEmbeddings map[int][]float32

	// Flat contiguous embedding matrix for cache-friendly scoring.
	// flatEmbeddings is row-major: item i's embedding starts at i*embDim.
	// flatIDs[i] is the anime_id for row i.
	// flatIndex maps anime_id -> row index in the flat matrix.
	flatEmbeddings []float32
	flatIDs        []int
	flatIndex      map[int]int
	embDim         int

	// anime_id -> cluster_id
	itemClusters map[int]int
	// cluster_id -> sorted list of (anime_id, score) within-cluster
	clusterRecs map[int][]ClusterRec
	// cluster_id -> sorted list of bridge recs (items from other clusters)
	bridgeRecs map[int][]ClusterRec
	// anime_id -> sorted direct item-item recommendations
	itemRecs map[int][]ClusterRec

	pg       *pgxpool.Pool
	onReload func(ctx context.Context)
}

// ClusterRec is a precomputed cluster recommendation entry.
type ClusterRec struct {
	AnimeID int
	Score   float32
}

// New creates a new CF cache. Call Load() to populate it.
func New(pg *pgxpool.Pool) *Cache {
	return &Cache{pg: pg}
}

// OnReload registers a callback that runs after the cache successfully reloads
// with a new model version. Used to trigger downstream work like re-folding
// provisional user embeddings.
func (c *Cache) OnReload(fn func(ctx context.Context)) {
	c.onReload = fn
}

// Load reads all item embeddings and cluster recommendations from the database.
// Safe to call concurrently; readers continue using old data until swap.
func (c *Cache) Load(ctx context.Context) error {
	// Load item embeddings
	rows, err := c.pg.Query(ctx,
		`SELECT anime_id, embedding, cluster_id, model_version FROM cf_item_embedding`)
	if err != nil {
		return fmt.Errorf("query cf_item_embedding: %w", err)
	}
	defer rows.Close()

	items := make(map[int][]float32)
	clusters := make(map[int]int)
	var version int

	for rows.Next() {
		var animeID, clusterID, mv int
		var emb []float32
		if err := rows.Scan(&animeID, &emb, &clusterID, &mv); err != nil {
			return fmt.Errorf("scan item embedding: %w", err)
		}
		items[animeID] = emb
		clusters[animeID] = clusterID
		version = mv
	}

	// Load cluster recommendations (within-cluster and bridge)
	crRows, err := c.pg.Query(ctx,
		`SELECT cluster_id, anime_id, score, is_bridge FROM cf_cluster_recommendation ORDER BY cluster_id, is_bridge, rank`)
	if err != nil {
		return fmt.Errorf("query cf_cluster_recommendation: %w", err)
	}
	defer crRows.Close()

	clusterRecs := make(map[int][]ClusterRec)
	bridgeRecs := make(map[int][]ClusterRec)
	for crRows.Next() {
		var clusterID, animeID int
		var score float32
		var isBridge bool
		if err := crRows.Scan(&clusterID, &animeID, &score, &isBridge); err != nil {
			return fmt.Errorf("scan cluster rec: %w", err)
		}
		rec := ClusterRec{AnimeID: animeID, Score: score}
		if isBridge {
			bridgeRecs[clusterID] = append(bridgeRecs[clusterID], rec)
		} else {
			clusterRecs[clusterID] = append(clusterRecs[clusterID], rec)
		}
	}

	itemRecRows, err := c.pg.Query(ctx,
		`SELECT anime_id, recommended_anime_id, score FROM cf_item_recommendation ORDER BY anime_id, rank`)
	if err != nil {
		return fmt.Errorf("query cf_item_recommendation: %w", err)
	}
	defer itemRecRows.Close()

	itemRecs := make(map[int][]ClusterRec)
	for itemRecRows.Next() {
		var animeID, recAnimeID int
		var score float32
		if err := itemRecRows.Scan(&animeID, &recAnimeID, &score); err != nil {
			return fmt.Errorf("scan item rec: %w", err)
		}
		itemRecs[animeID] = append(itemRecs[animeID], ClusterRec{AnimeID: recAnimeID, Score: score})
	}

	// Build flat contiguous matrix from the map for cache-friendly scoring.
	flatIDs, flatIndex, flatEmb, dim := buildFlat(items)

	// Atomic swap
	c.mu.Lock()
	c.itemEmbeddings = items
	c.itemClusters = clusters
	c.clusterRecs = clusterRecs
	c.bridgeRecs = bridgeRecs
	c.itemRecs = itemRecs
	c.flatEmbeddings = flatEmb
	c.flatIDs = flatIDs
	c.flatIndex = flatIndex
	c.embDim = dim
	c.modelVersion = version
	c.mu.Unlock()

	logger.Info("CF cache loaded", "items", len(items), "clusters", len(clusterRecs), "direct_item_recs", len(itemRecs), "model_version", version)
	return nil
}

// StartPeriodicReload reloads the CF cache every interval if the model version
// in the database has changed. This ensures newly imported embeddings are picked
// up without a server restart.
func (c *Cache) StartPeriodicReload(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var dbVersion int
				err := c.pg.QueryRow(ctx,
					`SELECT COALESCE(MAX(model_version), 0) FROM cf_item_embedding`).Scan(&dbVersion)
				if err != nil {
					logger.Warn("cf cache reload: failed to check model version", "error", err)
					continue
				}
				c.mu.RLock()
				current := c.modelVersion
				c.mu.RUnlock()
				if dbVersion > current {
					logger.Info("cf cache reload: new model version detected", "current", current, "new", dbVersion)
					if err := c.Load(ctx); err != nil {
						logger.Warn("cf cache reload failed", "error", err)
					} else if c.onReload != nil {
						c.onReload(ctx)
					}
				}
			}
		}
	}()
}

// Ready returns true if the cache has been loaded with data.
func (c *Cache) Ready() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.itemEmbeddings) > 0
}

// ModelVersion returns the model version of the currently cached embeddings.
func (c *Cache) ModelVersion() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.modelVersion
}

// Score computes the dot product between a user embedding and an item embedding.
// Returns 0 if the item is not in the cache.
func (c *Cache) Score(userEmb []float32, animeID int) float32 {
	c.mu.RLock()
	idx, ok := c.flatIndex[animeID]
	if !ok {
		c.mu.RUnlock()
		return 0
	}
	off := idx * c.embDim
	s := dotSIMD(userEmb, c.flatEmbeddings[off:off+c.embDim])
	c.mu.RUnlock()
	return s
}

// ScoreMany computes CF scores only for the requested anime IDs.
// Much faster than ScoreAll when the candidate set is smaller than the full catalog.
func (c *Cache) ScoreMany(userEmb []float32, animeIDs []int) map[int]float32 {
	c.mu.RLock()
	defer c.mu.RUnlock()

	dim := c.embDim
	flat := c.flatEmbeddings
	scores := make(map[int]float32, len(animeIDs))
	for _, aid := range animeIDs {
		idx, ok := c.flatIndex[aid]
		if !ok {
			continue
		}
		off := idx * dim
		scores[aid] = dotSIMD(userEmb, flat[off:off+dim])
	}
	return scores
}

// scoreHeap is a min-heap of ScoredItem ordered by Score. ScoreTopK uses it to
// keep the k highest-scoring candidates in O(N log k) without a full sort.
type scoreHeap []ScoredItem

func (h scoreHeap) Len() int           { return len(h) }
func (h scoreHeap) Less(i, j int) bool { return h[i].Score < h[j].Score }
func (h scoreHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *scoreHeap) Push(x any)        { *h = append(*h, x.(ScoredItem)) }
func (h *scoreHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	*h = old[:n-1]
	return it
}

// ScoreTopK scores the given candidate ids against userEmb and returns the k
// highest-scoring items, using a bounded min-heap (O(N log k)) instead of the
// full sort + map allocation of ScoreMany. The result is not fully sorted (heap
// order) — callers that need a strict order should sort it. Candidate ids absent
// from the CF index are skipped; when k <= 0 or k exceeds the number of scorable
// candidates, all scorable candidates are returned.
func (c *Cache) ScoreTopK(userEmb []float32, animeIDs []int, k int) []ScoredItem {
	c.mu.RLock()
	defer c.mu.RUnlock()

	dim := c.embDim
	flat := c.flatEmbeddings
	if k <= 0 || k > len(animeIDs) {
		k = len(animeIDs)
	}
	h := make(scoreHeap, 0, k+1)
	for _, aid := range animeIDs {
		idx, ok := c.flatIndex[aid]
		if !ok {
			continue
		}
		off := idx * dim
		s := dotSIMD(userEmb, flat[off:off+dim])
		if h.Len() < k {
			heap.Push(&h, ScoredItem{AnimeID: aid, Score: s})
		} else if s > h[0].Score {
			h[0] = ScoredItem{AnimeID: aid, Score: s}
			heap.Fix(&h, 0)
		}
	}
	return h
}

// ScoreAll computes CF scores for all items against a user embedding.
// Returns a map of anime_id -> score.
func (c *Cache) ScoreAll(userEmb []float32) map[int]float32 {
	c.mu.RLock()
	defer c.mu.RUnlock()

	n := len(c.flatIDs)
	dim := c.embDim
	flat := c.flatEmbeddings
	scores := make(map[int]float32, n)
	for i := 0; i < n; i++ {
		off := i * dim
		scores[c.flatIDs[i]] = dotSIMD(userEmb, flat[off:off+dim])
	}
	return scores
}

// TopN returns the top N items by CF score for a user embedding.
type ScoredItem struct {
	AnimeID int
	Score   float32
}

// topNPool reuses the scratch slice for TopN to avoid per-request allocation
// (Netflix Step 3: ThreadLocal buffer reuse).
var topNPool = sync.Pool{
	New: func() any {
		s := make([]ScoredItem, 0, 8192)
		return &s
	},
}

func (c *Cache) TopN(userEmb []float32, n int, exclude map[int]bool) []ScoredItem {
	c.mu.RLock()
	defer c.mu.RUnlock()

	numItems := len(c.flatIDs)
	dim := c.embDim
	flat := c.flatEmbeddings

	// Borrow scratch slice from pool.
	scratchPtr := topNPool.Get().(*[]ScoredItem)
	scratch := (*scratchPtr)[:0]

	for i := 0; i < numItems; i++ {
		aid := c.flatIDs[i]
		if exclude != nil && exclude[aid] {
			continue
		}
		off := i * dim
		scratch = append(scratch, ScoredItem{
			AnimeID: aid,
			Score:   dotSIMD(userEmb, flat[off:off+dim]),
		})
	}

	sort.Slice(scratch, func(i, j int) bool {
		return scratch[i].Score > scratch[j].Score
	})

	if len(scratch) > n {
		scratch = scratch[:n]
	}

	// Copy result out before returning scratch to pool.
	result := make([]ScoredItem, len(scratch))
	copy(result, scratch)

	*scratchPtr = scratch
	topNPool.Put(scratchPtr)

	return result
}

// ClusterTopN returns the top N items in a cluster ranked by cosine similarity
// to the given item embedding. Only considers items that belong to the cluster.
func (c *Cache) ClusterTopN(itemEmb []float32, clusterID, n int, excludeID int) []ScoredItem {
	c.mu.RLock()
	defer c.mu.RUnlock()

	dim := c.embDim
	if len(itemEmb) != dim {
		return nil
	}

	// Iterate cluster members via clusterRecs (which lists all items in this cluster).
	members := c.clusterRecs[clusterID]
	scratch := make([]ScoredItem, 0, len(members))
	for _, rec := range members {
		if rec.AnimeID == excludeID {
			continue
		}
		idx, ok := c.flatIndex[rec.AnimeID]
		if !ok {
			continue
		}
		off := idx * dim
		scratch = append(scratch, ScoredItem{
			AnimeID: rec.AnimeID,
			Score:   dotSIMD(itemEmb, c.flatEmbeddings[off:off+dim]),
		})
	}

	sort.Slice(scratch, func(i, j int) bool {
		return scratch[i].Score > scratch[j].Score
	})

	if len(scratch) > n {
		scratch = scratch[:n]
	}
	return scratch
}

// ClusterNeighbors returns the top items in a given cluster.
func (c *Cache) ClusterNeighbors(clusterID, limit int) []ClusterRec {
	return c.ClusterNeighborsRange(clusterID, 0, limit)
}

// ClusterNeighborsRange returns a window of items in a given cluster.
// offset skips that many leading items; limit <= 0 means "to the end".
func (c *Cache) ClusterNeighborsRange(clusterID, offset, limit int) []ClusterRec {
	c.mu.RLock()
	recs := c.clusterRecs[clusterID]
	c.mu.RUnlock()

	if offset < 0 {
		offset = 0
	}
	if offset >= len(recs) {
		return nil
	}
	recs = recs[offset:]
	if limit > 0 && len(recs) > limit {
		return recs[:limit]
	}
	return recs
}

// BridgeNeighbors returns cross-cluster bridge items for a given cluster.
func (c *Cache) BridgeNeighbors(clusterID, limit int) []ClusterRec {
	c.mu.RLock()
	recs := c.bridgeRecs[clusterID]
	c.mu.RUnlock()

	if len(recs) > limit {
		return recs[:limit]
	}
	return recs
}

// GetItemCluster returns the cluster ID for an anime, or -1 if not found.
func (c *Cache) GetItemCluster(animeID int) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if cid, ok := c.itemClusters[animeID]; ok {
		return cid
	}
	return -1
}

// GetItemEmbedding returns the embedding for an item, or nil if not found.
func (c *Cache) GetItemEmbedding(animeID int) []float32 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.itemEmbeddings[animeID]
}

// DirectItemNeighbors returns direct item-item recommendations when the active
// CF model exported native item neighbors.
func (c *Cache) DirectItemNeighbors(animeID, limit int) []ClusterRec {
	c.mu.RLock()
	recs := c.itemRecs[animeID]
	c.mu.RUnlock()

	if len(recs) > limit {
		return recs[:limit]
	}
	return recs
}

// FoldInUser creates a provisional user embedding by averaging the embeddings
// of items the user has interacted with, weighted by their scores.
func (c *Cache) FoldInUser(animeScores map[int]float32) []float32 {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if len(animeScores) == 0 {
		return nil
	}

	var dim int
	for _, emb := range c.itemEmbeddings {
		dim = len(emb)
		break
	}
	if dim == 0 {
		return nil
	}

	result := make([]float32, dim)
	var totalWeight float32

	for animeID, weight := range animeScores {
		emb, ok := c.itemEmbeddings[animeID]
		if !ok {
			continue
		}
		for i, v := range emb {
			result[i] += v * weight
		}
		totalWeight += weight
	}

	if totalWeight == 0 {
		return nil
	}

	// Average and L2-normalize
	for i := range result {
		result[i] /= totalWeight
	}

	var norm float32
	for _, v := range result {
		norm += v * v
	}
	norm = float32(math.Sqrt(float64(norm)))
	if norm > 0 {
		for i := range result {
			result[i] /= norm
		}
	}

	return result
}

// AnimeIDs returns a copy of the anime IDs in the order matching the flat
// embedding matrix. Callers (e.g. the reranker) need this to align their own
// per-item tables with cfcache's row indices.
func (c *Cache) AnimeIDs() []int {
	c.mu.RLock()
	out := make([]int, len(c.flatIDs))
	copy(out, c.flatIDs)
	c.mu.RUnlock()
	return out
}

// IDIndex returns a copy of the anime_id -> row index map.
func (c *Cache) IDIndex() map[int]int {
	c.mu.RLock()
	out := make(map[int]int, len(c.flatIndex))
	for k, v := range c.flatIndex {
		out[k] = v
	}
	c.mu.RUnlock()
	return out
}

// NumClusters returns the number of distinct clusters.
func (c *Cache) NumClusters() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.clusterRecs)
}

// ClusterSizes returns a map of cluster_id -> number of items in that cluster.
func (c *Cache) ClusterSizes() map[int]int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	sizes := make(map[int]int, len(c.clusterRecs))
	for cid := range c.clusterRecs {
		sizes[cid] = len(c.clusterRecs[cid])
	}
	return sizes
}

// buildFlat packs a map of embeddings into a contiguous row-major float32 slice
// for cache-friendly sequential access during scoring.
func buildFlat(items map[int][]float32) (ids []int, index map[int]int, flat []float32, dim int) {
	n := len(items)
	if n == 0 {
		return nil, nil, nil, 0
	}
	for _, emb := range items {
		dim = len(emb)
		break
	}

	ids = make([]int, 0, n)
	index = make(map[int]int, n)
	flat = make([]float32, n*dim)

	i := 0
	for id, emb := range items {
		ids = append(ids, id)
		index[id] = i
		copy(flat[i*dim:], emb)
		i++
	}
	return
}

// dotUnrolled is the pure-Go fallback for dotSIMD on platforms without AVX2
// or on non-amd64 architectures. Uses 8x loop unrolling for instruction-level
// parallelism.
func dotUnrolled(a, b []float32) float32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}

	var s0, s1, s2, s3, s4, s5, s6, s7 float32
	i := 0
	for ; i+7 < n; i += 8 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
		s4 += a[i+4] * b[i+4]
		s5 += a[i+5] * b[i+5]
		s6 += a[i+6] * b[i+6]
		s7 += a[i+7] * b[i+7]
	}
	sum := (s0 + s1) + (s2 + s3) + (s4 + s5) + (s6 + s7)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}
