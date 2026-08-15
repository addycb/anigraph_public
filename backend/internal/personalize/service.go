// Package personalize provides interest-based reranking of arbitrary anime
// candidate sets for logged-in users. It is a thin orchestration layer over the
// CF cache (candidate scoring) and the trained XGBoost reranker (final ranking),
// reusing the exact fold-in + gating sequence proven in
// internal/api/user/reranker_path.go so listing pages stay in lockstep with the
// recommendations serving path.
//
// It imports only cfcache + reranker (no api packages) to stay free of import
// cycles, so any api handler can depend on it.
package personalize

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/cfcache"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/reranker"
)

var logger = logging.Component("personalize")

// Fold-in constants match reranker_path.go: synthesize score=90 for every
// favorite so the fold-in weight (90-50)/50 = 0.8 matches the training
// distribution the reranker saw.
const (
	synthesizedScore float32 = 90.0
	foldInWeight     float32 = 0.8
)

// Service orchestrates CF retrieval + XGBoost reranking for a user. All methods
// are safe to call when cf or rr are nil / not ready — they report
// personalized=false and the caller keeps its default ordering.
type Service struct {
	pg *pgxpool.Pool
	cf *cfcache.Cache
	rr *reranker.Service
}

// NewService constructs a Service. cf and rr may be nil (the reranker is gated
// on the model file existing on disk); the gate handles that uniformly.
func NewService(pg *pgxpool.Pool, cf *cfcache.Cache, rr *reranker.Service) *Service {
	return &Service{pg: pg, cf: cf, rr: rr}
}

// ready reports whether the CF cache and reranker (model + statics) are loaded.
func (s *Service) ready() bool {
	return s != nil && s.cf != nil && s.cf.Ready() &&
		s.rr != nil && s.rr.Ready() && s.rr.Statics() != nil
}

// userSignal bundles everything both ranking methods need from the user.
type userSignal struct {
	foldEmb       []float32
	favorites     []int // known to the CF/statics index
	trainScores   []float32
	anilistUserID int64
}

// buildSignal loads the user's favorites, gates on having enough that the CF
// index knows about, and computes the fold-in embedding. Returns (nil, false)
// when the gate doesn't open. Mirrors reranker_path.go:36-117.
func (s *Service) buildSignal(ctx context.Context, userID string) (*userSignal, bool) {
	if !s.ready() || userID == "" {
		return nil, false
	}
	statics := s.rr.Statics()

	favorites, err := s.loadFavorites(ctx, userID)
	if err != nil {
		logger.Warn("load favorites failed", "user", userID, "error", err)
		return nil, false
	}

	// Keep only favorites the CF model knows about — those carry the signal.
	known := favorites[:0]
	for _, aid := range favorites {
		if _, ok := statics.IDToIdx[aid]; ok {
			known = append(known, aid)
		}
	}
	favorites = known
	if len(favorites) < reranker.MinFavoritesForReranker {
		return nil, false
	}

	trainScores := make([]float32, len(favorites))
	animeScores := make(map[int]float32, len(favorites))
	for i, aid := range favorites {
		trainScores[i] = synthesizedScore
		animeScores[aid] = foldInWeight
	}
	foldEmb := s.cf.FoldInUser(animeScores)
	if foldEmb == nil {
		return nil, false
	}

	var anilistUserID int64
	if err := s.pg.QueryRow(ctx,
		`SELECT anilist_user_id FROM user_anilist_link WHERE user_id = $1::uuid`,
		userID).Scan(&anilistUserID); err != nil && err != pgx.ErrNoRows {
		logger.Warn("anilist link lookup failed", "user", userID, "error", err)
	}

	return &userSignal{
		foldEmb:       foldEmb,
		favorites:     favorites,
		trainScores:   trainScores,
		anilistUserID: anilistUserID,
	}, true
}

func (s *Service) loadFavorites(ctx context.Context, userID string) ([]int, error) {
	rows, err := s.pg.Query(ctx, `
		SELECT uli.anime_id
		  FROM user_list_items uli
		  JOIN user_lists ul ON uli.list_id = ul.id
		 WHERE ul.user_id = $1 AND ul.list_type = 'favorites'
		 ORDER BY uli.id ASC`, userID)
	if err != nil {
		return nil, fmt.Errorf("query favorites: %w", err)
	}
	defer rows.Close()
	var favorites []int
	for rows.Next() {
		var aid int
		if rows.Scan(&aid) == nil {
			favorites = append(favorites, aid)
		}
	}
	return favorites, rows.Err()
}

