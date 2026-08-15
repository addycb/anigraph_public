package user

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/cfcache"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/personalize"
	"anigraph/backend/internal/reranker"
)

var logger = logging.Component("user_api")

type Handler struct {
	pg          *pgxpool.Pool
	cf          *cfcache.Cache
	reranker    *reranker.Service
	personalize *personalize.Service
	limiter     *middleware.RateLimiter
	workerOnce  sync.Once
	jobNotify   chan struct{}
	subs        *jobSubscribers
}

func NewHandler(pg *pgxpool.Pool, cf *cfcache.Cache, rr *reranker.Service, pers *personalize.Service) *Handler {
	return &Handler{
		pg:          pg,
		cf:          cf,
		reranker:    rr,
		personalize: pers,
		limiter:     middleware.NewRateLimiter(),
		jobNotify:   make(chan struct{}, 1),
		subs:        newJobSubscribers(),
	}
}

type refreshJobState struct {
	Status      string
	Error       string
	RequestedAt *time.Time
	StartedAt   *time.Time
	CompletedAt *time.Time
	Generation  int64
}

type favoriteAnimeItem struct {
	ID                   int       `json:"id"`
	AnilistID            int       `json:"anilistId"`
	Title                string    `json:"title"`
	Description          *string   `json:"description"`
	CoverImage           *string   `json:"coverImage"`
	CoverImageExtraLarge *string   `json:"coverImage_extraLarge"`
	CoverImageLarge      *string   `json:"coverImage_large"`
	CoverImageMedium     *string   `json:"coverImage_medium"`
	BannerImage          *string   `json:"bannerImage"`
	Episodes             *int      `json:"episodes"`
	Season               *string   `json:"season"`
	SeasonYear           *int      `json:"seasonYear"`
	AverageScore         *int      `json:"averageScore"`
	Popularity           *int      `json:"popularity"`
	Format               *string   `json:"format"`
	Status               *string   `json:"status"`
	Notes                *string   `json:"notes"`
	AddedAt              time.Time `json:"addedAt"`
	FavoritedAt          time.Time `json:"favoritedAt"`
}

type favoritesResponse struct {
	Success bool                `json:"success"`
	Data    []favoriteAnimeItem `json:"data"`
	Total   int                 `json:"total"`
}

type tasteProfileStaffItem struct {
	ID                 int      `json:"id"`
	AnilistID          int      `json:"anilist_id"`
	NameEn             *string  `json:"name_en"`
	ImageMedium        *string  `json:"image_medium"`
	PrimaryOccupations []string `json:"primary_occupations"`
}

type tasteProfileStudioItem struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type tasteProfileFavoriteItem struct {
	CreatedAt        time.Time `json:"created_at"`
	AnilistID        int       `json:"anilist_id"`
	Title            string    `json:"title"`
	CoverImageMedium *string   `json:"cover_image_medium"`
	AverageScore     *int      `json:"average_score"`
}

type tasteProfileData struct {
	TasteSummary    *string         `json:"tasteSummary"`
	TotalFavorites  int             `json:"totalFavorites"`
	PreferredGenres []string        `json:"preferredGenres"`
	PreferredTags   []string        `json:"preferredTags"`
	PreferredEra    *string         `json:"preferredEra"`
	HiddenPatterns  json.RawMessage `json:"hiddenPatterns"`
	TopStaff        any             `json:"topStaff"`
	TopStudios      any             `json:"topStudios"`
	GenreVector     json.RawMessage `json:"genreVector"`
	TagVector       json.RawMessage `json:"tagVector"`
	LastComputed    *time.Time      `json:"lastComputed"`
}

type tasteProfileResponse struct {
	Exists         bool                       `json:"exists"`
	Status         string                     `json:"status,omitempty"`
	IsRefreshing   bool                       `json:"isRefreshing,omitempty"`
	Message        string                     `json:"message,omitempty"`
	FavoritesCount int                        `json:"favoritesCount,omitempty"`
	Profile        *tasteProfileData          `json:"profile,omitempty"`
	Favorites      []tasteProfileFavoriteItem `json:"favorites,omitempty"`
}

type recommendationItem struct {
	ID                   int     `json:"id"`
	AnilistID            int     `json:"anilistId"`
	Title                string  `json:"title"`
	CoverImage           *string `json:"coverImage"`
	CoverImageExtraLarge *string `json:"coverImage_extraLarge"`
	CoverImageLarge      *string `json:"coverImage_large"`
	CoverImageMedium     *string `json:"coverImage_medium"`
	Episodes             *int    `json:"episodes"`
	Season               *string `json:"season"`
	SeasonYear           *int    `json:"seasonYear"`
	AverageScore         *int    `json:"averageScore"`
	Popularity           *int    `json:"popularity"`
	Format               *string `json:"format"`
	Status               *string `json:"status"`
	Description          *string `json:"description"`
	MatchScore           int     `json:"matchScore"`
}

type userRecommendationsResponse struct {
	Success          bool                 `json:"success"`
	NeedsComputation bool                 `json:"needsComputation,omitempty"`
	FavoritesCount   int                  `json:"favoritesCount"`
	Status           string               `json:"status,omitempty"`
	IsRefreshing     bool                 `json:"isRefreshing,omitempty"`
	Message          string               `json:"message,omitempty"`
	Data             []recommendationItem `json:"data"`
	Total            int                  `json:"total"`
}

func (h *Handler) StartBackgroundWorkers(ctx context.Context, workerCount int) {
	if h.pg == nil {
		return
	}
	if workerCount <= 0 {
		workerCount = 4
	}

	h.workerOnce.Do(func() {
		for i := 0; i < workerCount; i++ {
			go h.refreshWorker(ctx)
		}
	})
}

func (h *Handler) refreshWorker(ctx context.Context) {
	for {
		h.refreshWorkerLoop(ctx)

		select {
		case <-ctx.Done():
			return
		default:
			logger.Warn("refresh worker restarting after panic")
			time.Sleep(time.Second)
		}
	}
}

func (h *Handler) refreshWorkerLoop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("refresh worker panic", "panic", r)
		}
	}()

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		processed, err := h.processNextRefreshJob(ctx)
		if err != nil {
			logger.Error("refresh worker error", "error", err)
		}
		if processed {
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-h.jobNotify:
		case <-ticker.C:
		}
	}
}

