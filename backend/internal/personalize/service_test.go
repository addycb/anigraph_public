package personalize

import (
	"context"
	"testing"
)

// When the reranker/CF dependencies are absent (model file missing in prod, or
// any not-ready state), the gate must stay closed: every public method reports
// not-personalized and preserves the caller's input so listing pages fall back
// to their default sort. This is the core safety contract and needs no DB.
func TestNotReadyFallsBack(t *testing.T) {
	s := NewService(nil, nil, nil)
	ctx := context.Background()

	if s.Eligible(ctx, "user-1") {
		t.Error("Eligible should be false when cf/rr are nil")
	}

	in := []int{10, 20, 30}
	got, personalized := s.RankIDs(ctx, "user-1", in)
	if personalized {
		t.Error("RankIDs should report personalized=false when not ready")
	}
	if len(got) != len(in) {
		t.Fatalf("RankIDs should return the input unchanged; got %v", got)
	}
	for i := range in {
		if got[i] != in[i] {
			t.Fatalf("RankIDs should preserve input order; got %v want %v", got, in)
		}
	}

	pool, personalized := s.RankPool(ctx, "user-1", []PoolCandidate{{InternalID: 10, AnilistID: 10}}, 100)
	if personalized || pool != nil {
		t.Errorf("RankPool should return (nil, false) when not ready; got (%v, %v)", pool, personalized)
	}
}

// An empty user id can never be eligible (anonymous request).
func TestEmptyUserNotEligible(t *testing.T) {
	s := NewService(nil, nil, nil)
	if s.Eligible(context.Background(), "") {
		t.Error("empty user id must not be eligible")
	}
}

func TestAppendUnplaced(t *testing.T) {
	eq := func(got, want []int) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}

	cases := []struct {
		name         string
		ranked, orig []int
		want         []int
	}{
		{"all ranked", []int{3, 1, 2}, []int{1, 2, 3}, []int{3, 1, 2}},
		{"some unplaced kept in original order", []int{3, 1}, []int{1, 2, 3, 4}, []int{3, 1, 2, 4}},
		{"none ranked falls back to original", nil, []int{1, 2, 3}, []int{1, 2, 3}},
		{"empty original", []int{5}, nil, []int{5}},
		{"no duplicates when ranked subset of original", []int{2}, []int{1, 2}, []int{2, 1}},
	}
	for _, c := range cases {
		if got := appendUnplaced(c.ranked, c.orig); !eq(got, c.want) {
			t.Errorf("%s: appendUnplaced(%v, %v) = %v, want %v", c.name, c.ranked, c.orig, got, c.want)
		}
	}
}

func TestInterleaveFavorites(t *testing.T) {
	eq := func(got, want []int) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}
	cases := []struct {
		name         string
		ranked, favs []int
		step         float64
		want         []int
	}{
		// whole step 3: favorite lands at every 3rd slot (positions 2, 5), scattered not blocked.
		{"scatter at cadence", []int{10, 11, 12, 13, 14}, []int{90, 91}, 3, []int{10, 11, 90, 12, 13, 91, 14}},
		// fractional 3.5: gaps alternate 3 then 4 (favorites at indices 3, 6, 10).
		{"fractional cadence 3.5", []int{10, 11, 12, 13, 14, 15, 16, 17, 18, 19}, []int{90, 91, 92}, 3.5,
			[]int{10, 11, 12, 90, 13, 14, 91, 15, 16, 17, 92, 18, 19}},
		{"no favorites", []int{10, 11, 12}, nil, 3, []int{10, 11, 12}},
		{"more favs than slots dumps rest", []int{10}, []int{90, 91, 92}, 3, []int{10, 90, 91, 92}},
		{"empty ranked returns favs", nil, []int{90, 91}, 3, []int{90, 91}},
	}
	for _, c := range cases {
		got := interleaveFavorites(c.ranked, c.favs, c.step)
		if !eq(got, c.want) {
			t.Errorf("%s: interleaveFavorites(%v,%v,%g)=%v want %v", c.name, c.ranked, c.favs, c.step, got, c.want)
		}
		// invariant: every input id present exactly once
		if len(got) != len(c.ranked)+len(c.favs) {
			t.Errorf("%s: length %d != %d", c.name, len(got), len(c.ranked)+len(c.favs))
		}
	}
}