// Eligible reports whether interest-based reranking will engage for this user.
// Used by the frontend to decide whether to default the browse grid to "For You".
func (s *Service) Eligible(ctx context.Context, userID string) bool {
	_, ok := s.buildSignal(ctx, userID)
	return ok
}

// rank scores the given CF-index candidate ids (already paired with their
// fold-in dot) with the XGBoost model and returns anime ids in ranked order.
func (s *Service) rank(ctx context.Context, sig *userSignal, scored []cfcache.ScoredItem) ([]int, error) {
	statics := s.rr.Statics()
	// Pre-sort desc by fold-in dot: that order feeds the rank-inverse feature.
	sort.Slice(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })

	candidates := make([]reranker.Candidate, 0, len(scored))
	for _, si := range scored {
		idx, ok := statics.IDToIdx[si.AnimeID]
		if !ok {
			continue
		}
		candidates = append(candidates, reranker.Candidate{Idx: idx, FoldinDot: si.Score})
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	ranked, err := s.rr.Rank(ctx, reranker.RankInput{
		AnilistUserID: sig.anilistUserID,
		TrainAnimeIDs: sig.favorites,
		TrainScores:   sig.trainScores,
		Candidates:    candidates,
	})
	if err != nil {
		return nil, fmt.Errorf("reranker.Rank: %w", err)
	}
	out := make([]int, len(ranked))
	for i, rc := range ranked {
		out[i] = rc.AnimeID
	}
	return out, nil
}

// resolveAnilist maps the given anilist ids to internal anime.id. The CF cache,
// item statics and user favorites all live in internal-id space, while the API /
// frontend speak anilist ids — this is the single translation boundary. Returns
// anilist->internal and the reverse internal->anilist (only for rows that exist).
func (s *Service) resolveAnilist(ctx context.Context, anilistIDs []int) (a2i, i2a map[int]int) {
	a2i = make(map[int]int, len(anilistIDs))
	i2a = make(map[int]int, len(anilistIDs))
	rows, err := s.pg.Query(ctx,
		`SELECT id, anilist_id FROM anime WHERE anilist_id = ANY($1)`, anilistIDs)
	if err != nil {
		logger.Warn("resolveAnilist query failed", "error", err)
		return a2i, i2a
	}
	defer rows.Close()
	for rows.Next() {
		var internalID, anilistID int
		if rows.Scan(&internalID, &anilistID) == nil {
			a2i[anilistID] = internalID
			i2a[internalID] = anilistID
		}
	}
	return a2i, i2a
}

// favInterleaveStep controls how densely the user's favorites are spliced into
// the top of the reranked list: one favorite every `step` slots, on average.
// May be fractional — 3.5 alternates gaps of 3 and 4. Keeps loved titles high
// but scattered (not a block) and not buried. Cosmetic — not a tuned weight.
const favInterleaveStep = 3.5

// RankIDs reorders an explicit candidate set (anilist ids) by the user's
// interest (Tier A: studio productions / staff filmography).
//
// The non-favorite items are ranked by the precisely-tuned discovery reranker
// (same model as the recommendations page). The user's favorites are NOT scored
// by it — they're out-of-distribution for that model (it was trained with them
// excluded, so it buries them); instead they carry an explicit positive signal
// and are interleaved into the top at favInterleaveStep so they rank high but
// scattered. Any input id the model can't place (no CF embedding / no anime row)
// keeps its original relative order, appended last — nothing is ever dropped.
// Returns (input-order, false) when the gate doesn't open so the caller keeps
// its default sort.
func (s *Service) RankIDs(ctx context.Context, userID string, anilistIDs []int) ([]int, bool) {
	sig, ok := s.buildSignal(ctx, userID)
	if !ok {
		return anilistIDs, false
	}
	a2i, i2a := s.resolveAnilist(ctx, anilistIDs)
	if len(a2i) == 0 {
		return anilistIDs, false
	}

	favInternal := make(map[int]struct{}, len(sig.favorites))
	for _, f := range sig.favorites {
		favInternal[f] = struct{}{}
	}

	// Partition candidates (input order) into the user's favorites vs the rest.
	var favAnilist []int
	nonFavInternal := make([]int, 0, len(a2i))
	for _, aid := range anilistIDs {
		iid, known := a2i[aid]
		if !known {
			continue // no anime row; appendUnplaced keeps it at the end
		}
		if _, isFav := favInternal[iid]; isFav {
			favAnilist = append(favAnilist, aid)
		} else {
			nonFavInternal = append(nonFavInternal, iid)
		}
	}

	scoreMap := s.cf.ScoreMany(sig.foldEmb, nonFavInternal)
	scored := make([]cfcache.ScoredItem, 0, len(scoreMap))
	for id, sc := range scoreMap {
		scored = append(scored, cfcache.ScoredItem{AnimeID: id, Score: sc})
	}
	orderedInternal, err := s.rank(ctx, sig, scored)
	if err != nil {
		logger.Warn("RankIDs failed", "user", userID, "error", err)
		return anilistIDs, false
	}
	if len(orderedInternal) == 0 && len(favAnilist) == 0 {
		return anilistIDs, false
	}

	rankedAnilist := make([]int, 0, len(orderedInternal))
	for _, iid := range orderedInternal {
		if aid, ok := i2a[iid]; ok {
			rankedAnilist = append(rankedAnilist, aid)
		}
	}

	interleaved := interleaveFavorites(rankedAnilist, favAnilist, favInterleaveStep)
	return appendUnplaced(interleaved, anilistIDs), true
}

