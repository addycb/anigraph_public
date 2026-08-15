package cfcache

import (
	"math"
	"math/rand/v2"
	"testing"
)

const (
	benchDim      = 256  // matches real embedding dimension
	benchNumItems = 5000 // realistic item count
)

// makeRandEmbedding returns an L2-normalized random float32 slice.
func makeRandEmbedding(dim int) []float32 {
	v := make([]float32, dim)
	var norm float32
	for i := range v {
		v[i] = rand.Float32()*2 - 1
		norm += v[i] * v[i]
	}
	norm = float32(math.Sqrt(float64(norm)))
	for i := range v {
		v[i] /= norm
	}
	return v
}

// populateCache fills the cache with n random items of the given dimension.
func populateCache(c *Cache, n, dim int) {
	items := make(map[int][]float32, n)
	clusters := make(map[int]int, n)
	for i := 0; i < n; i++ {
		items[i] = makeRandEmbedding(dim)
		clusters[i] = i % 10
	}
	flatIDs, flatIndex, flatEmb, embDim := buildFlat(items)
	c.mu.Lock()
	c.itemEmbeddings = items
	c.itemClusters = clusters
	c.flatEmbeddings = flatEmb
	c.flatIDs = flatIDs
	c.flatIndex = flatIndex
	c.embDim = embDim
	c.modelVersion = 1
	c.mu.Unlock()
}

// dotScalar is the naive reference implementation, used only in tests
// to verify SIMD correctness.
func dotScalar(a, b []float32) float32 {
	var sum float32
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

// ── Correctness ───────────────────────────────────────────────────────

func TestDotSIMDMatchesScalar(t *testing.T) {
	for _, dim := range []int{1, 7, 8, 15, 16, 63, 64, 128, 256, 300} {
		a := makeRandEmbedding(dim)
		b := makeRandEmbedding(dim)
		want := dotScalar(a, b)
		got := dotSIMD(a, b)
		if diff := math.Abs(float64(want - got)); diff > 1e-5 {
			t.Errorf("dim=%d: scalar=%.8f simd=%.8f diff=%e", dim, want, got, diff)
		}
	}
}

func TestScoreManyMatchesScoreAll(t *testing.T) {
	c := &Cache{}
	populateCache(c, 200, benchDim)
	userEmb := makeRandEmbedding(benchDim)

	all := c.ScoreAll(userEmb)
	ids := make([]int, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	many := c.ScoreMany(userEmb, ids)

	for id, want := range all {
		got := many[id]
		if diff := math.Abs(float64(want - got)); diff > 1e-5 {
			t.Errorf("id=%d: ScoreAll=%.8f ScoreMany=%.8f diff=%e", id, want, got, diff)
		}
	}
}

// ── Benchmarks ────────────────────────────────────────────────────────

func BenchmarkDotScalar(b *testing.B) {
	a := makeRandEmbedding(benchDim)
	v := makeRandEmbedding(benchDim)
	for b.Loop() {
		dotScalar(a, v)
	}
}

func BenchmarkDotSIMD(b *testing.B) {
	a := makeRandEmbedding(benchDim)
	v := makeRandEmbedding(benchDim)
	for b.Loop() {
		dotSIMD(a, v)
	}
}

func BenchmarkScoreAll(b *testing.B) {
	c := &Cache{}
	populateCache(c, benchNumItems, benchDim)
	userEmb := makeRandEmbedding(benchDim)
	b.ResetTimer()
	for b.Loop() {
		c.ScoreAll(userEmb)
	}
}

func BenchmarkScoreMany500(b *testing.B) {
	c := &Cache{}
	populateCache(c, benchNumItems, benchDim)
	userEmb := makeRandEmbedding(benchDim)
	ids := make([]int, 500)
	for i := range ids {
		ids[i] = rand.IntN(benchNumItems)
	}
	b.ResetTimer()
	for b.Loop() {
		c.ScoreMany(userEmb, ids)
	}
}

func BenchmarkTopN(b *testing.B) {
	c := &Cache{}
	populateCache(c, benchNumItems, benchDim)
	userEmb := makeRandEmbedding(benchDim)
	b.ResetTimer()
	for b.Loop() {
		c.TopN(userEmb, 50, nil)
	}
}

func BenchmarkFoldInUser(b *testing.B) {
	c := &Cache{}
	populateCache(c, benchNumItems, benchDim)
	scores := make(map[int]float32, 200)
	for i := 0; i < 200; i++ {
		scores[rand.IntN(benchNumItems)] = rand.Float32()
	}
	b.ResetTimer()
	for b.Loop() {
		c.FoldInUser(scores)
	}
}
