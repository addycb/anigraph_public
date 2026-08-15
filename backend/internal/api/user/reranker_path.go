package user

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"anigraph/backend/internal/reranker"
)

// computeRecommendationsForUserViaReranker is the Phase 2 serving path:
// CF top-200 candidates → XGBoost reranker. Returns (true, nil) only when it
// fully wrote predictions; (false, nil) means the gate didn't open and the
// caller should fall back to the existing hybrid path.
//
// Gating, mirroring docs/RERANKER_OPERATIONS.md and the cold-start study:
//   - reranker service must be loaded (model + statics)
//   - user must have a CF embedding pathway (lookupUserCFEmbedding)
//   - user must have >= MinFavoritesForReranker favorites that are present in
//     the CF item index (otherwise the fold-in is too noisy and quality
//     regresses vs the baseline).
func (h *Handler) computeRecommendationsForUserViaReranker(ctx context.Context, userID string) (bool, error) {
	if h.reranker == nil || !h.reranker.Ready() || h.cf == nil || !h.cf.Ready() {
		return false, nil
	}
	statics := h.reranker.Statics()
	if statics == nil {
		return false, nil
	}

	t0 := time.Now()
	favRows, err := h.pg.Query(ctx, `
		SELECT uli.anime_id
		  FROM user_list_items uli
		  JOIN user_lists ul ON uli.list_id = ul.id
		 WHERE ul.user_id = $1 AND ul.list_type = 'favorites'
		 ORDER BY uli.id ASC`, userID)
	if err != nil {
		return false, fmt.Errorf("load favorites: %w", err)
	}
	var favorites []int
	for favRows.Next() {
		var aid int
		if favRows.Scan(&aid) == nil {
			favorites = append(favorites, aid)
		}
	}
	favRows.Close()
	tLoadFavs := time.Since(t0)

	// Keep only favorites the CF model knows about — those are the model's signal.
	knownFavs := favorites[:0]
	for _, aid := range favorites {
		if _, ok := statics.IDToIdx[aid]; ok {
			knownFavs = append(knownFavs, aid)
		}
	}
	favorites = knownFavs

	if len(favorites) < reranker.MinFavoritesForReranker {
		return false, nil
	}

	// Synthesize score = 90 for every favorite (training-distribution match).
	// Fold-in weight = (90 - 50) / 50 = 0.8.
	const synthesizedScore float32 = 90.0
	const foldInWeight float32 = 0.8

	trainScores := make([]float32, len(favorites))
	animeScores := make(map[int]float32, len(favorites))
	for i, aid := range favorites {
		trainScores[i] = synthesizedScore
		animeScores[aid] = foldInWeight
	}

	t1 := time.Now()
	foldEmb := h.cf.FoldInUser(animeScores)
	tFoldIn := time.Since(t1)
	if foldEmb == nil {
		return false, nil
	}

	exclude := make(map[int]bool, len(favorites))
	for _, aid := range favorites {
		exclude[aid] = true
	}

	t2 := time.Now()
	scored := h.cf.TopN(foldEmb, 200, exclude)
	tTopN := time.Since(t2)
	if len(scored) == 0 {
		return false, nil
	}

	candidates := make([]reranker.Candidate, 0, len(scored))
	for _, s := range scored {
		idx, ok := statics.IDToIdx[s.AnimeID]
		if !ok {
			continue
		}
		candidates = append(candidates, reranker.Candidate{Idx: idx, FoldinDot: s.Score})
	}
	if len(candidates) == 0 {
		return false, nil
	}

	var anilistUserID int64
	err = h.pg.QueryRow(ctx,
		`SELECT anilist_user_id FROM user_anilist_link WHERE user_id = $1::uuid`,
		userID).Scan(&anilistUserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("anilist link lookup: %w", err)
	}

	t3 := time.Now()
	ranked, err := h.reranker.Rank(ctx, reranker.RankInput{
		AnilistUserID: anilistUserID,
		TrainAnimeIDs: favorites,
		TrainScores:   trainScores,
		Candidates:    candidates,
	})
	tRank := time.Since(t3)
	if err != nil {
		return false, fmt.Errorf("reranker.Rank: %w", err)
	}

	t4 := time.Now()
	if err := h.writeRerankedPredictions(ctx, userID, nil, ranked); err != nil {
		return false, err
	}
	tWrite := time.Since(t4)

	logger.Info("reranker user path timing",
		"user_id", userID,
		"favorites", len(favorites),
		"candidates", len(candidates),
		"load_favs_ms", tLoadFavs.Milliseconds(),
		"fold_in_ms", tFoldIn.Milliseconds(),
		"topn_ms", tTopN.Milliseconds(),
		"rank_ms", tRank.Milliseconds(),
		"write_ms", tWrite.Milliseconds())
	return true, nil
}

