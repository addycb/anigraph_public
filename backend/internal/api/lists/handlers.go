package lists

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
	"anigraph/backend/internal/api/user"
	"anigraph/backend/internal/logging"
)

var logger = logging.Component("lists_api")

type Handler struct {
	pg      *pgxpool.Pool
	limiter *middleware.RateLimiter
}

func NewHandler(pg *pgxpool.Pool) *Handler {
	return &Handler{
		pg:      pg,
		limiter: middleware.NewRateLimiter(),
	}
}

type userListSummary struct {
	ID          int       `json:"id"`
	Name        string    `json:"name"`
	Description *string   `json:"description"`
	IsPublic    bool      `json:"isPublic"`
	ShareToken  *string   `json:"shareToken"`
	ListType    string    `json:"listType"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	ItemCount   int       `json:"itemCount"`
	Items       []int     `json:"items"`
}

type publicListSummary struct {
	ID          int       `json:"id"`
	Name        string    `json:"name"`
	Description *string   `json:"description"`
	ShareToken  *string   `json:"shareToken"`
	CreatedAt   time.Time `json:"createdAt"`
	ItemCount   int       `json:"itemCount"`
	Previews    []string  `json:"previews"`
}

type listAnimeItem struct {
	ID                   int       `json:"id"`
	AnilistID            int       `json:"anilistId"`
	Title                string    `json:"title"`
	Description          *string   `json:"description"`
	CoverImage           *string   `json:"coverImage"`
	CoverImageExtraLarge *string   `json:"coverImage_extraLarge"`
	CoverImageLarge      *string   `json:"coverImage_large"`
	CoverImageMedium     *string   `json:"coverImage_medium"`
	BannerImage          *string   `json:"bannerImage,omitempty"`
	Episodes             *int      `json:"episodes"`
	Season               *string   `json:"season"`
	SeasonYear           *int      `json:"seasonYear"`
	AverageScore         *int      `json:"averageScore"`
	Popularity           *int      `json:"popularity"`
	Format               *string   `json:"format"`
	Status               *string   `json:"status"`
	Genres               []string  `json:"genres"`
	TagNames             []string  `json:"tagNames"`
	Notes                *string   `json:"notes,omitempty"`
	AddedAt              time.Time `json:"addedAt"`
}

type shareListData struct {
	List  userListSummary `json:"list"`
	Items []listAnimeItem `json:"items"`
}

type listAnalysisMeta struct {
	OwnerUserID string
	Name        string
	IsPublic    bool
	ItemCount   int
	UpdatedAt   *time.Time
}

type refreshJobState struct {
	Status      string
	Error       string
	CompletedAt *time.Time
}

// ---------- GET /api/user/lists ----------

func (h *Handler) GetLists(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	showAdult := httputil.QueryBool(r, "includeAdult")

	rows, err := h.pg.Query(r.Context(), `
		SELECT
			ul.id, ul.name, ul.description, ul.is_public, ul.share_token,
			ul.list_type, ul.created_at, ul.updated_at,
			COUNT(uli.id) FILTER (WHERE $2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			))::integer as item_count,
			ARRAY_AGG(a.anilist_id) FILTER (WHERE a.anilist_id IS NOT NULL AND ($2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			))) as items
		FROM user_lists ul
		LEFT JOIN user_list_items uli ON ul.id = uli.list_id
		LEFT JOIN anime a ON uli.anime_id = a.id
		WHERE ul.user_id = $1
		GROUP BY ul.id
		ORDER BY ul.created_at DESC`,
		userID, showAdult)
	if err != nil {
		logger.Error("get lists failed", "user_id", userID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch lists")
		return
	}
	defer rows.Close()

	data := make([]userListSummary, 0)
	for rows.Next() {
		var (
			id         int
			name       string
			desc       *string
			isPublic   bool
			shareToken *string
			listType   string
			createdAt  time.Time
			updatedAt  time.Time
			itemCount  int
			items      []int
		)
		if err := rows.Scan(&id, &name, &desc, &isPublic, &shareToken,
			&listType, &createdAt, &updatedAt, &itemCount, &items); err != nil {
			logger.Warn("list row scan failed", "user_id", userID, "error", err)
			continue
		}
		if items == nil {
			items = []int{}
		}
		data = append(data, userListSummary{
			ID:          id,
			Name:        name,
			Description: desc,
			IsPublic:    isPublic,
			ShareToken:  shareToken,
			ListType:    listType,
			CreatedAt:   createdAt,
			UpdatedAt:   updatedAt,
			ItemCount:   itemCount,
			Items:       items,
		})
	}

	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

// ---------- POST /api/user/lists ----------

func (h *Handler) CreateList(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	var body struct {
		Name        string  `json:"name"`
		Description *string `json:"description"`
		IsPublic    bool    `json:"isPublic"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		httputil.Error(w, http.StatusBadRequest, "name is required and must be a string")
		return
	}
	if len(body.Name) > 255 {
		httputil.Error(w, http.StatusBadRequest, "List name must be 255 characters or less")
		return
	}
	if body.Description != nil {
		trimmed := strings.TrimSpace(*body.Description)
		if len(trimmed) > 1000 {
			httputil.Error(w, http.StatusBadRequest, "Description must be 1000 characters or less")
			return
		}
		if trimmed == "" {
			body.Description = nil
		} else {
			body.Description = &trimmed
		}
	}

	var (
		id         int
		name       string
		desc       *string
		isPublic   bool
		shareToken *string
		createdAt  time.Time
		updatedAt  time.Time
	)

	err := h.pg.QueryRow(r.Context(),
		`INSERT INTO user_lists (user_id, name, description, is_public, share_token)
		 VALUES ($1, $2, $3, $4, gen_random_uuid()::text)
		 RETURNING id, name, description, is_public, share_token, created_at, updated_at`,
		userID, body.Name, body.Description, body.IsPublic,
	).Scan(&id, &name, &desc, &isPublic, &shareToken, &createdAt, &updatedAt)

	if err != nil {
		if isUniqueViolation(err) {
			httputil.Error(w, http.StatusBadRequest, "You already have a list with this name")
			return
		}
		logger.Error("create list failed", "user_id", userID, "list_name", body.Name, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to create list")
		return
	}

	// Audit log (non-blocking).
	go h.auditLog(userID, "list.create", "list", strconv.Itoa(id), map[string]any{
		"name": name, "isPublic": isPublic,
	})

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": userListSummary{
			ID:          id,
			Name:        name,
			Description: desc,
			IsPublic:    isPublic,
			ShareToken:  shareToken,
			CreatedAt:   createdAt,
			UpdatedAt:   updatedAt,
			ItemCount:   0,
			Items:       []int{},
		},
	})
}

