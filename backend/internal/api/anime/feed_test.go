package anime

import (
	"testing"
)

// interleaveFeed is the core ordering logic for the onboarding "For You" feed:
// CF recommendations with a diverse-popular discovery card spliced in every
// feedExploreEveryN slots, deduped across sources, gracefully degrading when
// either source is short. The DB-backed candidate generation is exercised by a
// manual run; this pins the pure ordering contract.

func TestInterleaveFeedCadence(t *testing.T) {
	// everyN=3 => slots 2,5,8 (0-indexed slot%3==2) are discovery.
	exploit := []int{10, 11, 12, 13, 14, 15}
	explore := []int{90, 91, 92}
	got := interleaveFeed(exploit, explore, 3, 9)
	want := []int{10, 11, 90, 12, 13, 91, 14, 15, 92}
	if len(got) != len(want) {
		t.Fatalf("len = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("interleaveFeed = %v, want %v", got, want)
		}
	}
}

func TestInterleaveFeedTrimsToLimit(t *testing.T) {
	exploit := []int{1, 2, 3, 4, 5, 6, 7, 8}
	explore := []int{100, 101, 102, 103}
	got := interleaveFeed(exploit, explore, 3, 4)
	if len(got) != 4 {
		t.Fatalf("expected 4 items, got %d: %v", len(got), got)
	}
}

func TestInterleaveFeedNoFavorites(t *testing.T) {
	// Zero favorites => empty exploit => feed is pure diverse-popular discovery.
	explore := []int{100, 101, 102, 103, 104}
	got := interleaveFeed(nil, explore, 3, 5)
	want := []int{100, 101, 102, 103, 104}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("no-favorites feed = %v, want %v", got, want)
		}
	}
}

func TestInterleaveFeedExploreExhaustedFallsBackToExploit(t *testing.T) {
	// A discovery slot with no discovery items left must be filled by a
	// recommendation, never dropped or left short.
	exploit := []int{1, 2, 3, 4, 5}
	explore := []int{90} // exhausts after the first discovery slot
	got := interleaveFeed(exploit, explore, 3, 5)
	if len(got) != 5 {
		t.Fatalf("expected feed to fill 5 slots, got %d: %v", len(got), got)
	}
	// 90 appears once; the rest are exploit items in order.
	if c := countOccurrences(got, 90); c != 1 {
		t.Fatalf("expected explore item once, got %d: %v", c, got)
	}
}

func TestInterleaveFeedDeduplicates(t *testing.T) {
	// A title present in both the CF and popular pools must appear only once.
	exploit := []int{1, 2, 3, 4}
	explore := []int{2, 100, 101}
	got := interleaveFeed(exploit, explore, 3, 10)
	if countOccurrences(got, 2) != 1 {
		t.Fatalf("duplicate id 2 not deduped: %v", got)
	}
	seen := map[int]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("feed contains a duplicate: %v", got)
		}
		seen[id] = true
	}
}

func countOccurrences(s []int, v int) int {
	n := 0
	for _, x := range s {
		if x == v {
			n++
		}
	}
	return n
}
