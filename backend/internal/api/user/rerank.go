package user

import (
	"encoding/json"
	"net/http"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
)

// maxRerankIDs bounds the candidate set a single rerank request will process,
// protecting the in-process model from an oversized payload. A studio's full
// filmography or a staff member's credits fit comfortably under this.
const maxRerankIDs = 2000

// Rerank handles POST /api/user/rerank — interest-based resorting of an explicit
// candidate set (studio productions / staff filmography "For You" sort).
//
// Body: {"anime_ids": [int...]}  (anilist ids, in the page's current order)
// Resp: {"personalized": bool, "order": [int...]}
//
// When the user doesn't qualify (not enough signal, reranker disabled), it
// returns personalized=false with the input order unchanged so the client keeps
// its default sort.
func (h *Handler) Rerank(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		httputil.Error(w, http.StatusUnauthorized, "Not authenticated")
		return
	}

	var body struct {
		AnimeIDs []int `json:"anime_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(body.AnimeIDs) == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"personalized": false, "order": []int{}})
		return
	}
	if len(body.AnimeIDs) > maxRerankIDs {
		body.AnimeIDs = body.AnimeIDs[:maxRerankIDs]
	}

	if h.personalize == nil {
		httputil.JSON(w, http.StatusOK, map[string]any{"personalized": false, "order": body.AnimeIDs})
		return
	}

	order, personalized := h.personalize.RankIDs(r.Context(), userID, body.AnimeIDs)
	httputil.JSON(w, http.StatusOK, map[string]any{
		"personalized": personalized,
		"order":        order,
	})
}

// Personalization handles GET /api/user/personalization — a cheap eligibility
// check the frontend uses to decide whether to default the browse grid to the
// "For You" sort.
//
// Resp: {"eligible": bool}
func (h *Handler) Personalization(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		httputil.Error(w, http.StatusUnauthorized, "Not authenticated")
		return
	}
	eligible := h.personalize != nil && h.personalize.Eligible(r.Context(), userID)
	httputil.JSON(w, http.StatusOK, map[string]any{"eligible": eligible})
}