func (h *Handler) processNextRefreshJob(ctx context.Context) (bool, error) {
	type claimedJob struct {
		JobType    string
		UserID     string
		ListID     *int
		ScopeKey   string
		Generation int64
	}

	var job claimedJob
	err := h.pg.QueryRow(ctx, `
		WITH next_job AS (
			SELECT job_type, user_id, list_id, scope_key, generation
			FROM user_refresh_job
			WHERE status = 'pending'
			ORDER BY requested_at ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE user_refresh_job urj
		SET status = 'running',
			started_at = CURRENT_TIMESTAMP,
			completed_at = NULL,
			error = NULL,
			attempts = urj.attempts + 1
		FROM next_job
		WHERE urj.job_type = next_job.job_type
		  AND urj.user_id = next_job.user_id
		  AND urj.scope_key = next_job.scope_key
		RETURNING urj.job_type, urj.user_id::text, urj.list_id, urj.scope_key, urj.generation`,
	).Scan(&job.JobType, &job.UserID, &job.ListID, &job.ScopeKey, &job.Generation)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	// Notify SSE subscribers that the job is now running.
	h.publishJobEvent(job.UserID, job.JobType, "running", job.ScopeKey, "")

	jobStart := time.Now()
	defer func() {
		logger.Info("refresh job timing",
			"job_type", job.JobType,
			"user_id", job.UserID,
			"list_id", job.ListID,
			"duration_ms", time.Since(jobStart).Milliseconds())
	}()

	var runErr error
	jobCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	switch job.JobType {
	case refreshJobTypeRecommendations:
		if job.ListID == nil {
			runErr = h.computeRecommendationsForUser(jobCtx, job.UserID)
		} else {
			runErr = h.computeRecommendationsForList(jobCtx, job.UserID, *job.ListID)
		}
	case refreshJobTypeTasteProfile:
		if job.ListID == nil {
			runErr = h.computeTasteProfileForUser(jobCtx, job.UserID)
		} else {
			runErr = h.computeTasteProfileForList(jobCtx, job.UserID, *job.ListID)
		}
	case refreshJobTypeCFFoldIn:
		// scope_key "link" means this was triggered by LinkAniList and should
		// chain a recommendations job after fold-in. Bulk re-fold-in jobs
		// (from import/reload) use empty scope_key and skip the chain.
		runErr = h.computeCFFoldIn(jobCtx, job.UserID, job.ScopeKey == "link")
	default:
		runErr = fmt.Errorf("unknown refresh job type: %s", job.JobType)
	}

	if runErr != nil {
		logger.Error("refresh job failed", "job_type", job.JobType, "user_id", job.UserID, "error", runErr)
		tag, updateErr := h.pg.Exec(ctx, `
			UPDATE user_refresh_job
			SET status = 'failed',
				completed_at = CURRENT_TIMESTAMP,
				error = $4
			WHERE job_type = $1
			  AND user_id = $2::uuid
			  AND scope_key = $3
			  AND generation = $5`,
			job.JobType, job.UserID, job.ScopeKey, runErr.Error(), job.Generation)
		if updateErr != nil {
			return true, updateErr
		}
		if tag.RowsAffected() == 0 {
			return true, nil
		}
		h.publishJobEvent(job.UserID, job.JobType, "failed", job.ScopeKey, runErr.Error())
		return true, nil
	}

	_, err = h.pg.Exec(ctx, `
		UPDATE user_refresh_job
		SET status = 'ready',
			completed_at = CURRENT_TIMESTAMP,
			error = NULL
		WHERE job_type = $1
		  AND user_id = $2::uuid
		  AND scope_key = $3
		  AND generation = $4`,
		job.JobType, job.UserID, job.ScopeKey, job.Generation)
	if err != nil {
		return true, err
	}

	h.publishJobEvent(job.UserID, job.JobType, "ready", job.ScopeKey, "")
	return true, nil
}

func (h *Handler) getRefreshJobState(ctx context.Context, jobType, userID string, listID *int) (refreshJobState, error) {
	var state refreshJobState
	scopeKey := makeRefreshScopeKey(listID)
	err := h.pg.QueryRow(ctx, `
		SELECT status, COALESCE(error, ''), requested_at, started_at, completed_at, generation
		FROM user_refresh_job
		WHERE job_type = $1 AND user_id = $2::uuid AND scope_key = $3`,
		jobType, userID, scopeKey,
	).Scan(&state.Status, &state.Error, &state.RequestedAt, &state.StartedAt, &state.CompletedAt, &state.Generation)
	if err == pgx.ErrNoRows {
		return refreshJobState{}, nil
	}
	if err != nil {
		return refreshJobState{}, err
	}
	return state, nil
}

func (h *Handler) enqueueRefreshJob(ctx context.Context, jobType, userID string, listID *int, force bool) (bool, refreshJobState, error) {
	state, err := h.getRefreshJobState(ctx, jobType, userID, listID)
	if err != nil {
		return false, refreshJobState{}, err
	}
	if !force {
		if state.Status == "running" || state.Status == "pending" {
			return false, state, nil
		}
		if state.Status == "failed" && state.CompletedAt != nil && time.Since(*state.CompletedAt) < 30*time.Second {
			return false, state, nil
		}
	}

	err = enqueueRefreshJob(ctx, h.pg, jobType, userID, listID, true)
	if err != nil {
		return false, refreshJobState{}, err
	}

	state, err = h.getRefreshJobState(ctx, jobType, userID, listID)
	if err != nil {
		return false, refreshJobState{}, err
	}

	select {
	case h.jobNotify <- struct{}{}:
	default:
	}

	h.publishJobEvent(userID, jobType, "pending", makeRefreshScopeKey(listID), "")
	return true, state, nil
}

func (h *Handler) computeTasteProfileForUser(ctx context.Context, userID string) error {
	profile, err := ComputeTaste(ctx, h.pg, userID)
	if err != nil {
		return fmt.Errorf("compute taste profile: %w", err)
	}
	if profile == nil {
		return nil
	}
	if err := SaveTasteProfile(ctx, h.pg, userID, profile); err != nil {
		return fmt.Errorf("save taste profile: %w", err)
	}
	return nil
}

func (h *Handler) computeTasteProfileForList(ctx context.Context, userID string, listID int) error {
	profile, err := ComputeTasteForList(ctx, h.pg, userID, listID)
	if err != nil {
		return fmt.Errorf("compute list taste profile: %w", err)
	}
	if profile == nil {
		return nil
	}
	if err := SaveTasteProfileForList(ctx, h.pg, userID, listID, profile); err != nil {
		return fmt.Errorf("save list taste profile: %w", err)
	}
	return nil
}

func (h *Handler) ensureFreshTasteProfile(ctx context.Context, userID string) (*TasteProfile, error) {
	var favoritesUpdatedAt, tasteComputedAt *time.Time
	var favoritesCount int

	err := h.pg.QueryRow(ctx, `
		SELECT
			(SELECT updated_at FROM user_lists WHERE user_id = $1::text AND list_type = 'favorites' LIMIT 1),
			(SELECT last_computed FROM user_taste_profiles WHERE user_id = $1::uuid AND list_id IS NULL LIMIT 1),
			(SELECT COUNT(*)
			 FROM user_list_items uli
			 JOIN user_lists ul ON uli.list_id = ul.id
			 WHERE ul.user_id = $1::text AND ul.list_type = 'favorites')::integer`,
		userID,
	).Scan(&favoritesUpdatedAt, &tasteComputedAt, &favoritesCount)
	if err != nil {
		return nil, fmt.Errorf("fetch taste profile freshness: %w", err)
	}

	if favoritesCount < 3 {
		return nil, nil
	}

	tasteIsStale := tasteComputedAt == nil || (favoritesUpdatedAt != nil && favoritesUpdatedAt.After(*tasteComputedAt))
	if !tasteIsStale {
		return nil, nil
	}

	profile, err := ComputeTaste(ctx, h.pg, userID)
	if err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, nil
	}
	if err := SaveTasteProfile(ctx, h.pg, userID, profile); err != nil {
		return nil, err
	}

	return profile, nil
}