// ---------- PATCH /api/user/lists/{id} ----------

func (h *Handler) UpdateList(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}

	var body struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		IsPublic    *bool   `json:"isPublic"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	// Validate.
	if body.Name != nil {
		trimmed := strings.TrimSpace(*body.Name)
		if len(trimmed) > 255 {
			httputil.Error(w, http.StatusBadRequest, "name must be a string with max 255 characters")
			return
		}
		body.Name = &trimmed
	}
	if body.Description != nil {
		trimmed := strings.TrimSpace(*body.Description)
		if len(trimmed) > 1000 {
			httputil.Error(w, http.StatusBadRequest, "description must be 1000 characters or less")
			return
		}
		if trimmed == "" {
			body.Description = nil
		} else {
			body.Description = &trimmed
		}
	}

	ctx := r.Context()

	// Verify ownership.
	var currentName string
	var currentPublic bool
	err = h.pg.QueryRow(ctx,
		`SELECT name, COALESCE(is_public, false) FROM user_lists WHERE id = $1 AND user_id = $2`,
		listID, userID,
	).Scan(&currentName, &currentPublic)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "List not found or access denied")
		return
	}
	if err != nil {
		logger.Error("update list ownership check failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to update list")
		return
	}

	// Build dynamic update.
	updates := []string{}
	values := []any{userID, listID}
	paramN := 2

	if body.Name != nil {
		paramN++
		updates = append(updates, fmt.Sprintf("name = $%d", paramN))
		values = append(values, *body.Name)
	}
	if body.Description != nil {
		paramN++
		updates = append(updates, fmt.Sprintf("description = $%d", paramN))
		values = append(values, *body.Description)
	}
	if body.IsPublic != nil {
		paramN++
		updates = append(updates, fmt.Sprintf("is_public = $%d", paramN))
		values = append(values, *body.IsPublic)
		if *body.IsPublic {
			updates = append(updates, "share_token = COALESCE(share_token, gen_random_uuid()::text)")
		}
	}

	if len(updates) == 0 {
		httputil.Error(w, http.StatusBadRequest, "No fields to update")
		return
	}

	var (
		id         int
		name       string
		desc       *string
		isPublic   bool
		shareToken *string
		listType   string
		createdAt  time.Time
		updatedAt  time.Time
	)

	err = h.pg.QueryRow(ctx,
		fmt.Sprintf(`UPDATE user_lists SET %s WHERE user_id = $1 AND id = $2
		 RETURNING id, name, description, is_public, share_token, list_type, created_at, updated_at`,
			strings.Join(updates, ", ")),
		values...,
	).Scan(&id, &name, &desc, &isPublic, &shareToken, &listType, &createdAt, &updatedAt)

	if err != nil {
		if isUniqueViolation(err) {
			httputil.Error(w, http.StatusBadRequest, "You already have a list with this name")
			return
		}
		logger.Error("update list failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to update list")
		return
	}

	// Get item count and items.
	showAdult := httputil.QueryBool(r, "includeAdult")
	var itemCount int
	var items []int

	_ = h.pg.QueryRow(ctx,
		`SELECT
			COUNT(uli.id) FILTER (WHERE $2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			))::integer,
			ARRAY_AGG(a.anilist_id) FILTER (WHERE a.anilist_id IS NOT NULL AND ($2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			)))
		 FROM user_list_items uli
		 LEFT JOIN anime a ON uli.anime_id = a.id
		 WHERE uli.list_id = $1`,
		listID, showAdult,
	).Scan(&itemCount, &items)
	if items == nil {
		items = []int{}
	}

	// Audit log.
	go h.auditLog(userID, "list.update", "list", strconv.Itoa(listID), map[string]any{
		"name": currentName,
	})

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": userListSummary{
			ID:          id,
			Name:        name,
			Description: desc,
			IsPublic:    isPublic,
			ShareToken:  shareToken,
			ListType:    listType,
			CreatedAt:   createdAt,
			UpdatedAt:   updatedAt,
			ItemCount:   itemCount,
			Items:       items,
		},
	})
}

// ---------- DELETE /api/user/lists/{id} ----------

func (h *Handler) DeleteList(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}

	ctx := r.Context()

	// Verify list exists.
	var listName string
	err = h.pg.QueryRow(ctx,
		`SELECT name FROM user_lists WHERE id = $1`, listID,
	).Scan(&listName)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "List not found")
		return
	}
	if err != nil {
		logger.Error("delete list lookup failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to delete list")
		return
	}

	tx, err := h.pg.Begin(ctx)
	if err != nil {
		logger.Error("delete list begin tx failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to delete list")
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Delete only if owned.
	var deletedID int
	err = tx.QueryRow(ctx,
		`DELETE FROM user_lists WHERE user_id = $1 AND id = $2 RETURNING id`,
		userID, listID,
	).Scan(&deletedID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusForbidden, "You don't have permission to delete this list")
		return
	}
	if err != nil {
		logger.Error("delete list failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to delete list")
		return
	}

	_, _ = tx.Exec(ctx, `DELETE FROM user_taste_profiles WHERE user_id = $1::uuid AND list_id = $2`, userID, listID)
	_, _ = tx.Exec(ctx, `DELETE FROM user_anime_predictions WHERE user_id = $1::uuid AND list_id = $2`, userID, listID)
	_, _ = tx.Exec(ctx, `DELETE FROM user_refresh_job WHERE user_id = $1::uuid AND list_id = $2`, userID, listID)

	if err := tx.Commit(ctx); err != nil {
		logger.Error("delete list commit failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to delete list")
		return
	}

	go h.auditLog(userID, "list.delete", "list", strconv.Itoa(listID), map[string]any{
		"name": listName,
	})

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "List deleted successfully",
	})
}

// ---------- GET /api/user/lists/{id}/items ----------

func (h *Handler) GetListItems(w http.ResponseWriter, r *http.Request) {
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}

	ctx := r.Context()
	showAdult := httputil.QueryBool(r, "includeAdult")

	// Check list exists and access.
	var listUserID string
	var isPublic bool
	err = h.pg.QueryRow(ctx,
		`SELECT user_id, COALESCE(is_public, false) FROM user_lists WHERE id = $1`, listID,
	).Scan(&listUserID, &isPublic)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "List not found")
		return
	}
	if err != nil {
		logger.Error("get list items access check failed", "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch list items")
		return
	}

	authUserID := middleware.GetUserID(ctx)
	isOwner := authUserID != "" && listUserID == authUserID
	if !isPublic && !isOwner {
		httputil.Error(w, http.StatusForbidden, "Access denied. This list is private.")
		return
	}

	items := h.fetchListItems(ctx, listID, showAdult)
	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": items})
}

// ---------- POST /api/user/lists/{id}/items ----------

func (h *Handler) AddListItem(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}

	var body struct {
		AnimeID *int    `json:"animeId"`
		Notes   *string `json:"notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if body.AnimeID == nil {
		httputil.Error(w, http.StatusBadRequest, "animeId is required")
		return
	}
	if body.Notes != nil && len(*body.Notes) > 1000 {
		httputil.Error(w, http.StatusBadRequest, "Notes must be 1000 characters or less")
		return
	}

	ctx := r.Context()

	// Verify ownership.
	var (
		listCheck int
		listType  string
	)
	err = h.pg.QueryRow(ctx,
		`SELECT id, list_type FROM user_lists WHERE id = $1 AND user_id = $2`,
		listID, userID,
	).Scan(&listCheck, &listType)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "List not found or you don't have permission to modify it")
		return
	}
	if err != nil {
		logger.Error("add list item ownership check failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to add to list")
		return
	}

	// Get internal anime ID.
	var internalID int
	err = h.pg.QueryRow(ctx,
		`SELECT id FROM anime WHERE anilist_id = $1`, *body.AnimeID,
	).Scan(&internalID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		logger.Error("add list item anime lookup failed", "user_id", userID, "list_id", listID, "anime_id", *body.AnimeID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to add to list")
		return
	}

	var notes *string
	if body.Notes != nil {
		trimmed := strings.TrimSpace(*body.Notes)
		if trimmed != "" {
			notes = &trimmed
		}
	}

	// Insert/upsert.
	_, err = h.pg.Exec(ctx,
		`INSERT INTO user_list_items (list_id, anime_id, notes)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (list_id, anime_id) DO UPDATE SET notes = EXCLUDED.notes`,
		listID, internalID, notes)
	if err != nil {
		logger.Error("add list item upsert failed", "user_id", userID, "list_id", listID, "anime_id", *body.AnimeID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to add to list")
		return
	}

	// Touch updated_at.
	_, _ = h.pg.Exec(ctx,
		`UPDATE user_lists SET updated_at = CURRENT_TIMESTAMP WHERE id = $1`, listID)

	// Invalidate cache.
	go h.invalidateCache(listID)

	if listType == "favorites" {
		if err := user.EnqueueImmediateRefreshes(ctx, h.pg, userID); err != nil {
			logger.Error("enqueue refresh after favorites add failed", "user_id", userID, "list_id", listID, "error", err)
		}
	} else {
		if err := user.EnqueueListRefreshes(ctx, h.pg, userID, listID); err != nil {
			logger.Error("enqueue refresh after list add failed", "user_id", userID, "list_id", listID, "error", err)
		}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Added to list successfully",
	})
}