// interleaveFavorites splices favs into ranked at an average cadence of one
// favorite every `step` slots, so they appear high but scattered rather than as
// a block at the very top. `step` may be fractional (3.5 alternates gaps of 3
// and 4); a whole step reproduces exact every-Nth-slot placement. Favorites keep
// their given relative order; once ranked is exhausted, remaining favs are
// appended. Uses an error-accumulator so fractional cadences distribute evenly.
func interleaveFavorites(ranked, favs []int, step float64) []int {
	if len(favs) == 0 {
		return ranked
	}
	if step < 2 {
		step = 2
	}
	out := make([]int, 0, len(ranked)+len(favs))
	density := 1.0 / step
	acc := 0.0
	fi, ri := 0, 0
	for ri < len(ranked) || fi < len(favs) {
		acc += density
		switch {
		// 1e-9 tolerance so a whole step lands a favorite on its exact slot
		// despite float rounding (e.g. 3×(1/3) summing to 0.999…).
		case fi < len(favs) && ri < len(ranked) && acc >= 1-1e-9:
			out = append(out, favs[fi])
			fi++
			acc -= 1
		case ri < len(ranked):
			out = append(out, ranked[ri])
			ri++
		default:
			out = append(out, favs[fi])
			fi++
		}
	}
	return out
}

// appendUnplaced returns ranked followed by every id in original not already in
// ranked, preserving original order. Guarantees no page item is dropped even if
// the model placed only a subset.
func appendUnplaced(ranked, original []int) []int {
	seen := make(map[int]struct{}, len(ranked))
	for _, id := range ranked {
		seen[id] = struct{}{}
	}
	out := make([]int, len(ranked), len(original)+len(ranked))
	copy(out, ranked)
	for _, id := range original {
		if _, ok := seen[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// PoolCandidate is a filter-matched, CF-embedded candidate with both id forms
// already resolved. The caller produces these from a single cf_item_embedding
// JOIN scan, so RankPool can skip the anilist->internal translation that
// resolveAnilist would otherwise repeat over the (now uncapped) pool.
type PoolCandidate struct {
	InternalID int
	AnilistID  int
}

// RankPool runs the two-stage browse path (Tier B): CF-score the whole candidate
// pool, take the top-k by CF relevance via a bounded heap, then rerank just
// those. Candidates arrive pre-resolved (filter-matched and known to have a CF
// embedding), so there is no popularity cap and no second id-translation scan.
// Returns the ranked head as anilist ids, or (nil, false) when the gate doesn't
// open; the caller appends a default-sorted tail.
func (s *Service) RankPool(ctx context.Context, userID string, candidates []PoolCandidate, k int) ([]int, bool) {
	sig, ok := s.buildSignal(ctx, userID)
	if !ok {
		return nil, false
	}
	if len(candidates) == 0 {
		return nil, false
	}

	internalIDs := make([]int, len(candidates))
	i2a := make(map[int]int, len(candidates))
	for i, c := range candidates {
		internalIDs[i] = c.InternalID
		i2a[c.InternalID] = c.AnilistID
	}

	// CF top-k by relevance feeds the expensive reranker (the rest fall to the
	// caller's tail fallback). ScoreTopK keeps only k via a min-heap, avoiding a
	// full sort + map over the whole pool.
	scored := s.cf.ScoreTopK(sig.foldEmb, internalIDs, k)
	if len(scored) == 0 {
		return nil, false
	}

	orderedInternal, err := s.rank(ctx, sig, scored)
	if err != nil {
		logger.Warn("RankPool failed", "user", userID, "error", err)
		return nil, false
	}
	out := make([]int, 0, len(orderedInternal))
	for _, iid := range orderedInternal {
		if aid, ok := i2a[iid]; ok {
			out = append(out, aid)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}