func (h *Handler) ensureFreshListTasteProfile(ctx context.Context, userID string, listID int) (*TasteProfile, error) {
	var listUpdatedAt, tasteComputedAt *time.Time
	var itemCount int

	err := h.pg.QueryRow(ctx, `
		SELECT
			(SELECT updated_at FROM user_lists WHERE id = $1 AND user_id = $2::text LIMIT 1),
			(SELECT last_computed FROM user_taste_profiles WHERE user_id = $2::uuid AND list_id = $1 LIMIT 1),
			(SELECT COUNT(*) FROM user_list_items WHERE list_id = $1)::integer`,
		listID, userID,
	).Scan(&listUpdatedAt, &tasteComputedAt, &itemCount)
	if err != nil {
		return nil, fmt.Errorf("fetch list taste profile freshness: %w", err)
	}
	if itemCount < 3 {
		return nil, nil
	}

	tasteIsStale := tasteComputedAt == nil || (listUpdatedAt != nil && tasteComputedAt != nil && listUpdatedAt.After(*tasteComputedAt))
	if !tasteIsStale {
		return nil, nil
	}

	profile, err := ComputeTasteForList(ctx, h.pg, userID, listID)
	if err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, nil
	}
	if err := SaveTasteProfileForList(ctx, h.pg, userID, listID, profile); err != nil {
		return nil, err
	}
	return profile, nil
}