// ---------- DELETE /api/user/lists/{id}/items ----------

func (h *Handler) RemoveListItem(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}

	var body struct {
		AnimeID *int `json:"animeId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if body.AnimeID == nil {
		httputil.Error(w, http.StatusBadRequest, "animeId is required")
		return
	}

	ctx := r.Context()

	// Verify ownership.
	var (
		listCheck int
		listType  string
	)
	err = h.pg.QueryRow(ctx,
		`SELECT id, list_type FROM user_lists WHERE id = $1 AND user_id = $2`,
		listID, userID,
	).Scan(&listCheck, &listType)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "List not found or you don't have permission to modify it")
		return
	}
	if err != nil {
		logger.Error("remove list item ownership check failed", "user_id", userID, "list_id", listID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to remove from list")
		return
	}

	// Get internal anime ID.
	var internalID int
	err = h.pg.QueryRow(ctx,
		`SELECT id FROM anime WHERE anilist_id = $1`, *body.AnimeID,
	).Scan(&internalID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		logger.Error("remove list item anime lookup failed", "user_id", userID, "list_id", listID, "anime_id", *body.AnimeID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to remove from list")
		return
	}

	_, err = h.pg.Exec(ctx,
		`DELETE FROM user_list_items WHERE list_id = $1 AND anime_id = $2`,
		listID, internalID)
	if err != nil {
		logger.Error("remove list item delete failed", "user_id", userID, "list_id", listID, "anime_id", *body.AnimeID, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to remove from list")
		return
	}

	// Touch updated_at.
	_, _ = h.pg.Exec(ctx,
		`UPDATE user_lists SET updated_at = CURRENT_TIMESTAMP WHERE id = $1`, listID)

	// Invalidate cache.
	go h.invalidateCache(listID)

	if listType == "favorites" {
		if err := user.EnqueueImmediateRefreshes(ctx, h.pg, userID); err != nil {
			logger.Error("enqueue refresh after favorites remove failed", "user_id", userID, "list_id", listID, "error", err)
		}
	} else {
		if err := user.EnqueueListRefreshes(ctx, h.pg, userID, listID); err != nil {
			logger.Error("enqueue refresh after list remove failed", "user_id", userID, "list_id", listID, "error", err)
		}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Removed from list successfully",
	})
}

// ---------- GET /api/lists/public ----------

func (h *Handler) PublicLists(w http.ResponseWriter, r *http.Request) {
	clientIP := middleware.ClientIP(r)
	if !h.limiter.Allow("public-lists:"+clientIP, 100, time.Minute) {
		httputil.Error(w, http.StatusTooManyRequests, "Too many requests")
		return
	}

	limit := min(httputil.QueryInt(r, "limit", 50), 500)
	search := httputil.QueryString(r, "search", "")
	showAdult := httputil.QueryBool(r, "includeAdult")

	if len(search) > 100 {
		httputil.Error(w, http.StatusBadRequest, "Search query too long (max 100 characters)")
		return
	}

	params := []any{showAdult}
	query := `
		SELECT
			ul.id, ul.name, ul.description, ul.share_token, ul.created_at,
			COUNT(uli.id)::integer as item_count,
			ARRAY_AGG(a.cover_image_large ORDER BY uli.added_at DESC)
				FILTER (WHERE a.cover_image_large IS NOT NULL AND ($1 = true OR (
					a.is_adult = false
					AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
				))) as previews
		FROM user_lists ul
		LEFT JOIN user_list_items uli ON ul.id = uli.list_id
		LEFT JOIN anime a ON uli.anime_id = a.id
		WHERE ul.is_public = true AND ul.list_type != 'favorites'`

	if search != "" {
		params = append(params, "%"+search+"%")
		query += fmt.Sprintf(` AND (ul.name ILIKE $%d OR ul.description ILIKE $%d)`, len(params), len(params))
	}

	params = append(params, limit)
	query += fmt.Sprintf(`
		GROUP BY ul.id
		ORDER BY ul.created_at DESC
		LIMIT $%d`, len(params))

	rows, err := h.pg.Query(r.Context(), query, params...)
	if err != nil {
		logger.Error("public lists query failed", "search", search, "limit", limit, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch public lists")
		return
	}
	defer rows.Close()

	data := make([]publicListSummary, 0)
	for rows.Next() {
		var (
			id         int
			name       string
			desc       *string
			shareToken *string
			createdAt  time.Time
			itemCount  int
			previews   []string
		)
		if err := rows.Scan(&id, &name, &desc, &shareToken, &createdAt, &itemCount, &previews); err != nil {
			logger.Warn("public list row scan failed", "error", err)
			continue
		}
		if previews == nil {
			previews = []string{}
		}
		if len(previews) > 4 {
			previews = previews[:4]
		}
		data = append(data, publicListSummary{
			ID:          id,
			Name:        name,
			Description: desc,
			ShareToken:  shareToken,
			CreatedAt:   createdAt,
			ItemCount:   itemCount,
			Previews:    previews,
		})
	}

	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

// ---------- GET /api/lists/share/{token} ----------

var uuidRegex = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (h *Handler) ShareToken(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	if token == "" {
		httputil.Error(w, http.StatusBadRequest, "Share token is required")
		return
	}

	if !uuidRegex.MatchString(strings.ToLower(token)) {
		httputil.Error(w, http.StatusBadRequest, "Invalid share token format")
		return
	}

	clientIP := middleware.ClientIP(r)
	if !h.limiter.Allow("share-token:"+clientIP, 60, time.Minute) {
		httputil.Error(w, http.StatusTooManyRequests, "Too many requests")
		return
	}

	ctx := r.Context()
	showAdult := httputil.QueryBool(r, "includeAdult")

	// Get list.
	var (
		listID     int
		name       string
		desc       *string
		shareToken string
		listType   string
		createdAt  time.Time
		listUserID string
	)

	err := h.pg.QueryRow(ctx,
		`SELECT id, name, description, share_token, list_type, created_at, user_id
		 FROM user_lists WHERE share_token = $1 AND is_public = true`,
		token,
	).Scan(&listID, &name, &desc, &shareToken, &listType, &createdAt, &listUserID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "List not found or is not public")
		return
	}
	if err != nil {
		logger.Error("share token lookup failed", "share_token", token, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch list")
		return
	}

	items := h.fetchShareItems(ctx, listID, showAdult)

	// Audit log (non-blocking).
	go h.auditLog(listUserID, "list.share_access", "list", strconv.Itoa(listID), map[string]any{
		"listName":    name,
		"accessedVia": "share_token",
		"itemCount":   len(items),
	})

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": shareListData{
			List: userListSummary{
				ID:          listID,
				Name:        name,
				Description: desc,
				ShareToken:  &shareToken,
				ListType:    listType,
				CreatedAt:   createdAt,
				ItemCount:   len(items),
			},
			Items: items,
		},
	})
}

// ======================== helpers ========================

func (h *Handler) fetchListItems(ctx context.Context, listID int, showAdult bool) []listAnimeItem {
	rows, err := h.pg.Query(ctx, `
		SELECT
			a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title,
			a.description, a.cover_image, a.cover_image_extra_large,
			a.cover_image_large, a.cover_image_medium, a.banner_image,
			a.episodes, a.season, a.season_year,
			a.average_score::integer, a.popularity, a.format, a.status,
			COALESCE(a.genre_names, ARRAY[]::text[]), COALESCE(a.tag_names, ARRAY[]::text[]),
			uli.notes, uli.added_at
		FROM user_list_items uli
		JOIN anime a ON uli.anime_id = a.id
		WHERE uli.list_id = $1
			AND ($2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			))
		ORDER BY uli.added_at DESC`,
		listID, showAdult)
	if err != nil {
		logger.Error("fetch list items query failed", "list_id", listID, "error", err)
		return []listAnimeItem{}
	}
	defer rows.Close()

	return scanAnimeItems(rows, true)
}

func (h *Handler) fetchShareItems(ctx context.Context, listID int, showAdult bool) []listAnimeItem {
	rows, err := h.pg.Query(ctx, `
		SELECT
			a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title,
			a.description, a.cover_image, a.cover_image_extra_large,
			a.cover_image_large, a.cover_image_medium,
			a.episodes, a.season, a.season_year,
			a.average_score::integer, a.popularity, a.format, a.status,
			COALESCE(a.genre_names, ARRAY[]::text[]), COALESCE(a.tag_names, ARRAY[]::text[]),
			uli.added_at
		FROM user_list_items uli
		JOIN anime a ON uli.anime_id = a.id
		WHERE uli.list_id = $1
			AND ($2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			))
		ORDER BY uli.added_at DESC`,
		listID, showAdult)
	if err != nil {
		logger.Error("fetch share items query failed", "list_id", listID, "error", err)
		return []listAnimeItem{}
	}
	defer rows.Close()

	return scanAnimeItems(rows, false)
}

func scanAnimeItems(rows pgx.Rows, includeNotes bool) []listAnimeItem {
	items := make([]listAnimeItem, 0)
	for rows.Next() {
		var (
			anilistID                                            int
			title                                                string
			description                                          *string
			coverImage, coverImageXL, coverImageLg, coverImageMd *string
			episodes                                             *int
			season                                               *string
			seasonYear                                           *int
			averageScore, popularity                             *int
			format, status                                       *string
			genres, tagNames                                     []string
			addedAt                                              time.Time
		)

		if includeNotes {
			var bannerImage *string
			var notes *string
			if err := rows.Scan(
				&anilistID, &title, &description, &coverImage, &coverImageXL,
				&coverImageLg, &coverImageMd, &bannerImage,
				&episodes, &season, &seasonYear,
				&averageScore, &popularity, &format, &status,
				&genres, &tagNames,
				&notes, &addedAt,
			); err != nil {
				logger.Warn("list anime row scan failed", "include_notes", includeNotes, "error", err)
				continue
			}
			items = append(items, listAnimeItem{
				ID:                   anilistID,
				AnilistID:            anilistID,
				Title:                title,
				Description:          description,
				CoverImage:           coverImage,
				CoverImageExtraLarge: coverImageXL,
				CoverImageLarge:      coverImageLg,
				CoverImageMedium:     coverImageMd,
				BannerImage:          bannerImage,
				Episodes:             episodes,
				Season:               season,
				SeasonYear:           seasonYear,
				AverageScore:         averageScore,
				Popularity:           popularity,
				Format:               format,
				Status:               status,
				Genres:               genres,
				TagNames:             tagNames,
				Notes:                notes,
				AddedAt:              addedAt,
			})
		} else {
			if err := rows.Scan(
				&anilistID, &title, &description, &coverImage, &coverImageXL,
				&coverImageLg, &coverImageMd,
				&episodes, &season, &seasonYear,
				&averageScore, &popularity, &format, &status,
				&genres, &tagNames,
				&addedAt,
			); err != nil {
				logger.Warn("list anime row scan failed", "include_notes", includeNotes, "error", err)
				continue
			}
			items = append(items, listAnimeItem{
				ID:                   anilistID,
				AnilistID:            anilistID,
				Title:                title,
				Description:          description,
				CoverImage:           coverImage,
				CoverImageExtraLarge: coverImageXL,
				CoverImageLarge:      coverImageLg,
				CoverImageMedium:     coverImageMd,
				Episodes:             episodes,
				Season:               season,
				SeasonYear:           seasonYear,
				AverageScore:         averageScore,
				Popularity:           popularity,
				Format:               format,
				Status:               status,
				Genres:               genres,
				TagNames:             tagNames,
				AddedAt:              addedAt,
			})
		}
	}
	return items
}

func (h *Handler) invalidateCache(listID int) {
	ctx := context.Background()
	rows, err := h.pg.Query(ctx,
		`SELECT a.anilist_id FROM user_list_items uli JOIN anime a ON uli.anime_id = a.id WHERE uli.list_id = $1`,
		listID)
	if err != nil {
		return
	}
	defer rows.Close()

	var ids []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	user.InvalidateListCache(h.pg, ctx, ids)
}

func (h *Handler) getOwnedListAnalysisMeta(ctx context.Context, userID string, listID int) (*listAnalysisMeta, error) {
	var meta listAnalysisMeta
	err := h.pg.QueryRow(ctx, `
		SELECT user_id, name, COALESCE(is_public, false), updated_at,
			(SELECT COUNT(*) FROM user_list_items WHERE list_id = ul.id)::integer
		FROM user_lists ul
		WHERE ul.id = $1 AND ul.user_id = $2`,
		listID, userID,
	).Scan(&meta.OwnerUserID, &meta.Name, &meta.IsPublic, &meta.UpdatedAt, &meta.ItemCount)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

func (h *Handler) getPublicListAnalysisMeta(ctx context.Context, listID int) (*listAnalysisMeta, error) {
	var meta listAnalysisMeta
	err := h.pg.QueryRow(ctx, `
		SELECT user_id, name, COALESCE(is_public, false), updated_at,
			(SELECT COUNT(*) FROM user_list_items WHERE list_id = ul.id)::integer
		FROM user_lists ul
		WHERE ul.id = $1 AND ul.is_public = true`,
		listID,
	).Scan(&meta.OwnerUserID, &meta.Name, &meta.IsPublic, &meta.UpdatedAt, &meta.ItemCount)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

func (h *Handler) getListRefreshState(ctx context.Context, ownerUserID string, listID int, jobType string) (refreshJobState, error) {
	var state refreshJobState
	scopeKey := fmt.Sprintf("list:%d", listID)
	err := h.pg.QueryRow(ctx, `
		SELECT status, COALESCE(error, ''), completed_at
		FROM user_refresh_job
		WHERE job_type = $1 AND user_id = $2::uuid AND scope_key = $3`,
		jobType, ownerUserID, scopeKey,
	).Scan(&state.Status, &state.Error, &state.CompletedAt)
	if err == pgx.ErrNoRows {
		return refreshJobState{}, nil
	}
	if err != nil {
		return refreshJobState{}, err
	}
	return state, nil
}

func (h *Handler) writeListTasteProfileResponse(w http.ResponseWriter, r *http.Request, meta *listAnalysisMeta, listID int) {
	ctx := r.Context()
	needsRefresh := false
	hasExistingProfile := false

	var (
		tasteSummary    *string
		totalFavorites  int
		preferredGenres []string
		preferredTags   []string
		preferredEra    *string
		hiddenPatterns  json.RawMessage
		genreVector     json.RawMessage
		tagVector       json.RawMessage
		lastComputed    *time.Time
		staffIDs        []int
		studioIDs       []int
	)

	err := h.pg.QueryRow(ctx,
		`SELECT taste_summary, total_favorites, preferred_genre_names, preferred_tag_names,
				preferred_era, hidden_patterns, genre_vector, tag_vector,
				last_computed, preferred_staff_ids, preferred_studio_ids
		 FROM user_taste_profiles
		 WHERE user_id = $1::uuid AND list_id = $2`,
		meta.OwnerUserID, listID,
	).Scan(&tasteSummary, &totalFavorites, &preferredGenres, &preferredTags,
		&preferredEra, &hiddenPatterns, &genreVector, &tagVector,
		&lastComputed, &staffIDs, &studioIDs)
	if err != nil && err != pgx.ErrNoRows {
		httputil.DBError(w, err, "fetch list taste profile")
		return
	}
	if err == pgx.ErrNoRows {
		needsRefresh = meta.ItemCount >= 3
	} else if meta.UpdatedAt != nil && lastComputed != nil && meta.UpdatedAt.After(*lastComputed) {
		needsRefresh = true
		hasExistingProfile = true
	} else {
		hasExistingProfile = tasteSummary != nil
	}

	refreshState, err := h.getListRefreshState(ctx, meta.OwnerUserID, listID, "taste_profile")
	if err != nil {
		httputil.DBError(w, err, "fetch list taste profile state")
		return
	}

	// Self-heal: kick a refresh if data is missing/stale and no worker is on it.
	// enqueueRefreshJob dedups internally (skips if pending/running, or recently failed).
	if needsRefresh && refreshState.Status != "pending" && refreshState.Status != "running" {
		if err := user.EnqueueRefreshJob(ctx, h.pg, "taste_profile", meta.OwnerUserID, &listID, false); err == nil {
			refreshState.Status = "pending"
		}
	}

	status := "ready"
	isRefreshing := false
	message := ""
	if needsRefresh {
		if refreshState.Status == "failed" {
			status = "failed"
			if refreshState.Error != "" {
				message = "Unable to refresh this list taste profile right now."
			}
		} else if hasExistingProfile {
			status = "stale"
			isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
			if isRefreshing {
				message = "Refreshing this list taste profile in the background."
			} else {
				message = "This list taste profile is out of date."
			}
		} else {
			status = "pending"
			isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
			if isRefreshing {
				message = "Building this list taste profile in the background."
			}
		}
	}

	if tasteSummary == nil {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"exists":         false,
			"status":         status,
			"isRefreshing":   isRefreshing,
			"message":        message,
			"favoritesCount": meta.ItemCount,
		})
		return
	}

	var staffDetails []map[string]any
	if len(staffIDs) > 0 {
		rows, err := h.pg.Query(ctx, `SELECT id, staff_id, name_en, image_medium, primary_occupations FROM staff WHERE id = ANY($1) LIMIT 10`, staffIDs)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id, anilistID int
				var nameEn, imageMedium *string
				var occupations []string
				if rows.Scan(&id, &anilistID, &nameEn, &imageMedium, &occupations) == nil {
					staffDetails = append(staffDetails, map[string]any{
						"id": id, "anilist_id": anilistID, "name_en": nameEn, "image_medium": imageMedium, "primary_occupations": occupations,
					})
				}
			}
		}
	}

	var studioDetails []map[string]any
	if len(studioIDs) > 0 {
		rows, err := h.pg.Query(ctx, `SELECT id, name FROM studio WHERE id = ANY($1) LIMIT 10`, studioIDs)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int
				var name string
				if rows.Scan(&id, &name) == nil {
					studioDetails = append(studioDetails, map[string]any{"id": id, "name": name})
				}
			}
		}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"exists":         true,
		"status":         status,
		"isRefreshing":   isRefreshing,
		"message":        message,
		"favoritesCount": meta.ItemCount,
		"profile": map[string]any{
			"tasteSummary":    tasteSummary,
			"totalFavorites":  totalFavorites,
			"preferredGenres": preferredGenres,
			"preferredTags":   preferredTags,
			"preferredEra":    preferredEra,
			"hiddenPatterns":  hiddenPatterns,
			"topStaff":        staffDetails,
			"topStudios":      studioDetails,
			"genreVector":     genreVector,
			"tagVector":       tagVector,
			"lastComputed":    lastComputed,
		},
	})
}

func (h *Handler) writeListRecommendationsResponse(w http.ResponseWriter, r *http.Request, meta *listAnalysisMeta, listID int) {
	ctx := r.Context()
	var computedAt *time.Time
	err := h.pg.QueryRow(ctx,
		`SELECT computed_at FROM user_anime_predictions
		 WHERE user_id = $1::uuid AND list_id = $2
			ORDER BY computed_at DESC, anime_id ASC LIMIT 1`,
		meta.OwnerUserID, listID,
	).Scan(&computedAt)
	if err != nil && err != pgx.ErrNoRows {
		httputil.DBError(w, err, "fetch list recommendations")
		return
	}

	needsRefresh := err == pgx.ErrNoRows || (meta.UpdatedAt != nil && computedAt != nil && meta.UpdatedAt.After(*computedAt))

	refreshState, err := h.getListRefreshState(ctx, meta.OwnerUserID, listID, "recommendations")
	if err != nil {
		httputil.DBError(w, err, "fetch list recommendation state")
		return
	}

	// Self-heal: kick a refresh if data is missing/stale and no worker is on it.
	if needsRefresh && refreshState.Status != "pending" && refreshState.Status != "running" {
		if err := user.EnqueueRefreshJob(ctx, h.pg, "recommendations", meta.OwnerUserID, &listID, false); err == nil {
			refreshState.Status = "pending"
		}
	}

	status := "ready"
	isRefreshing := false
	message := ""
	hasExisting := computedAt != nil
	switch {
	case needsRefresh && hasExisting:
		status = "stale"
		isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
		if isRefreshing {
			message = "Refreshing recommendations for this list in the background."
		} else {
			message = "Recommendations for this list are out of date."
		}
	case needsRefresh:
		if refreshState.Status == "failed" {
			status = "failed"
			message = "Unable to refresh recommendations for this list right now."
		} else {
			status = "pending"
			isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
			if isRefreshing {
				message = "Building recommendations for this list in the background."
			}
		}
	}

	// Cap same-franchise entries at 3 by sinking overflow to the back (preserves
	// total result count when the candidate pool is large enough).
	rows, err := h.pg.Query(ctx, `
		SELECT
			anilist_id, title, description, cover_image, cover_image_extra_large,
			cover_image_large, cover_image_medium,
			banner_image, episodes, season, season_year,
			average_score, popularity, format, status
		FROM (
			SELECT
				a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title,
				a.description, a.cover_image, a.cover_image_extra_large,
				a.cover_image_large, a.cover_image_medium,
				a.banner_image, a.episodes, a.season, a.season_year,
				a.average_score::integer AS average_score, a.popularity, a.format, a.status,
				a.franchise_id,
				ROW_NUMBER() OVER (PARTITION BY a.franchise_id ORDER BY uap.match_score DESC, uap.anime_id ASC) AS franchise_rn,
				uap.match_score, uap.anime_id
			FROM user_anime_predictions uap
			JOIN anime a ON uap.anime_id = a.id
			WHERE uap.user_id = $1::uuid AND uap.list_id = $2
		) t
		ORDER BY
			CASE WHEN franchise_id IS NULL OR franchise_rn <= 3 THEN 0 ELSE 1 END ASC,
			match_score DESC, anime_id ASC
		LIMIT 20`,
		meta.OwnerUserID, listID)
	if err != nil {
		httputil.DBError(w, err, "fetch list recommendations")
		return
	}
	defer rows.Close()

	data := make([]map[string]any, 0)
	for rows.Next() {
		var (
			anilistID                                          int
			title                                              string
			description                                        *string
			coverImage, coverXL, coverLg, coverMd, bannerImage *string
			episodes                                           *int
			season                                             *string
			seasonYear                                         *int
			averageScore, popularity                           *int
			format, statusVal                                  *string
		)
		if rows.Scan(&anilistID, &title, &description, &coverImage, &coverXL, &coverLg, &coverMd, &bannerImage, &episodes, &season, &seasonYear, &averageScore, &popularity, &format, &statusVal) == nil {
			data = append(data, map[string]any{
				"id": anilistID, "anilistId": anilistID, "title": title, "description": description,
				"coverImage": coverImage, "coverImage_extraLarge": coverXL, "coverImage_large": coverLg, "coverImage_medium": coverMd,
				"bannerImage": bannerImage, "episodes": episodes, "season": season, "seasonYear": seasonYear,
				"averageScore": averageScore, "popularity": popularity, "format": format, "status": statusVal,
			})
		}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":        true,
		"status":         status,
		"isRefreshing":   isRefreshing,
		"message":        message,
		"favoritesCount": meta.ItemCount,
		"data":           data,
		"total":          len(data),
	})
}

func (h *Handler) GetListTasteProfile(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}
	meta, err := h.getOwnedListAnalysisMeta(r.Context(), userID, listID)
	if err != nil {
		httputil.DBError(w, err, "fetch list")
		return
	}
	if meta == nil {
		httputil.Error(w, http.StatusNotFound, "List not found")
		return
	}
	h.writeListTasteProfileResponse(w, r, meta, listID)
}

func (h *Handler) GetListRecommendations(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}
	meta, err := h.getOwnedListAnalysisMeta(r.Context(), userID, listID)
	if err != nil {
		httputil.DBError(w, err, "fetch list")
		return
	}
	if meta == nil {
		httputil.Error(w, http.StatusNotFound, "List not found")
		return
	}
	h.writeListRecommendationsResponse(w, r, meta, listID)
}

func (h *Handler) GetPublicListTasteProfile(w http.ResponseWriter, r *http.Request) {
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}
	meta, err := h.getPublicListAnalysisMeta(r.Context(), listID)
	if err != nil {
		httputil.DBError(w, err, "fetch public list")
		return
	}
	if meta == nil {
		httputil.Error(w, http.StatusNotFound, "List not found")
		return
	}
	h.writeListTasteProfileResponse(w, r, meta, listID)
}

func (h *Handler) GetPublicListRecommendations(w http.ResponseWriter, r *http.Request) {
	listID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid list ID")
		return
	}
	meta, err := h.getPublicListAnalysisMeta(r.Context(), listID)
	if err != nil {
		httputil.DBError(w, err, "fetch public list")
		return
	}
	if meta == nil {
		httputil.Error(w, http.StatusNotFound, "List not found")
		return
	}
	h.writeListRecommendationsResponse(w, r, meta, listID)
}

func (h *Handler) auditLog(userID, action, resourceType, resourceID string, metadata map[string]any) {
	ctx := context.Background()
	metaJSON, _ := json.Marshal(metadata)
	_, err := h.pg.Exec(ctx,
		`INSERT INTO audit_logs (user_id, action, resource_type, resource_id, metadata)
		 VALUES ($1, $2, $3, $4, $5::jsonb)`,
		userID, action, resourceType, resourceID, string(metaJSON))
	if err != nil {
		logger.Error("audit log insert failed", "user_id", userID, "action", action, "resource_type", resourceType, "resource_id", resourceID, "error", err)
	}
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "23505")
}
