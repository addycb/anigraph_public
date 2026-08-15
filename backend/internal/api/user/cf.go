package user

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
)

// lookupUserCFEmbedding returns the CF embedding for the given app user.
// It checks user_anilist_link -> cf_user_embedding first; if not found,
// attempts a fold-in from the user's favorites.
func (h *Handler) lookupUserCFEmbedding(ctx context.Context, userID string) []float32 {
	// Try direct lookup via linked AniList account.
	// Also check model_version matches the in-memory cache to avoid scoring
	// user embeddings from one training run against item embeddings from another.
	var emb []float32
	var embVersion int
	err := h.pg.QueryRow(ctx, `
		SELECT ce.embedding, ce.model_version
		FROM user_anilist_link ual
		JOIN cf_user_embedding ce ON ce.anilist_user_id = ual.anilist_user_id
		WHERE ual.user_id = $1::uuid`, userID).Scan(&emb, &embVersion)
	if err == nil && len(emb) > 0 && embVersion == h.cf.ModelVersion() {
		return emb
	}

	// Fold-in: average item embeddings from user's favorites weighted by position.
	rows, err := h.pg.Query(ctx, `
		SELECT uli.anime_id
		FROM user_list_items uli
		JOIN user_lists ul ON uli.list_id = ul.id
		WHERE ul.user_id = $1 AND ul.list_type = 'favorites'
		ORDER BY uli.id ASC`, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	animeScores := make(map[int]float32)
	pos := 0
	for rows.Next() {
		var animeID int
		if rows.Scan(&animeID) == nil {
			// Weight decreases with position
			animeScores[animeID] = 1.0 / (1.0 + float32(pos)*0.1)
			pos++
		}
	}

	if len(animeScores) < 3 {
		return nil // not enough data for meaningful fold-in
	}

	return h.cf.FoldInUser(animeScores)
}

// lookupListCFEmbedding creates a list-level CF embedding from the list's items.
// This works for item-only models because it only depends on cached item embeddings.
func (h *Handler) lookupListCFEmbedding(ctx context.Context, listID int) []float32 {
	if h.cf == nil || !h.cf.Ready() {
		return nil
	}

	rows, err := h.pg.Query(ctx, `
		SELECT anime_id
		FROM user_list_items
		WHERE list_id = $1
		ORDER BY id ASC`, listID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	animeScores := make(map[int]float32)
	pos := 0
	for rows.Next() {
		var animeID int
		if rows.Scan(&animeID) == nil {
			animeScores[animeID] = 1.0 / (1.0 + float32(pos)*0.1)
			pos++
		}
	}

	if len(animeScores) < 3 {
		return nil
	}

	return h.cf.FoldInUser(animeScores)
}

// LinkAniList handles POST /api/user/link-anilist.
// Accepts {"anilist_user_id": 12345} and creates user_anilist_link row.
func (h *Handler) LinkAniList(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		httputil.Error(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	ctx := r.Context()

	var body struct {
		AniListUserID int `json:"anilist_user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.AniListUserID == 0 {
		httputil.Error(w, http.StatusBadRequest, "anilist_user_id is required")
		return
	}

	// Verify the AniList user exists in our dataset.
	var exists bool
	err := h.pg.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM anilist_users WHERE anilist_user_id = $1)`,
		body.AniListUserID).Scan(&exists)
	if err != nil || !exists {
		httputil.Error(w, http.StatusBadRequest, "AniList user not found in our dataset")
		return
	}

	_, err = h.pg.Exec(ctx, `
		INSERT INTO user_anilist_link (user_id, anilist_user_id)
		VALUES ($1::uuid, $2)
		ON CONFLICT (user_id) DO UPDATE SET anilist_user_id = $2, linked_at = CURRENT_TIMESTAMP`,
		userID, body.AniListUserID)
	if err != nil {
		httputil.DBError(w, err, "link anilist account")
		return
	}

	// Enqueue CF fold-in (runs in background worker). The "link" scope_key
	// tells computeCFFoldIn to chain a recommendations job after completion,
	// so the CF embedding is available before recommendation scoring begins.
	if err := enqueueRefreshJobWithScope(ctx, h.pg, refreshJobTypeCFFoldIn, userID, "link", true); err != nil {
		logger.Warn("failed to enqueue cf fold-in after anilist link", "error", err)
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":         true,
		"anilist_user_id": body.AniListUserID,
	})
}

// computeCFFoldIn is called by the background worker for refreshJobTypeCFFoldIn.
// Looks up the user's linked AniList account and creates a provisional CF embedding
// if no trained embedding exists.
func (h *Handler) computeCFFoldIn(ctx context.Context, userID string, chainRecs bool) error {
	// When chainRecs is true (LinkAniList flow), enqueue recommendations after
	// fold-in completes so the user gets hybrid recs immediately. When false
	// (bulk re-fold-in after model import), skip to avoid flooding the job queue.
	defer func() {
		if chainRecs {
			if err := EnqueueRefreshJob(ctx, h.pg, refreshJobTypeRecommendations, userID, nil, true); err != nil {
				logger.Warn("failed to enqueue recommendations after cf fold-in", "error", err)
			}
		}
	}()

	if h.cf == nil || !h.cf.Ready() {
		return nil
	}

	var anilistUserID int
	err := h.pg.QueryRow(ctx,
		`SELECT anilist_user_id FROM user_anilist_link WHERE user_id = $1::uuid`,
		userID).Scan(&anilistUserID)
	if err != nil {
		return nil // no linked account, nothing to fold in
	}

	// Skip if the user already has a trained (non-provisional) embedding.
	var hasTrained bool
	_ = h.pg.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM cf_user_embedding WHERE anilist_user_id = $1 AND NOT is_provisional)`,
		anilistUserID).Scan(&hasTrained)
	if hasTrained {
		return nil
	}

	h.foldInAndStoreProvisional(ctx, anilistUserID)
	return nil
}

// foldInAndStoreProvisional creates a provisional CF embedding from the user's
// AniList watch history and stores it for future scoring.
func (h *Handler) foldInAndStoreProvisional(ctx context.Context, anilistUserID int) {
	// Get user's completed/watching anime with scores
	rows, err := h.pg.Query(ctx, `
		SELECT a.id, um.score_normalized_100
		FROM anilist_user_media um
		JOIN anime a ON a.anilist_id = um.anilist_media_id
		WHERE um.anilist_user_id = $1
			AND um.media_type = 'ANIME'
			AND um.status IN ('COMPLETED', 'CURRENT')
		LIMIT 2000`, anilistUserID)
	if err != nil {
		return
	}
	defer rows.Close()

	animeScores := make(map[int]float32)
	for rows.Next() {
		var animeID int
		var scoreNorm *float64
		if rows.Scan(&animeID, &scoreNorm) != nil {
			continue
		}
		w := float32(0.6)
		if scoreNorm != nil && *scoreNorm > 0 {
			w = float32(*scoreNorm) / 100.0
		}
		animeScores[animeID] = w
	}

	if len(animeScores) < 5 {
		return
	}

	emb := h.cf.FoldInUser(animeScores)
	if emb == nil {
		return
	}

	// Use the cache's model version, not the DB's, because FoldInUser computed
	// the embedding from the cache's item embeddings. If the DB has newer
	// embeddings that the cache hasn't loaded yet, tagging with the DB version
	// would falsely claim compatibility with the new model.
	version := h.cf.ModelVersion()

	_, _ = h.pg.Exec(ctx, `
		INSERT INTO cf_user_embedding (anilist_user_id, embedding, is_provisional, model_version)
		VALUES ($1, $2, TRUE, $3)
		ON CONFLICT (anilist_user_id) DO UPDATE SET embedding = $2, is_provisional = TRUE, model_version = $3`,
		anilistUserID, emb, version)
}

// GetAniListLink handles GET /api/user/anilist-link.
func (h *Handler) GetAniListLink(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		httputil.Error(w, http.StatusUnauthorized, "Not authenticated")
		return
	}

	var anilistUserID int
	var anilistName string
	err := h.pg.QueryRow(r.Context(), `
		SELECT ual.anilist_user_id, COALESCE(au.name, '')
		FROM user_anilist_link ual
		LEFT JOIN anilist_users au ON au.anilist_user_id = ual.anilist_user_id
		WHERE ual.user_id = $1::uuid`, userID).Scan(&anilistUserID, &anilistName)
	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "linked": false})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "fetch anilist link")
		return
	}

	// Check if CF embedding exists
	var hasCF bool
	_ = h.pg.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM cf_user_embedding WHERE anilist_user_id = $1)`,
		anilistUserID).Scan(&hasCF)

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":         true,
		"linked":          true,
		"anilist_user_id": anilistUserID,
		"anilist_name":    anilistName,
		"has_cf":          hasCF,
	})
}