func (h *Handler) computeRecommendationsForUser(ctx context.Context, userID string) error {
	// Phase 2: try the CF top-200 + XGBoost reranker path. Falls through to the
	// legacy hybrid path on gating failure (insufficient favorites, missing CF
	// embedding, model not loaded, etc.) or any error.
	if ok, err := h.computeRecommendationsForUserViaReranker(ctx, userID); err != nil {
		logger.Warn("reranker path failed, falling back", "user", userID, "error", err)
	} else if ok {
		return nil
	}

	legacyStart := time.Now()
	defer func() {
		logger.Info("legacy recommendations path timing",
			"user_id", userID,
			"total_ms", time.Since(legacyStart).Milliseconds())
	}()

	tTaste := time.Now()
	profile, err := h.ensureFreshTasteProfile(ctx, userID)
	if err != nil {
		return err
	}
	tasteDur := time.Since(tTaste)

	var genreVectorJSON, tagVectorJSON, staffVectorJSON json.RawMessage
	var preferredStudioIDs []int

	err = h.pg.QueryRow(ctx,
		`SELECT genre_vector, tag_vector, staff_vector, preferred_studio_ids
		 FROM user_taste_profiles WHERE user_id = $1::uuid AND list_id IS NULL`,
		userID,
	).Scan(&genreVectorJSON, &tagVectorJSON, &staffVectorJSON, &preferredStudioIDs)
	if err == pgx.ErrNoRows {
		if profile == nil {
			return nil
		}
		return fmt.Errorf("user taste profile not found")
	}
	if err != nil {
		return fmt.Errorf("compute recommendations: %w", err)
	}

	userGenreVector := parseFloatMap(genreVectorJSON)
	userTagVector := parseFloatMap(tagVectorJSON)
	userStaffVector := parseFloatMap(staffVectorJSON)

	// Look up CF embedding for this user.
	var userCFEmb []float32
	var hasCF bool
	if h.cf != nil && h.cf.Ready() {
		userCFEmb = h.lookupUserCFEmbedding(ctx, userID)
		hasCF = userCFEmb != nil
	}

	var preferredStudioNames []string
	if len(preferredStudioIDs) > 0 {
		sRows, err := h.pg.Query(ctx, `SELECT name FROM studio WHERE id = ANY($1)`, preferredStudioIDs)
		if err == nil {
			defer sRows.Close()
			for sRows.Next() {
				var name string
				if sRows.Scan(&name) == nil {
					preferredStudioNames = append(preferredStudioNames, name)
				}
			}
		}
	}

	tCands := time.Now()
	animeRows, err := h.pg.Query(ctx,
		`SELECT a.id, a.anilist_id, a.average_score, a.genre_names, a.tag_names
		 FROM anime a
		 WHERE a.average_score > 60
			AND a.id NOT IN (
				SELECT uli.anime_id FROM user_list_items uli
				JOIN user_lists ul ON uli.list_id = ul.id
				WHERE ul.user_id = $1 AND ul.list_type = 'favorites'
			)
			 ORDER BY a.average_score DESC, a.id ASC
		 LIMIT 1000`,
		userID)
	if err != nil {
		return fmt.Errorf("fetch candidate anime: %w", err)
	}
	defer animeRows.Close()

	type candidateAnime struct {
		id        int
		anilistID int
		genres    []string
		tags      []string
	}

	var candidates []candidateAnime
	var candidateIDs []int

	for animeRows.Next() {
		var c candidateAnime
		var avgScore *float64
		if err := animeRows.Scan(&c.id, &c.anilistID, &avgScore, &c.genres, &c.tags); err != nil {
			continue
		}
		candidates = append(candidates, c)
		candidateIDs = append(candidateIDs, c.id)
	}
	candsDur := time.Since(tCands)

	type staffBulkRow struct {
		animeID int
		staffID int
		nameEn  string
	}
	staffByAnime := map[int][]staffBulkRow{}

	tStaff := time.Now()
	if len(candidateIDs) > 0 {
		sbRows, err := h.pg.Query(ctx,
			`SELECT ast.anime_id, s.id, s.name_en
			 FROM anime_staff ast
			 JOIN staff s ON ast.staff_id = s.id
			 WHERE ast.anime_id = ANY($1)`,
			candidateIDs)
		if err == nil {
			defer sbRows.Close()
			for sbRows.Next() {
				var sb staffBulkRow
				if sbRows.Scan(&sb.animeID, &sb.staffID, &sb.nameEn) == nil {
					staffByAnime[sb.animeID] = append(staffByAnime[sb.animeID], sb)
				}
			}
		}
	}
	staffDur := time.Since(tStaff)

	type studioBulkRow struct {
		animeID  int
		studioID int
		name     string
	}
	studiosByAnime := map[int][]studioBulkRow{}

	tStudios := time.Now()
	if len(candidateIDs) > 0 {
		stuRows, err := h.pg.Query(ctx,
			`SELECT ast.anime_id, st.id, st.name
			 FROM anime_studio ast
			 JOIN studio st ON ast.studio_id = st.id
			 WHERE ast.anime_id = ANY($1)`,
			candidateIDs)
		if err == nil {
			defer stuRows.Close()
			for stuRows.Next() {
				var sb studioBulkRow
				if stuRows.Scan(&sb.animeID, &sb.studioID, &sb.name) == nil {
					studiosByAnime[sb.animeID] = append(studiosByAnime[sb.animeID], sb)
				}
			}
		}
	}
	studiosDur := time.Since(tStudios)

	userStaffIntKeys := make(map[int]bool, len(userStaffVector))
	for k := range userStaffVector {
		if id, err := strconv.Atoi(k); err == nil {
			userStaffIntKeys[id] = true
		}
	}
	userStaffCount := len(userStaffIntKeys)

	// Precompute CF scores only for candidate anime (not the full catalog).
	tCF := time.Now()
	var cfScores map[int]float32
	if hasCF {
		cfScores = h.cf.ScoreMany(userCFEmb, candidateIDs)
	}
	cfDur := time.Since(tCF)

	logger.Info("legacy recs phases",
		"user_id", userID,
		"candidates", len(candidates),
		"taste_ms", tasteDur.Milliseconds(),
		"cands_ms", candsDur.Milliseconds(),
		"staff_ms", staffDur.Milliseconds(),
		"studios_ms", studiosDur.Milliseconds(),
		"cf_score_ms", cfDur.Milliseconds())

	type prediction struct {
		animeID      int
		matchScore   int
		genreScore   float64
		tagScore     float64
		staffScore   float64
		studioScore  float64
		cfScore      float64
		contentScore float64
		blendMethod  string
	}

	predictions := make([]prediction, 0, len(candidates))

	for _, c := range candidates {
		genreScore := cosineWithBinarySet(userGenreVector, c.genres)
		tagScore := cosineWithBinarySet(userTagVector, c.tags)

		animeStaff := staffByAnime[c.id]
		seenStaff := make(map[int]struct{}, len(animeStaff))
		staffOverlapCount := 0
		for _, s := range animeStaff {
			if _, dup := seenStaff[s.staffID]; dup {
				continue
			}
			seenStaff[s.staffID] = struct{}{}
			if userStaffIntKeys[s.staffID] {
				staffOverlapCount++
			}
		}
		var staffScore float64
		if userStaffCount > 0 {
			staffScore = float64(staffOverlapCount) / float64(userStaffCount)
		}

		animeStudios := studiosByAnime[c.id]
		var studioScore float64
		for _, s := range animeStudios {
			for _, ps := range preferredStudioNames {
				if s.name == ps {
					studioScore = 1.0
					break
				}
			}
			if studioScore > 0 {
				break
			}
		}

		contentScore := genreScore*0.40 + tagScore*0.30 + staffScore*0.20 + studioScore*0.10

		var matchScore int
		var cfScoreVal float64
		var blendMethod string

		if raw, ok := cfScores[c.id]; hasCF && ok {
			// Sigmoid normalization: maps dot product to (0,1) with better spread
			// than linear. Temperature of 5 spreads the typical dot-product range
			// (~[-0.3, 0.5] for L2-normalized embeddings) across most of [0,1].
			cfScoreVal = 1.0 / (1.0 + math.Exp(-5.0*float64(raw)))
			matchScore = int(math.Round((0.65*cfScoreVal + 0.35*contentScore) * 100))
			blendMethod = "hybrid"
		} else {
			matchScore = int(math.Round(contentScore * 100))
			blendMethod = "content"
		}

		predictions = append(predictions, prediction{
			animeID:      c.id,
			matchScore:   matchScore,
			genreScore:   genreScore,
			tagScore:     tagScore,
			staffScore:   staffScore,
			studioScore:  studioScore,
			cfScore:      cfScoreVal,
			contentScore: contentScore,
			blendMethod:  blendMethod,
		})
	}

	tx, err := h.pg.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin recommendations tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, _ = tx.Exec(ctx,
		`DELETE FROM user_anime_predictions WHERE user_id = $1::uuid AND list_id IS NULL`, userID)

	rows := make([][]any, 0, len(predictions))
	for _, p := range predictions {
		rows = append(rows, []any{
			userID,
			p.animeID,
			p.matchScore,
			p.genreScore,
			p.tagScore,
			p.staffScore,
			p.studioScore,
			p.cfScore,
			p.contentScore,
			p.blendMethod,
		})
	}

	var copied int64
	if len(rows) > 0 {
		copied, err = tx.CopyFrom(
			ctx,
			pgx.Identifier{"user_anime_predictions"},
			[]string{"user_id", "anime_id", "match_score", "genre_score", "tag_score", "staff_score", "studio_score", "cf_score", "content_score", "blend_method"},
			pgx.CopyFromRows(rows),
		)
		if err != nil {
			return fmt.Errorf("copy predictions: %w", err)
		}
		if int(copied) != len(rows) {
			logger.Warn("legacy predictions: copy row-count mismatch",
				"user_id", userID, "expected", len(rows), "copied", copied)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit recommendations tx: %w", err)
	}
	logger.Info("legacy predictions written", "user_id", userID, "copied", copied)

	return nil
}

func (h *Handler) computeRecommendationsForList(ctx context.Context, userID string, listID int) error {
	if ok, err := h.computeRecommendationsForListViaReranker(ctx, userID, listID); err != nil {
		logger.Warn("list reranker path failed, falling back", "user", userID, "list", listID, "error", err)
	} else if ok {
		return nil
	}

	profile, err := h.ensureFreshListTasteProfile(ctx, userID, listID)
	if err != nil {
		return err
	}

	var genreVectorJSON, tagVectorJSON, staffVectorJSON json.RawMessage
	var preferredStudioIDs []int

	err = h.pg.QueryRow(ctx,
		`SELECT genre_vector, tag_vector, staff_vector, preferred_studio_ids
		 FROM user_taste_profiles WHERE user_id = $1::uuid AND list_id = $2`,
		userID, listID,
	).Scan(&genreVectorJSON, &tagVectorJSON, &staffVectorJSON, &preferredStudioIDs)
	if err == pgx.ErrNoRows {
		if profile == nil {
			return nil
		}
		return fmt.Errorf("list taste profile not found")
	}
	if err != nil {
		return fmt.Errorf("compute list recommendations: %w", err)
	}

	userGenreVector := parseFloatMap(genreVectorJSON)
	userTagVector := parseFloatMap(tagVectorJSON)
	userStaffVector := parseFloatMap(staffVectorJSON)

	var preferredStudioNames []string
	if len(preferredStudioIDs) > 0 {
		sRows, err := h.pg.Query(ctx, `SELECT name FROM studio WHERE id = ANY($1)`, preferredStudioIDs)
		if err == nil {
			defer sRows.Close()
			for sRows.Next() {
				var name string
				if sRows.Scan(&name) == nil {
					preferredStudioNames = append(preferredStudioNames, name)
				}
			}
		}
	}

	animeRows, err := h.pg.Query(ctx,
		`SELECT a.id, a.anilist_id, a.average_score, a.genre_names, a.tag_names
		 FROM anime a
		 WHERE a.average_score > 60
			AND a.id NOT IN (
				SELECT anime_id FROM user_list_items WHERE list_id = $1
			)
		 ORDER BY a.average_score DESC, a.id ASC
		 LIMIT 1000`,
		listID)
	if err != nil {
		return fmt.Errorf("fetch list candidate anime: %w", err)
	}
	defer animeRows.Close()

	type candidateAnime struct {
		id        int
		anilistID int
		genres    []string
		tags      []string
	}

	var candidates []candidateAnime
	var candidateIDs []int
	for animeRows.Next() {
		var c candidateAnime
		var avgScore *float64
		if err := animeRows.Scan(&c.id, &c.anilistID, &avgScore, &c.genres, &c.tags); err != nil {
			continue
		}
		candidates = append(candidates, c)
		candidateIDs = append(candidateIDs, c.id)
	}

	type staffBulkRow struct {
		animeID int
		staffID int
		nameEn  string
	}
	staffByAnime := map[int][]staffBulkRow{}
	if len(candidateIDs) > 0 {
		sbRows, err := h.pg.Query(ctx,
			`SELECT ast.anime_id, s.id, s.name_en
			 FROM anime_staff ast
			 JOIN staff s ON ast.staff_id = s.id
			 WHERE ast.anime_id = ANY($1)`,
			candidateIDs)
		if err == nil {
			defer sbRows.Close()
			for sbRows.Next() {
				var sb staffBulkRow
				if sbRows.Scan(&sb.animeID, &sb.staffID, &sb.nameEn) == nil {
					staffByAnime[sb.animeID] = append(staffByAnime[sb.animeID], sb)
				}
			}
		}
	}

	type studioBulkRow struct {
		animeID  int
		studioID int
		name     string
	}
	studiosByAnime := map[int][]studioBulkRow{}
	if len(candidateIDs) > 0 {
		stuRows, err := h.pg.Query(ctx,
			`SELECT ast.anime_id, st.id, st.name
			 FROM anime_studio ast
			 JOIN studio st ON ast.studio_id = st.id
			 WHERE ast.anime_id = ANY($1)`,
			candidateIDs)
		if err == nil {
			defer stuRows.Close()
			for stuRows.Next() {
				var sb studioBulkRow
				if stuRows.Scan(&sb.animeID, &sb.studioID, &sb.name) == nil {
					studiosByAnime[sb.animeID] = append(studiosByAnime[sb.animeID], sb)
				}
			}
		}
	}

	userStaffIntKeys := make(map[int]bool, len(userStaffVector))
	for k := range userStaffVector {
		if id, err := strconv.Atoi(k); err == nil {
			userStaffIntKeys[id] = true
		}
	}
	userStaffCount := len(userStaffIntKeys)

	var listCFEmb []float32
	hasCF := h.cf != nil && h.cf.Ready()
	if hasCF {
		listCFEmb = h.lookupListCFEmbedding(ctx, listID)
		hasCF = len(listCFEmb) > 0
	}
	var cfScores map[int]float32
	if hasCF {
		cfScores = h.cf.ScoreMany(listCFEmb, candidateIDs)
	}

	type prediction struct {
		animeID      int
		matchScore   int
		genreScore   float64
		tagScore     float64
		staffScore   float64
		studioScore  float64
		cfScore      float64
		contentScore float64
		blendMethod  string
	}

	predictions := make([]prediction, 0, len(candidates))
	for _, c := range candidates {
		genreScore := cosineWithBinarySet(userGenreVector, c.genres)
		tagScore := cosineWithBinarySet(userTagVector, c.tags)

		animeStaff := staffByAnime[c.id]
		seenStaff := make(map[int]struct{}, len(animeStaff))
		staffOverlapCount := 0
		for _, s := range animeStaff {
			if _, dup := seenStaff[s.staffID]; dup {
				continue
			}
			seenStaff[s.staffID] = struct{}{}
			if userStaffIntKeys[s.staffID] {
				staffOverlapCount++
			}
		}
		var staffScore float64
		if userStaffCount > 0 {
			staffScore = float64(staffOverlapCount) / float64(userStaffCount)
		}

		animeStudios := studiosByAnime[c.id]
		var studioScore float64
		for _, s := range animeStudios {
			for _, ps := range preferredStudioNames {
				if s.name == ps {
					studioScore = 1.0
					break
				}
			}
			if studioScore > 0 {
				break
			}
		}

		contentScore := genreScore*0.40 + tagScore*0.30 + staffScore*0.20 + studioScore*0.10

		var matchScore int
		var cfScoreVal float64
		var blendMethod string

		if raw, ok := cfScores[c.id]; hasCF && ok {
			cfScoreVal = 1.0 / (1.0 + math.Exp(-5.0*float64(raw)))
			matchScore = int(math.Round((0.65*cfScoreVal + 0.35*contentScore) * 100))
			blendMethod = "hybrid"
		} else {
			matchScore = int(math.Round(contentScore * 100))
			blendMethod = "content"
		}

		predictions = append(predictions, prediction{
			animeID:      c.id,
			matchScore:   matchScore,
			genreScore:   genreScore,
			tagScore:     tagScore,
			staffScore:   staffScore,
			studioScore:  studioScore,
			cfScore:      cfScoreVal,
			contentScore: contentScore,
			blendMethod:  blendMethod,
		})
	}

	tx, err := h.pg.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin list recommendations tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, _ = tx.Exec(ctx,
		`DELETE FROM user_anime_predictions WHERE user_id = $1::uuid AND list_id = $2`, userID, listID)

	rows := make([][]any, 0, len(predictions))
	for _, p := range predictions {
		rows = append(rows, []any{
			userID,
			p.animeID,
			listID,
			p.matchScore,
			p.genreScore,
			p.tagScore,
			p.staffScore,
			p.studioScore,
			p.cfScore,
			p.contentScore,
			p.blendMethod,
		})
	}
	if len(rows) > 0 {
		_, err = tx.CopyFrom(
			ctx,
			pgx.Identifier{"user_anime_predictions"},
			[]string{"user_id", "anime_id", "list_id", "match_score", "genre_score", "tag_score", "staff_score", "studio_score", "cf_score", "content_score", "blend_method"},
			pgx.CopyFromRows(rows),
		)
		if err != nil {
			return fmt.Errorf("copy list predictions: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit list recommendations tx: %w", err)
	}
	return nil
}

// ---------- GET /api/user/preferences ----------

func (h *Handler) GetPreferences(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	var themeID string
	var includeAdult bool

	err := h.pg.QueryRow(r.Context(),
		`SELECT theme_id, include_adult FROM user_preferences WHERE user_id = $1`,
		userID,
	).Scan(&themeID, &includeAdult)

	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"theme":        "scholar-light",
			"includeAdult": false,
		})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "fetch preferences")
		return
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"theme":        themeID,
		"includeAdult": includeAdult,
	})
}

