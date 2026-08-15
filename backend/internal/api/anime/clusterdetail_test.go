package anime

import (
	"testing"

	"anigraph/backend/internal/api/cfcache"
)

// Simulates the shelf page's paging loop: the client advances its offset by
// the number of items it received. With filtering applied before windowing,
// every filtered title must be served exactly once, no matter which raw
// positions the filter removes (the raw-space pagination bug duplicated
// titles whenever a page contained filtered-out recs).
func TestFilterAndWindowClusterRecs_PagingNoDuplicates(t *testing.T) {
	const total = 191
	const pageSize = 30

	recs := make([]cfcache.ClusterRec, total)
	infoMap := map[int]clusterAnimeInfo{}
	for i := range recs {
		recs[i] = cfcache.ClusterRec{AnimeID: i + 1}
		// Filter out roughly every 7th title, like adult entries
		// scattered through a shelf.
		if i%7 != 3 {
			infoMap[i+1] = clusterAnimeInfo{anilistID: i + 1}
		}
	}

	seen := map[int]int{}
	got := 0
	for {
		window, size := filterAndWindowClusterRecs(recs, infoMap, got, pageSize)
		if size != len(infoMap) {
			t.Fatalf("size = %d, want filtered total %d", size, len(infoMap))
		}
		if len(window) == 0 {
			break
		}
		for _, rec := range window {
			seen[rec.AnimeID]++
		}
		got += len(window)
	}

	if got != len(infoMap) {
		t.Errorf("served %d items, want %d", got, len(infoMap))
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("anime %d served %d times, want once", id, n)
		}
	}
}

func TestFilterAndWindowClusterRecs_Edges(t *testing.T) {
	recs := []cfcache.ClusterRec{{AnimeID: 1}, {AnimeID: 2}, {AnimeID: 3}}
	infoMap := map[int]clusterAnimeInfo{1: {}, 2: {}, 3: {}}

	if window, size := filterAndWindowClusterRecs(recs, infoMap, 5, 30); window != nil || size != 3 {
		t.Errorf("offset past end: got window len %d size %d, want nil window size 3", len(window), size)
	}
	if window, _ := filterAndWindowClusterRecs(recs, infoMap, 0, 0); len(window) != 3 {
		t.Errorf("limit 0 means to-the-end: got %d items, want 3", len(window))
	}
	if window, size := filterAndWindowClusterRecs(recs, map[int]clusterAnimeInfo{}, 0, 30); len(window) != 0 || size != 0 {
		t.Errorf("everything filtered: got window len %d size %d, want 0 and 0", len(window), size)
	}
}
