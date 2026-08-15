package anime

import (
	"sync"
	"testing"
)

// TestRerankGenerationGuard verifies the invariant that protects the rerank
// cache from resurrecting a stale ordering when the user's favorites change
// while a compute is in flight: a store started under generation N must be
// rejected once InvalidateUserRerank has bumped the generation past N.
func TestRerankGenerationGuard(t *testing.T) {
	h := NewHandler(nil, nil)
	user := "11111111-1111-1111-1111-111111111111"
	sig := user + "|WHERE a.is_adult = false|[]"

	// Baseline: a store under the current generation succeeds and is served.
	gen := h.userRerankGen(user)
	if !h.storeRerankOrder(sig, user, gen, []int{1, 2, 3}) {
		t.Fatal("store under current generation should succeed")
	}
	if got := h.cachedRerankOrder(sig); got == nil {
		t.Fatal("expected cached order after store")
	}

	// Invalidation drops the user's entries and bumps the generation.
	h.InvalidateUserRerank(user)
	if got := h.cachedRerankOrder(sig); got != nil {
		t.Fatal("expected cache cleared after invalidation")
	}

	// invalidate-then-store order: a compute that read gen BEFORE the
	// invalidation must be rejected — this is the stale ordering computed
	// against pre-change favorites.
	if h.storeRerankOrder(sig, user, gen, []int{1, 2, 3}) {
		t.Fatal("stale store (pre-invalidation generation) must be rejected")
	}
	if got := h.cachedRerankOrder(sig); got != nil {
		t.Fatal("stale entry must not appear in the cache")
	}

	// store-then-invalidate order: the entry lands but the invalidation's
	// prefix delete removes it — covered by the InvalidateUserRerank assertions
	// above; re-verify explicitly.
	gen2 := h.userRerankGen(user)
	if !h.storeRerankOrder(sig, user, gen2, []int{4, 5}) {
		t.Fatal("store under refreshed generation should succeed")
	}
	h.InvalidateUserRerank(user)
	if got := h.cachedRerankOrder(sig); got != nil {
		t.Fatal("invalidation must delete the just-stored entry")
	}

	// A compute started after the invalidation reads the new generation (and,
	// in production, the committed favorites) and stores fine.
	gen3 := h.userRerankGen(user)
	if !h.storeRerankOrder(sig, user, gen3, []int{6}) {
		t.Fatal("fresh store after invalidation should succeed")
	}

	// Other users' generations are independent.
	other := "22222222-2222-2222-2222-222222222222"
	otherSig := other + "|WHERE a.is_adult = false|[]"
	otherGen := h.userRerankGen(other)
	h.InvalidateUserRerank(user) // bump a DIFFERENT user
	if !h.storeRerankOrder(otherSig, other, otherGen, []int{7}) {
		t.Fatal("another user's invalidation must not reject this store")
	}
}

// TestRerankGenerationGuardConcurrent hammers store/invalidate/read from many
// goroutines. Run with -race; correctness assertion: after a final
// invalidation, no entry for the user may remain.
func TestRerankGenerationGuardConcurrent(t *testing.T) {
	h := NewHandler(nil, nil)
	user := "33333333-3333-3333-3333-333333333333"
	sig := user + "|WHERE x|[]"

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				h.InvalidateUserRerank(user)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				gen := h.userRerankGen(user)
				h.storeRerankOrder(sig, user, gen, []int{j})
				h.cachedRerankOrder(sig)
			}
		}()
	}
	wg.Wait()

	h.InvalidateUserRerank(user)
	if got := h.cachedRerankOrder(sig); got != nil {
		t.Fatal("after final invalidation no entry may survive")
	}
}

// TestDailyJitteredOrder verifies the daily perturbation's contract: same
// (user, day) is reproducible, different days/users reshuffle, every item
// survives exactly once, and no item drifts a full window or more from its
// original rank.
func TestDailyJitteredOrder(t *testing.T) {
	n := 200
	order := make([]int, n)
	for i := range order {
		order[i] = 1000 + i
	}
	user := "11111111-1111-1111-1111-111111111111"

	a := dailyJitteredOrder(order, user, "2026-07-04")
	b := dailyJitteredOrder(order, user, "2026-07-04")
	if len(a) != n {
		t.Fatalf("length changed: %d != %d", len(a), n)
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("same user+day must be deterministic")
		}
	}

	// Permutation check + displacement bound.
	pos := make(map[int]int, n)
	for i, id := range a {
		pos[id] = i
	}
	if len(pos) != n {
		t.Fatal("jitter dropped or duplicated items")
	}
	for i, id := range order {
		d := pos[id] - i
		if d < 0 {
			d = -d
		}
		if d >= rerankDailyJitterWindow {
			t.Fatalf("item at rank %d moved %d slots (window %d)", i, d, rerankDailyJitterWindow)
		}
	}

	sameAs := func(x []int) bool {
		for i := range x {
			if x[i] != a[i] {
				return false
			}
		}
		return true
	}
	if sameAs(dailyJitteredOrder(order, user, "2026-07-05")) {
		t.Fatal("different day should produce a different order")
	}
	if sameAs(dailyJitteredOrder(order, "22222222-2222-2222-2222-222222222222", "2026-07-04")) {
		t.Fatal("different user should produce a different order")
	}

	// Degenerate inputs pass through untouched.
	if got := dailyJitteredOrder([]int{7}, user, "2026-07-04"); len(got) != 1 || got[0] != 7 {
		t.Fatal("single-item order must pass through")
	}
	if got := dailyJitteredOrder(nil, user, "2026-07-04"); got != nil {
		t.Fatal("nil order must pass through")
	}
}