// ---------- PATCH /api/user/preferences ----------

var validThemes = map[string]bool{
	"midnight": true, "sakura": true, "emerald": true, "amber": true,
	"slate": true, "asiimov": true, "healing": true, "scholar": true,
	"sakura-light": true, "scholar-light": true, "asiimov-light": true,
	"strawberry": true, "birthday": true, "birthday2": true,
}

func (h *Handler) PatchPreferences(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	var body struct {
		Theme        *string `json:"theme"`
		IncludeAdult *bool   `json:"includeAdult"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if body.Theme != nil && !validThemes[*body.Theme] {
		httputil.Error(w, http.StatusBadRequest, "Invalid theme")
		return
	}

	var themeParam, adultParam any
	if body.Theme != nil {
		themeParam = *body.Theme
	}
	if body.IncludeAdult != nil {
		adultParam = *body.IncludeAdult
	}

	_, err := h.pg.Exec(r.Context(),
		`INSERT INTO user_preferences (user_id, theme_id, include_adult)
		 VALUES ($1, COALESCE($2, 'midnight'), COALESCE($3, false))
		 ON CONFLICT (user_id) DO UPDATE SET
		   theme_id = COALESCE($2::varchar, user_preferences.theme_id),
		   include_adult = COALESCE($3::boolean, user_preferences.include_adult),
		   updated_at = NOW()`,
		userID, themeParam, adultParam,
	)
	if err != nil {
		httputil.DBError(w, err, "update preferences")
		return
	}

	httputil.JSON(w, http.StatusOK, map[string]any{"success": true})
}

// ---------- GET /api/user/favorites ----------

func (h *Handler) GetFavorites(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	limitParam := httputil.QueryIntPtr(r, "limit")
	offset := httputil.QueryInt(r, "offset", 0)
	showAdult := httputil.QueryBool(r, "includeAdult")

	params := []any{userID, showAdult}
	limitClause := ""
	if limitParam != nil {
		limit := min(*limitParam, 10000)
		params = append(params, limit, offset)
		limitClause = "LIMIT $3 OFFSET $4"
	}

	rows, err := h.pg.Query(r.Context(), fmt.Sprintf(`
		SELECT
			a.anilist_id,
			COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title,
			a.description,
			a.cover_image,
			a.cover_image_extra_large,
			a.cover_image_large,
			a.cover_image_medium,
			a.banner_image,
			a.episodes,
			a.season,
			a.season_year,
			a.average_score::integer as average_score,
			a.popularity,
			a.format,
			a.status,
			uli.notes,
			uli.added_at
		FROM user_list_items uli
		JOIN user_lists ul ON uli.list_id = ul.id
		JOIN anime a ON uli.anime_id = a.id
		WHERE ul.user_id = $1 AND ul.list_type = 'favorites'
			AND ($2 = true OR (
				a.is_adult = false
				AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			))
		ORDER BY uli.added_at DESC
		%s`, limitClause), params...)
	if err != nil {
		httputil.DBError(w, err, "fetch favorites")
		return
	}
	defer rows.Close()

	favorites := make([]favoriteAnimeItem, 0)
	for rows.Next() {
		var (
			anilistID                                            int
			title                                                string
			description                                          *string
			coverImage, coverImageXL, coverImageLg, coverImageMd *string
			bannerImage                                          *string
			episodes                                             *int
			season                                               *string
			seasonYear                                           *int
			averageScore, popularity                             *int
			format, status                                       *string
			notes                                                *string
			addedAt                                              time.Time
		)
		if err := rows.Scan(
			&anilistID, &title, &description,
			&coverImage, &coverImageXL, &coverImageLg, &coverImageMd,
			&bannerImage, &episodes, &season, &seasonYear,
			&averageScore, &popularity, &format, &status,
			&notes, &addedAt,
		); err != nil {
			logger.Warn("favorite row scan failed", "user_id", userID, "error", err)
			continue
		}
		favorites = append(favorites, favoriteAnimeItem{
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
			Notes:                notes,
			AddedAt:              addedAt,
			FavoritedAt:          addedAt,
		})
	}

	httputil.JSON(w, http.StatusOK, favoritesResponse{Success: true, Data: favorites, Total: len(favorites)})
}

// ---------- POST /api/user/favorite-anime ----------

func (h *Handler) FavoriteAnime(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	var body struct {
		AnimeID  *int  `json:"animeId"`
		Favorite *bool `json:"favorite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if body.AnimeID == nil || body.Favorite == nil {
		httputil.Error(w, http.StatusBadRequest, "animeId and favorite are required")
		return
	}

	ctx := r.Context()
	tx, err := h.pg.Begin(ctx)
	if err != nil {
		httputil.DBError(w, err, "update favorite")
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Ensure user exists.
	_, _ = tx.Exec(ctx,
		`INSERT INTO users (user_id) VALUES ($1) ON CONFLICT (user_id) DO NOTHING`,
		userID)

	// Get or create favorites list.
	var favListID int
	err = tx.QueryRow(ctx,
		`SELECT id FROM user_lists WHERE user_id = $1 AND list_type = 'favorites'`,
		userID,
	).Scan(&favListID)

	if err == pgx.ErrNoRows {
		err = tx.QueryRow(ctx,
			`INSERT INTO user_lists (user_id, name, list_type)
			 VALUES ($1, 'Favorites', 'favorites')
			 ON CONFLICT ON CONSTRAINT unique_user_list_name DO UPDATE SET name = 'Favorites'
			 RETURNING id`,
			userID,
		).Scan(&favListID)
	}
	if err != nil {
		httputil.DBError(w, err, "update favorite")
		return
	}

	// Get internal anime ID.
	var internalID int
	err = tx.QueryRow(ctx,
		`SELECT id FROM anime WHERE anilist_id = $1`, *body.AnimeID,
	).Scan(&internalID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		httputil.DBError(w, err, "update favorite")
		return
	}

	if *body.Favorite {
		_, err = tx.Exec(ctx,
			`INSERT INTO user_list_items (list_id, anime_id) VALUES ($1, $2) ON CONFLICT (list_id, anime_id) DO NOTHING`,
			favListID, internalID)
	} else {
		_, err = tx.Exec(ctx,
			`DELETE FROM user_list_items WHERE list_id = $1 AND anime_id = $2`,
			favListID, internalID)
	}
	if err != nil {
		httputil.DBError(w, err, "update favorite")
		return
	}

	// Touch updated_at for staleness detection.
	_, _ = tx.Exec(ctx,
		`UPDATE user_lists SET updated_at = CURRENT_TIMESTAMP WHERE id = $1`, favListID)

	if err := tx.Commit(ctx); err != nil {
		httputil.DBError(w, err, "update favorite")
		return
	}

	// Queue background refreshes immediately after favorites change.
	if err := EnqueueImmediateRefreshes(ctx, h.pg, userID); err != nil {
		logger.Error("enqueue immediate refreshes failed after favorite update", "user_id", userID, "anime_id", *body.AnimeID, "error", err)
	}

	msg := "Added to favorites"
	if !*body.Favorite {
		msg = "Removed from favorites"
	}
	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "message": msg})
}