// computeRecommendationsForListViaReranker is the list-scoped Phase 2 path. It
// mirrors computeRecommendationsForUserViaReranker but uses the list's items
// (not the user's favorites) as the train signal and writes predictions scoped
// to (user_id, list_id). Returns (true, nil) only when it fully wrote
// predictions; (false, nil) means the gate didn't open and the caller should
// fall back to the existing hybrid path.
func (h *Handler) computeRecommendationsForListViaReranker(ctx context.Context, userID string, listID int) (bool, error) {
	if h.reranker == nil || !h.reranker.Ready() || h.cf == nil || !h.cf.Ready() {
		return false, nil
	}
	statics := h.reranker.Statics()
	if statics == nil {
		return false, nil
	}

	itemRows, err := h.pg.Query(ctx,
		`SELECT anime_id FROM user_list_items WHERE list_id = $1 ORDER BY id ASC`, listID)
	if err != nil {
		return false, fmt.Errorf("load list items: %w", err)
	}
	var items []int
	for itemRows.Next() {
		var aid int
		if itemRows.Scan(&aid) == nil {
			items = append(items, aid)
		}
	}
	itemRows.Close()

	known := items[:0]
	for _, aid := range items {
		if _, ok := statics.IDToIdx[aid]; ok {
			known = append(known, aid)
		}
	}
	items = known

	if len(items) < reranker.MinItemsForListReranker {
		return false, nil
	}

	const synthesizedScore float32 = 90.0
	const foldInWeight float32 = 0.8

	trainScores := make([]float32, len(items))
	animeScores := make(map[int]float32, len(items))
	for i, aid := range items {
		trainScores[i] = synthesizedScore
		animeScores[aid] = foldInWeight
	}

	foldEmb := h.cf.FoldInUser(animeScores)
	if foldEmb == nil {
		return false, nil
	}

	exclude := make(map[int]bool, len(items))
	for _, aid := range items {
		exclude[aid] = true
	}

	scored := h.cf.TopN(foldEmb, 200, exclude)
	if len(scored) == 0 {
		return false, nil
	}

	candidates := make([]reranker.Candidate, 0, len(scored))
	for _, s := range scored {
		idx, ok := statics.IDToIdx[s.AnimeID]
		if !ok {
			continue
		}
		candidates = append(candidates, reranker.Candidate{Idx: idx, FoldinDot: s.Score})
	}
	if len(candidates) == 0 {
		return false, nil
	}

	// Tag profile is keyed by anilist_user_id; reuse the owning user's link if any.
	var anilistUserID int64
	err = h.pg.QueryRow(ctx,
		`SELECT anilist_user_id FROM user_anilist_link WHERE user_id = $1::uuid`,
		userID).Scan(&anilistUserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("anilist link lookup: %w", err)
	}
	if anilistUserID == 0 {
		logger.Info("list reranker: owner has no AniList link, tag features will be zero", "user_id", userID, "list_id", listID)
	}

	ranked, err := h.reranker.Rank(ctx, reranker.RankInput{
		AnilistUserID: anilistUserID,
		TrainAnimeIDs: items,
		TrainScores:   trainScores,
		Candidates:    candidates,
	})
	if err != nil {
		return false, fmt.Errorf("reranker.Rank: %w", err)
	}

	if err := h.writeRerankedPredictions(ctx, userID, &listID, ranked); err != nil {
		return false, err
	}
	return true, nil
}

// writeRerankedPredictions persists the reranker's output to user_anime_predictions.
// match_score is normalized to [0, 100] using a sigmoid over the raw model score
// (XGBoost rank:ndcg outputs are unbounded; this just gives the UI a stable scale).
// When listID is nil the rows are scoped to the user's global recs; otherwise
// they're scoped to that list (same row layout as computeRecommendationsForList).
func (h *Handler) writeRerankedPredictions(ctx context.Context, userID string, listID *int, ranked []reranker.ScoredCandidate) error {
	tx, err := h.pg.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin reranked predictions tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if listID == nil {
		if _, err := tx.Exec(ctx,
			`DELETE FROM user_anime_predictions WHERE user_id = $1::uuid AND list_id IS NULL`, userID); err != nil {
			return fmt.Errorf("delete prior predictions: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx,
			`DELETE FROM user_anime_predictions WHERE user_id = $1::uuid AND list_id = $2`, userID, *listID); err != nil {
			return fmt.Errorf("delete prior list predictions: %w", err)
		}
	}

	rows := make([][]any, 0, len(ranked))
	for _, r := range ranked {
		matchScore := int(math.Round(100.0 / (1.0 + math.Exp(-float64(r.Score)))))
		row := []any{
			userID,
			r.AnimeID,
		}
		if listID != nil {
			row = append(row, *listID)
		}
		row = append(row,
			matchScore,
			0.0,              // genre_score
			0.0,              // tag_score
			0.0,              // staff_score
			0.0,              // studio_score
			float64(r.Score), // cf_score (reused as raw reranker score for diagnostics)
			0.0,              // content_score
			"reranker_v1",
		)
		rows = append(rows, row)
	}

	cols := []string{"user_id", "anime_id"}
	if listID != nil {
		cols = append(cols, "list_id")
	}
	cols = append(cols, "match_score", "genre_score", "tag_score", "staff_score", "studio_score", "cf_score", "content_score", "blend_method")

	var copied int64
	if len(rows) > 0 {
		copied, err = tx.CopyFrom(ctx,
			pgx.Identifier{"user_anime_predictions"},
			cols,
			pgx.CopyFromRows(rows),
		)
		if err != nil {
			return fmt.Errorf("copy reranked predictions: %w", err)
		}
		if int(copied) != len(rows) {
			logger.Warn("reranked predictions: copy row-count mismatch",
				"user_id", userID, "list_id", listID, "expected", len(rows), "copied", copied)
		}
	}
	logger.Info("reranked predictions written",
		"user_id", userID, "list_id", listID, "copied", copied)

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit reranked predictions tx: %w", err)
	}
	return nil
}