// ---------- GET /api/user/taste-profile ----------

func (h *Handler) GetTasteProfile(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()

	var favoritesUpdatedAt, profileComputedAt *time.Time
	var favoritesCount int
	err := h.pg.QueryRow(ctx, `
		SELECT
			(SELECT updated_at FROM user_lists WHERE user_id = $1::text AND list_type = 'favorites' LIMIT 1),
			(SELECT last_computed FROM user_taste_profiles WHERE user_id = $1::uuid AND list_id IS NULL LIMIT 1),
			(SELECT COUNT(*)
			 FROM user_list_items uli
			 JOIN user_lists ul ON uli.list_id = ul.id
			 WHERE ul.user_id = $1::text AND ul.list_type = 'favorites')::integer`,
		userID,
	).Scan(&favoritesUpdatedAt, &profileComputedAt, &favoritesCount)
	if err != nil {
		httputil.DBError(w, err, "fetch taste profile status")
		return
	}

	needsRefresh := profileComputedAt == nil || (favoritesUpdatedAt != nil && profileComputedAt != nil && favoritesUpdatedAt.After(*profileComputedAt))
	hasExistingProfile := profileComputedAt != nil

	refreshState, err := h.getRefreshJobState(ctx, refreshJobTypeTasteProfile, userID, nil)
	if err != nil {
		httputil.DBError(w, err, "fetch taste profile refresh state")
		return
	}
	status := "ready"
	isRefreshing := false
	message := ""

	switch {
	case needsRefresh && hasExistingProfile:
		status = "stale"
		isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
		if refreshState.Status == "failed" && refreshState.Error != "" {
			message = "Unable to refresh your taste profile right now. Showing your previous profile."
		} else if isRefreshing {
			message = "Refreshing your taste profile in the background."
		} else {
			message = "Your taste profile is out of date."
		}
	case needsRefresh:
		if refreshState.Status == "failed" {
			status = "failed"
			if refreshState.Error != "" {
				message = "Unable to build your taste profile right now. Please try again shortly."
			}
		} else if favoritesCount >= 3 {
			status = "pending"
			isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
			if isRefreshing {
				message = "Building your taste profile in the background."
			}
		}
	}

	// Get taste profile.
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

	err = h.pg.QueryRow(ctx,
		`SELECT taste_summary, total_favorites, preferred_genre_names, preferred_tag_names,
				preferred_era, hidden_patterns, genre_vector, tag_vector,
				last_computed, preferred_staff_ids, preferred_studio_ids
		 FROM user_taste_profiles WHERE user_id = $1::uuid`,
		userID,
	).Scan(&tasteSummary, &totalFavorites, &preferredGenres, &preferredTags,
		&preferredEra, &hiddenPatterns, &genreVector, &tagVector,
		&lastComputed, &staffIDs, &studioIDs)

	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"exists":         false,
			"status":         status,
			"isRefreshing":   isRefreshing,
			"favoritesCount": favoritesCount,
			"message":        "No taste profile found. Rate some anime first!",
		})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "fetch taste profile")
		return
	}

	// Get staff details.
	var staffDetails []tasteProfileStaffItem
	if len(staffIDs) > 0 {
		staffRows, err := h.pg.Query(ctx,
			`SELECT id, staff_id as anilist_id, name_en, image_medium, primary_occupations
			 FROM staff WHERE id = ANY($1) LIMIT 10`,
			staffIDs)
		if err == nil {
			defer staffRows.Close()
			for staffRows.Next() {
				var id, anilistID int
				var nameEn *string
				var imageMed *string
				var occupations []string
				if err := staffRows.Scan(&id, &anilistID, &nameEn, &imageMed, &occupations); err == nil {
					staffDetails = append(staffDetails, tasteProfileStaffItem{
						ID:                 id,
						AnilistID:          anilistID,
						NameEn:             nameEn,
						ImageMedium:        imageMed,
						PrimaryOccupations: occupations,
					})
				}
			}
		}
	}

	// Get studio details.
	var studioDetails []tasteProfileStudioItem
	if len(studioIDs) > 0 {
		studioRows, err := h.pg.Query(ctx,
			`SELECT id, name FROM studio WHERE id = ANY($1) LIMIT 10`,
			studioIDs)
		if err == nil {
			defer studioRows.Close()
			for studioRows.Next() {
				var id int
				var name string
				if err := studioRows.Scan(&id, &name); err == nil {
					studioDetails = append(studioDetails, tasteProfileStudioItem{ID: id, Name: name})
				}
			}
		}
	}

	// Get favorites.
	favRows, err := h.pg.Query(ctx,
		`SELECT uli.added_at as created_at, a.anilist_id, a.title, a.cover_image_medium, a.average_score
		 FROM user_list_items uli
		 JOIN user_lists ul ON uli.list_id = ul.id
		 JOIN anime a ON uli.anime_id = a.id
		 WHERE ul.user_id = $1 AND ul.list_type = 'favorites'
		 ORDER BY uli.added_at DESC`,
		userID)

	var favorites []tasteProfileFavoriteItem
	if err == nil {
		defer favRows.Close()
		for favRows.Next() {
			var createdAt time.Time
			var anilistID int
			var title string
			var coverMed *string
			var avgScore *int
			if err := favRows.Scan(&createdAt, &anilistID, &title, &coverMed, &avgScore); err == nil {
				favorites = append(favorites, tasteProfileFavoriteItem{
					CreatedAt:        createdAt,
					AnilistID:        anilistID,
					Title:            title,
					CoverImageMedium: coverMed,
					AverageScore:     avgScore,
				})
			}
		}
	}

	if staffDetails == nil {
		staffDetails = []tasteProfileStaffItem{}
	}
	if studioDetails == nil {
		studioDetails = []tasteProfileStudioItem{}
	}
	if favorites == nil {
		favorites = []tasteProfileFavoriteItem{}
	}

	httputil.JSON(w, http.StatusOK, tasteProfileResponse{
		Exists:         true,
		Status:         status,
		IsRefreshing:   isRefreshing,
		Message:        message,
		FavoritesCount: favoritesCount,
		Profile: &tasteProfileData{
			TasteSummary:    tasteSummary,
			TotalFavorites:  totalFavorites,
			PreferredGenres: preferredGenres,
			PreferredTags:   preferredTags,
			PreferredEra:    preferredEra,
			HiddenPatterns:  hiddenPatterns,
			TopStaff:        staffDetails,
			TopStudios:      studioDetails,
			GenreVector:     genreVector,
			TagVector:       tagVector,
			LastComputed:    lastComputed,
		},
		Favorites: favorites,
	})
}

// ---------- POST /api/user/compute-taste-profile ----------

type hiddenPattern struct {
	Pattern    string   `json:"pattern"`
	Confidence int      `json:"confidence"`
	Evidence   []string `json:"evidence"`
	Insight    string   `json:"insight"`
	Surprise   string   `json:"surprise"`
}

func (h *Handler) ComputeTasteProfile(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	// Rate limit: 5 per hour per user.
	if !h.limiter.Allow("compute-taste:"+userID, 5, time.Hour) {
		httputil.Error(w, http.StatusTooManyRequests, "Too many requests. Please try again later.")
		return
	}

	started, state, err := h.enqueueRefreshJob(r.Context(), refreshJobTypeTasteProfile, userID, nil, true)
	if err != nil {
		httputil.DBError(w, err, "enqueue taste profile refresh")
		return
	}
	message := "Taste profile is already refreshing."
	if started {
		message = "Refreshing your taste profile in the background."
	}

	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"success":      true,
		"status":       state.Status,
		"isRefreshing": state.Status == "pending" || state.Status == "running",
		"message":      message,
	})
}

// ---------- GET /api/user/recommendations ----------

func (h *Handler) GetRecommendations(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()

	limit := min(httputil.QueryInt(r, "limit", 24), 10000)
	offset := httputil.QueryInt(r, "offset", 0)
	minScore := httputil.QueryIntPtr(r, "minScore")
	showAdult := httputil.QueryBool(r, "includeAdult")

	// Check staleness.
	var computedAt, favoritesUpdatedAt *time.Time
	var favoritesCount int

	err := h.pg.QueryRow(ctx,
		`SELECT
			(SELECT computed_at FROM user_anime_predictions WHERE user_id = $1::uuid AND list_id IS NULL ORDER BY computed_at DESC LIMIT 1),
			(SELECT updated_at FROM user_lists WHERE user_id = $1::text AND list_type = 'favorites' LIMIT 1),
			(SELECT COUNT(*) FROM user_list_items uli JOIN user_lists ul ON uli.list_id = ul.id WHERE ul.user_id = $1::text AND ul.list_type = 'favorites')::integer`,
		userID,
	).Scan(&computedAt, &favoritesUpdatedAt, &favoritesCount)
	if err != nil {
		httputil.DBError(w, err, "fetch recommendations")
		return
	}

	needsComputation := computedAt == nil || (favoritesUpdatedAt != nil && favoritesUpdatedAt.After(*computedAt))
	hasExistingPredictions := computedAt != nil

	refreshState, err := h.getRefreshJobState(ctx, refreshJobTypeRecommendations, userID, nil)
	if err != nil {
		httputil.DBError(w, err, "fetch recommendation refresh state")
		return
	}
	status := "ready"
	isRefreshing := false
	message := ""

	switch {
	case needsComputation && hasExistingPredictions:
		status = "stale"
		isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
		if refreshState.Status == "failed" && refreshState.Error != "" {
			message = "Unable to refresh recommendations right now. Showing your previous results."
		} else if isRefreshing {
			message = "Refreshing recommendations in the background."
		} else {
			message = "Recommendations are out of date."
		}
	case needsComputation:
		if refreshState.Status == "failed" {
			status = "failed"
			if refreshState.Error != "" {
				message = "Unable to refresh recommendations right now. Please try again shortly."
			}
		} else {
			status = "pending"
			isRefreshing = refreshState.Status == "pending" || refreshState.Status == "running"
			if isRefreshing {
				message = "Building your recommendations in the background."
			}
		}
	}

	if !hasExistingPredictions {
		httputil.JSON(w, http.StatusOK, userRecommendationsResponse{
			Success:          status != "failed",
			NeedsComputation: needsComputation,
			FavoritesCount:   favoritesCount,
			Status:           status,
			IsRefreshing:     isRefreshing,
			Message:          message,
			Data:             []recommendationItem{},
			Total:            0,
		})
		return
	}

	// Fetch recommendations.
	params := []any{userID, limit, offset, showAdult}
	scoreFilter := ""
	if minScore != nil {
		scoreFilter = "AND uap.match_score >= $5"
		params = append(params, *minScore)
	}

	// Cap same-franchise entries at 3 by sinking overflow to the back, preserving
	// total result count whenever the candidate pool is large enough.
	rows, err := h.pg.Query(ctx, fmt.Sprintf(`
		SELECT
			anilist_id, title, cover_image, cover_image_extra_large,
			cover_image_large, cover_image_medium,
			episodes, season, season_year,
			average_score, popularity, format, status,
			description, match_score
		FROM (
			SELECT
				a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title, a.cover_image, a.cover_image_extra_large,
				a.cover_image_large, a.cover_image_medium,
				a.episodes, a.season, a.season_year,
				a.average_score::integer AS average_score, a.popularity, a.format, a.status,
				a.description, a.franchise_id,
				ROW_NUMBER() OVER (PARTITION BY a.franchise_id ORDER BY uap.match_score DESC, uap.anime_id ASC) AS franchise_rn,
				uap.match_score, uap.anime_id
			FROM user_anime_predictions uap
			JOIN anime a ON uap.anime_id = a.id
			WHERE uap.user_id = $1 AND uap.list_id IS NULL
				AND ($4 = true OR (
					a.is_adult = false
					AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
				)) %s
		) t
		ORDER BY
			CASE WHEN franchise_id IS NULL OR franchise_rn <= 3 THEN 0 ELSE 1 END ASC,
			match_score DESC, anime_id ASC
		LIMIT $2 OFFSET $3`, scoreFilter), params...)
	if err != nil {
		httputil.DBError(w, err, "fetch recommendations")
		return
	}
	defer rows.Close()

	recs := make([]recommendationItem, 0)
	for rows.Next() {
		var (
			anilistID                                            int
			title                                                string
			coverImage, coverImageXL, coverImageLg, coverImageMd *string
			episodes                                             *int
			season                                               *string
			seasonYear                                           *int
			averageScore, popularity                             *int
			format, status, description                          *string
			matchScore                                           int
		)
		if err := rows.Scan(
			&anilistID, &title, &coverImage, &coverImageXL,
			&coverImageLg, &coverImageMd,
			&episodes, &season, &seasonYear,
			&averageScore, &popularity, &format, &status,
			&description, &matchScore,
		); err != nil {
			logger.Warn("recommendation row scan failed", "user_id", userID, "error", err)
			continue
		}

		recs = append(recs, recommendationItem{
			ID:                   anilistID,
			AnilistID:            anilistID,
			Title:                title,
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
			Description:          description,
			MatchScore:           matchScore,
		})
	}

	httputil.JSON(w, http.StatusOK, userRecommendationsResponse{
		Success:          true,
		NeedsComputation: needsComputation,
		FavoritesCount:   favoritesCount,
		Status:           status,
		IsRefreshing:     isRefreshing,
		Message:          message,
		Data:             recs,
		Total:            len(recs),
	})
}

// ---------- POST /api/user/compute-recommendations ----------

func (h *Handler) ComputeRecommendations(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	// Fetch taste profile.
	if !h.limiter.Allow("compute-recommendations:"+userID, 5, time.Hour) {
		httputil.Error(w, http.StatusTooManyRequests, "Too many requests. Please try again later.")
		return
	}

	started, state, err := h.enqueueRefreshJob(r.Context(), refreshJobTypeRecommendations, userID, nil, true)
	if err != nil {
		httputil.DBError(w, err, "enqueue recommendation refresh")
		return
	}
	message := "Recommendations are already refreshing."
	if started {
		message = "Refreshing recommendations in the background."
	}

	httputil.JSON(w, http.StatusAccepted, map[string]any{
		"success":      true,
		"status":       state.Status,
		"isRefreshing": state.Status == "pending" || state.Status == "running",
		"message":      message,
	})
}

// ======================== helpers ========================

func topN(m map[string]int, n int) []string {
	type kv struct {
		k string
		v int
	}
	pairs := make([]kv, 0, len(m))
	for k, v := range m {
		pairs = append(pairs, kv{k, v})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].v > pairs[j].v })
	out := make([]string, 0, n)
	for i, p := range pairs {
		if i >= n {
			break
		}
		out = append(out, p.k)
	}
	return out
}

func topEntry(m map[string]int) (string, int) {
	var maxK string
	var maxV int
	for k, v := range m {
		if v > maxV {
			maxK = k
			maxV = v
		}
	}
	return maxK, maxV
}

func normalizeMap(m map[string]int) map[string]float64 {
	maxVal := 1
	for _, v := range m {
		if v > maxVal {
			maxVal = v
		}
	}
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = float64(v) / float64(maxVal)
	}
	return out
}

// cosineWithBinarySet computes cosine similarity between a weighted vector and
// a binary indicator set (all present keys = 1.0). Avoids allocating a map for
// the binary side.
func cosineWithBinarySet(weighted map[string]float64, keys []string) float64 {
	if len(weighted) == 0 || len(keys) == 0 {
		return 0
	}
	var dot, mag1 float64
	for _, v := range weighted {
		mag1 += v * v
	}
	if mag1 == 0 {
		return 0
	}
	for _, k := range keys {
		if v, ok := weighted[k]; ok {
			dot += v // v * 1.0
		}
	}
	// mag2 = sqrt(len(keys)) since each binary value is 1.0
	mag2 := math.Sqrt(float64(len(keys)))
	return dot / (math.Sqrt(mag1) * mag2)
}

func parseFloatMap(raw json.RawMessage) map[string]float64 {
	m := map[string]float64{}
	if raw != nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// InvalidateListCache deletes the computation cache entry for a given set of anime IDs.
func InvalidateListCache(pg *pgxpool.Pool, ctx context.Context, animeIDs []int) {
	if len(animeIDs) == 0 {
		return
	}
	sorted := make([]int, len(animeIDs))
	copy(sorted, animeIDs)
	sort.Ints(sorted)

	parts := make([]string, len(sorted))
	for i, id := range sorted {
		parts[i] = strconv.Itoa(id)
	}
	hash := md5.Sum([]byte(strings.Join(parts, ",")))
	cacheKey := hex.EncodeToString(hash[:])

	_, err := pg.Exec(ctx, `DELETE FROM list_computation_cache WHERE cache_key = $1`, cacheKey)
	if err != nil {
		logger.Error("invalidate list cache failed", "cache_key", cacheKey, "error", err)
	}
}
