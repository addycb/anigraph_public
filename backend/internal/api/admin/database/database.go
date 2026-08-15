package database

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/anime"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

var logger = logging.Component("admin_database")

func newOpLogger(ctx context.Context, operation string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{
		"operation", operation,
		"run_id", runID,
	}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// Handler holds dependencies for database admin endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates a database admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

// DBStats returns Neo4j tag count.
func (h *Handler) DBStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if h.Neo4j == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Neo4j not available")
		return
	}

	session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
	defer func() { _ = session.Close(ctx) }()

	result, err := session.Run(ctx, "MATCH (t:Tag) RETURN count(t) as count", nil)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to get database stats: %v", err))
		return
	}

	record, err := result.Single(ctx)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to get database stats: %v", err))
		return
	}

	count, _ := record.Get("count")
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"tagCount": shared.NeoInt(count),
	})
}

type animeDetailBenchmarkSummary struct {
	StartID          int                `json:"startId"`
	EndID            int                `json:"endId"`
	Concurrency      int                `json:"concurrency"`
	RequestCount     int                `json:"requestCount"`
	SuccessCount     int                `json:"successCount"`
	NotFoundCount    int                `json:"notFoundCount"`
	ErrorCount       int                `json:"errorCount"`
	Statuses         map[string]int     `json:"statuses"`
	DurationMs       float64            `json:"durationMs"`
	SuccessAvgMs     float64            `json:"successAvgMs"`
	SuccessP50Ms     float64            `json:"successP50Ms"`
	SuccessP95Ms     float64            `json:"successP95Ms"`
	SuccessMaxMs     float64            `json:"successMaxMs"`
	SlowestSuccesses []animeBenchmarkID `json:"slowestSuccesses"`
}

type animeBenchmarkID struct {
	AnimeID    int     `json:"animeId"`
	Status     int     `json:"status"`
	DurationMs float64 `json:"durationMs"`
}

type animeBenchmarkRun struct {
	id       int
	status   int
	duration time.Duration
}

type durationSummary struct {
	AvgMs float64 `json:"avgMs"`
	P50Ms float64 `json:"p50Ms"`
	P95Ms float64 `json:"p95Ms"`
	MaxMs float64 `json:"maxMs"`
}

type animeDetailSingleBenchmark struct {
	AnimeID       int             `json:"animeId"`
	RunCount      int             `json:"runCount"`
	Concurrency   int             `json:"concurrency,omitempty"`
	Statuses      map[string]int  `json:"statuses"`
	SuccessCount  int             `json:"successCount"`
	NotFoundCount int             `json:"notFoundCount"`
	ErrorCount    int             `json:"errorCount"`
	DurationMs    float64         `json:"durationMs"`
	Timings       durationSummary `json:"timings"`
}

type animeDetailProfileResponse struct {
	AnimeID                int                        `json:"animeId"`
	InternalID             int                        `json:"internalId"`
	RunCount               int                        `json:"runCount"`
	ResultCounts           animeDetailProfileCounts   `json:"resultCounts"`
	Sections               map[string]durationSummary `json:"sections"`
	EstimatedSerialTotalMs durationSummary            `json:"estimatedSerialTotalMs"`
	EstimatedParallelMs    durationSummary            `json:"estimatedParallelMs"`
	MetadataComparison     animeMetadataComparison    `json:"metadataComparison"`
	OpsComparison          animeMetadataComparison    `json:"opsComparison"`
	LightweightComparison  animeMetadataComparison    `json:"lightweightComparison"`
}

type animeDetailReportResponse struct {
	AnimeID             int                               `json:"animeId"`
	InternalID          int                               `json:"internalId"`
	SerialRunCount      int                               `json:"serialRunCount"`
	ConcurrentRunCount  int                               `json:"concurrentRunCount"`
	Concurrency         int                               `json:"concurrency"`
	ProfileRunCount     int                               `json:"profileRunCount"`
	StrategyRunCount    int                               `json:"strategyRunCount"`
	SerialBenchmark     animeDetailSingleBenchmark        `json:"serialBenchmark"`
	ConcurrentBenchmark animeDetailSingleBenchmark        `json:"concurrentBenchmark"`
	Profile             animeDetailProfileResponse        `json:"profile"`
	ResponseStrategies  animeDetailResponseStrategyReport `json:"responseStrategies"`
	SakugaQueryCompare  animeDetailSakugaQueryComparison  `json:"sakugaQueryCompare"`
}

type animeDetailProfileCounts struct {
	StudioCount    int  `json:"studioCount"`
	GenreCount     int  `json:"genreCount"`
	TagCount       int  `json:"tagCount"`
	StaffCount     int  `json:"staffCount"`
	SakugaCount    int  `json:"sakugaCount"`
	SimilarOpCount int  `json:"similarOpCount"`
	AnimeOpCount   int  `json:"animeOpCount"`
	HasAxisVector  bool `json:"hasAxisVector"`
}

type animeMetadataComparison struct {
	Separate durationSummary `json:"separate"`
	Combined durationSummary `json:"combined"`
}

type animeDetailResponseStrategyReport struct {
	CurrentDetailOnly            animeDetailResponseStrategy `json:"currentDetailOnly"`
	CurrentDetailPlusSakugaPage1 animeDetailResponseStrategy `json:"currentDetailPlusSakugaPage1"`
	SimulatedLegacyInline96      animeDetailResponseStrategy `json:"simulatedLegacyInline96"`
	SimulatedLegacyInlineFull    animeDetailResponseStrategy `json:"simulatedLegacyInlineFull"`
}

type animeDetailResponseStrategy struct {
	ResponseBytes int             `json:"responseBytes"`
	Timings       durationSummary `json:"timings"`
}

type animeDetailSakugaQueryComparison struct {
	CurrentCountOnly         durationSummary `json:"currentCountOnly"`
	CurrentPaginatedPage1    durationSummary `json:"currentPaginatedPage1"`
	SimulatedLegacyInline96  durationSummary `json:"simulatedLegacyInline96"`
	SimulatedLegacyInlineAll durationSummary `json:"simulatedLegacyInlineAll"`
}

type animeSakugaLegacyPost struct {
	PostID     int     `json:"postId"`
	FileURL    string  `json:"fileUrl"`
	PreviewURL *string `json:"previewUrl"`
	FileExt    *string `json:"fileExt"`
	Rating     *string `json:"rating"`
}

type legacyAnimeRow struct {
	Title, TitleJA, TitleNative, TitleRomaji, TitleEnglish *string
	AnilistID                                              int
	Type, CoverImage, CoverImageExtraLarge                 *string
	CoverImageLarge, CoverImageMedium, CoverImageColor     *string
	BannerImage                                            *string
	Episodes, Duration, SeasonYear                         *int
	Season, Format, Status                                 *string
	AverageScore, MeanScore                                *int
	Description, Source, CountryOfOrigin                   *string
	IsAdult                                                *bool
	Synonyms                                               []string
	UpdatedAt, KeyframeLink                                *string
	MalID                                                  *int
	SakugabooruTag                                         *string
	WikipediaEn, WikipediaJa, WikipediaProductionHTML      *string
	WikidataQID, LivechartID, TvdbID                       *string
	TmdbMovieID, TmdbTvID                                  *string
	TrailerID, TrailerSite, TrailerThumbnail               *string
	FranchiseID                                            *int
	FranchiseTitle                                         *string
}

type legacyAnimeStudioItem struct {
	Name string `json:"name"`
}

type legacyAnimeTagItem struct {
	Name     string  `json:"name"`
	Category *string `json:"category"`
	Rank     *int    `json:"rank"`
}

type legacyAnimeStaffPerson struct {
	StaffID            int      `json:"staffId"`
	NameEn             *string  `json:"nameEn"`
	NameJa             *string  `json:"nameJa"`
	Image              *string  `json:"image"`
	PrimaryOccupations []string `json:"primaryOccupations"`
}

type legacyAnimeStaffItem struct {
	Staff  legacyAnimeStaffPerson `json:"staff"`
	Role   *[]string              `json:"role"`
	Weight *float64               `json:"weight"`
}

type legacyAnimeSimilarOpItem struct {
	OpNumber             int     `json:"opNumber"`
	SimilarOpNumber      int     `json:"similarOpNumber"`
	SimilarTitleOp       string  `json:"similarTitleOp"`
	AnilistID            int     `json:"anilistId"`
	Title                string  `json:"title"`
	CoverImageLarge      *string `json:"coverImageLarge"`
	CoverImageExtraLarge *string `json:"coverImageExtraLarge"`
	Similarity           float64 `json:"similarity"`
	AverageScore         *int    `json:"averageScore"`
	Format               *string `json:"format"`
	SeasonYear           *int    `json:"seasonYear"`
}

type legacyAnimeOwnOpItem struct {
	OpNumber int    `json:"opNumber"`
	TitleOp  string `json:"titleOp"`
}

type legacyAnimeFranchiseRef struct {
	ID    int     `json:"id"`
	Title *string `json:"title"`
}

type legacyAnimeDetailData struct {
	Title                   *string                    `json:"title"`
	TitleJA                 *string                    `json:"titleJa"`
	TitleNative             *string                    `json:"titleNative"`
	TitleRomaji             *string                    `json:"titleRomaji"`
	TitleEnglish            *string                    `json:"titleEnglish"`
	AnilistID               int                        `json:"anilistId"`
	Type                    *string                    `json:"type"`
	CoverImage              *string                    `json:"coverImage"`
	CoverImageExtraLarge    *string                    `json:"coverImageExtraLarge"`
	CoverImageLarge         *string                    `json:"coverImageLarge"`
	CoverImageMedium        *string                    `json:"coverImageMedium"`
	CoverImageColor         *string                    `json:"coverImageColor"`
	BannerImage             *string                    `json:"bannerImage"`
	Episodes                *int                       `json:"episodes"`
	Duration                *int                       `json:"duration"`
	SeasonYear              *int                       `json:"seasonYear"`
	Season                  *string                    `json:"season"`
	Format                  *string                    `json:"format"`
	Status                  *string                    `json:"status"`
	AverageScore            *int                       `json:"averageScore"`
	MeanScore               *int                       `json:"meanScore"`
	Description             *string                    `json:"description"`
	Source                  *string                    `json:"source"`
	CountryOfOrigin         *string                    `json:"countryOfOrigin"`
	IsAdult                 *bool                      `json:"isAdult"`
	Synonyms                []string                   `json:"synonyms"`
	UpdatedAt               *string                    `json:"updatedAt"`
	KeyframeLink            *string                    `json:"keyframeLink"`
	MalID                   *int                       `json:"malId"`
	TrailerID               *string                    `json:"trailerId"`
	TrailerSite             *string                    `json:"trailerSite"`
	TrailerThumbnail        *string                    `json:"trailerThumbnail"`
	Studios                 []legacyAnimeStudioItem    `json:"studios"`
	Genres                  []string                   `json:"genres"`
	Tags                    []legacyAnimeTagItem       `json:"tags"`
	Staff                   []legacyAnimeStaffItem     `json:"staff"`
	SakugabooruTag          *string                    `json:"sakugabooruTag"`
	WikipediaEn             *string                    `json:"wikipediaEn"`
	WikipediaJa             *string                    `json:"wikipediaJa"`
	WikipediaProductionHTML *string                    `json:"wikipediaProductionHtml"`
	WikidataQID             *string                    `json:"wikidataQid"`
	LivechartID             *string                    `json:"livechartId"`
	TvdbID                  *string                    `json:"tvdbId"`
	TmdbMovieID             *string                    `json:"tmdbMovieId"`
	TmdbTvID                *string                    `json:"tmdbTvId"`
	SakugabooruPosts        []animeSakugaLegacyPost    `json:"sakugabooruPosts"`
	SimilarOps              []legacyAnimeSimilarOpItem `json:"similarOps"`
	AnimeOps                []legacyAnimeOwnOpItem     `json:"animeOps"`
	Franchise               *legacyAnimeFranchiseRef   `json:"franchise"`
	AxisVector              json.RawMessage            `json:"axisVector"`
}

type legacyAnimeDetailResponse struct {
	Success bool                  `json:"success"`
	Data    legacyAnimeDetailData `json:"data"`
}

// BenchmarkAnimeDetails runs an internal benchmark of anime detail requests for IDs 1..100.
func (h *Handler) BenchmarkAnimeDetails(w http.ResponseWriter, r *http.Request) {
	if h.PG == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Postgres not available")
		return
	}

	startID := httputil.QueryInt(r, "startId", 1)
	endID := httputil.QueryInt(r, "endId", 100)
	if startID < 1 {
		startID = 1
	}
	if endID < startID {
		endID = startID
	}
	concurrency := httputil.QueryInt(r, "concurrency", 8)
	if concurrency < 1 {
		concurrency = 1
	}
	jobLogger, runID := newOpLogger(r.Context(), "benchmark_anime_details")
	jobLogger.Info("started", "start_id", startID, "end_id", endID, "concurrency", concurrency)

	handler := anime.NewHandler(h.PG, nil)
	ids := make(chan int)
	results := make(chan animeBenchmarkRun, endID-startID+1)
	var wg sync.WaitGroup

	start := time.Now()
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for animeID := range ids {
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/anime/%d", animeID), nil).WithContext(r.Context())
				rctx := chi.NewRouteContext()
				rctx.URLParams.Add("id", strconv.Itoa(animeID))
				req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

				rec := httptest.NewRecorder()
				reqStart := time.Now()
				handler.GetByID(rec, req)
				results <- animeBenchmarkRun{
					id:       animeID,
					status:   rec.Code,
					duration: time.Since(reqStart),
				}
			}
		}()
	}

	go func() {
		for animeID := startID; animeID <= endID; animeID++ {
			ids <- animeID
		}
		close(ids)
		wg.Wait()
		close(results)
	}()

	summary := animeDetailBenchmarkSummary{
		StartID:          startID,
		EndID:            endID,
		Concurrency:      concurrency,
		Statuses:         make(map[string]int),
		SlowestSuccesses: make([]animeBenchmarkID, 0, 5),
	}

	foundDurations := make([]time.Duration, 0, endID-startID+1)
	foundRuns := make([]animeBenchmarkRun, 0, endID-startID+1)
	var totalFoundDuration time.Duration

	for result := range results {
		summary.RequestCount++
		summary.Statuses[strconv.Itoa(result.status)]++

		switch result.status {
		case http.StatusOK:
			summary.SuccessCount++
			totalFoundDuration += result.duration
			foundDurations = append(foundDurations, result.duration)
			foundRuns = append(foundRuns, result)
		case http.StatusNotFound:
			summary.NotFoundCount++
		default:
			summary.ErrorCount++
		}
	}

	summary.DurationMs = durationMs(time.Since(start))
	if len(foundDurations) > 0 {
		sort.Slice(foundDurations, func(i, j int) bool { return foundDurations[i] < foundDurations[j] })
		summary.SuccessAvgMs = durationMs(totalFoundDuration) / float64(len(foundDurations))
		summary.SuccessP50Ms = percentileDurationMs(foundDurations, 0.50)
		summary.SuccessP95Ms = percentileDurationMs(foundDurations, 0.95)
		summary.SuccessMaxMs = durationMs(foundDurations[len(foundDurations)-1])

		sort.Slice(foundRuns, func(i, j int) bool { return foundRuns[i].duration > foundRuns[j].duration })
		limit := 5
		if len(foundRuns) < limit {
			limit = len(foundRuns)
		}
		for i := 0; i < limit; i++ {
			summary.SlowestSuccesses = append(summary.SlowestSuccesses, animeBenchmarkID{
				AnimeID:    foundRuns[i].id,
				Status:     foundRuns[i].status,
				DurationMs: durationMs(foundRuns[i].duration),
			})
		}
	}

	jobLogger.Info("completed",
		"duration_ms", time.Since(start).Milliseconds(),
		"request_count", summary.RequestCount,
		"success_count", summary.SuccessCount,
		"not_found_count", summary.NotFoundCount,
		"error_count", summary.ErrorCount,
	)
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"runId":      runID,
		"durationMs": time.Since(start).Milliseconds(),
		"data":       summary,
	})
}

// BenchmarkAnimeDetail benchmarks one anime detail response repeatedly.
func (h *Handler) BenchmarkAnimeDetail(w http.ResponseWriter, r *http.Request) {
	if h.PG == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Postgres not available")
		return
	}

	animeID := httputil.QueryInt(r, "id", 0)
	if animeID <= 0 {
		httputil.Error(w, http.StatusBadRequest, "id is required")
		return
	}
	runs := httputil.QueryInt(r, "runs", 10)
	if runs < 1 {
		runs = 1
	}
	jobLogger, runID := newOpLogger(r.Context(), "benchmark_anime_detail")
	jobLogger.Info("started", "anime_id", animeID, "run_count", runs)

	handler := anime.NewHandler(h.PG, nil)
	statuses := make(map[string]int)
	durations := make([]time.Duration, 0, runs)
	start := time.Now()
	summary := animeDetailSingleBenchmark{
		AnimeID:  animeID,
		RunCount: runs,
		Statuses: statuses,
	}

	for i := 0; i < runs; i++ {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/anime/%d", animeID), nil).WithContext(r.Context())
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", strconv.Itoa(animeID))
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

		rec := httptest.NewRecorder()
		reqStart := time.Now()
		handler.GetByID(rec, req)
		elapsed := time.Since(reqStart)
		durations = append(durations, elapsed)
		statuses[strconv.Itoa(rec.Code)]++

		switch rec.Code {
		case http.StatusOK:
			summary.SuccessCount++
		case http.StatusNotFound:
			summary.NotFoundCount++
		default:
			summary.ErrorCount++
		}
	}

	summary.DurationMs = durationMs(time.Since(start))
	summary.Timings = summarizeDurations(durations)
	jobLogger.Info("completed",
		"duration_ms", time.Since(start).Milliseconds(),
		"anime_id", animeID,
		"run_count", runs,
		"success_count", summary.SuccessCount,
		"not_found_count", summary.NotFoundCount,
		"error_count", summary.ErrorCount,
	)

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"runId":      runID,
		"durationMs": time.Since(start).Milliseconds(),
		"data":       summary,
	})
}

// BenchmarkAnimeDetailConcurrent benchmarks one anime detail response with concurrent overlap.
func (h *Handler) BenchmarkAnimeDetailConcurrent(w http.ResponseWriter, r *http.Request) {
	if h.PG == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Postgres not available")
		return
	}

	animeID := httputil.QueryInt(r, "id", 0)
	if animeID <= 0 {
		httputil.Error(w, http.StatusBadRequest, "id is required")
		return
	}
	runs := httputil.QueryInt(r, "runs", 20)
	if runs < 1 {
		runs = 1
	}
	concurrency := httputil.QueryInt(r, "concurrency", 8)
	if concurrency < 1 {
		concurrency = 1
	}
	jobLogger, runID := newOpLogger(r.Context(), "benchmark_anime_detail_concurrent")
	jobLogger.Info("started", "anime_id", animeID, "run_count", runs, "concurrency", concurrency)

	handler := anime.NewHandler(h.PG, nil)
	work := make(chan int)
	results := make(chan animeBenchmarkRun, runs)
	var wg sync.WaitGroup

	start := time.Now()
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range work {
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/anime/%d", animeID), nil).WithContext(r.Context())
				rctx := chi.NewRouteContext()
				rctx.URLParams.Add("id", strconv.Itoa(animeID))
				req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

				rec := httptest.NewRecorder()
				reqStart := time.Now()
				handler.GetByID(rec, req)
				results <- animeBenchmarkRun{
					id:       animeID,
					status:   rec.Code,
					duration: time.Since(reqStart),
				}
			}
		}()
	}

	go func() {
		for i := 0; i < runs; i++ {
			work <- i
		}
		close(work)
		wg.Wait()
		close(results)
	}()

	statuses := make(map[string]int)
	durations := make([]time.Duration, 0, runs)
	summary := animeDetailSingleBenchmark{
		AnimeID:     animeID,
		RunCount:    runs,
		Concurrency: concurrency,
		Statuses:    statuses,
	}

	for result := range results {
		durations = append(durations, result.duration)
		statuses[strconv.Itoa(result.status)]++

		switch result.status {
		case http.StatusOK:
			summary.SuccessCount++
		case http.StatusNotFound:
			summary.NotFoundCount++
		default:
			summary.ErrorCount++
		}
	}

	summary.DurationMs = durationMs(time.Since(start))
	summary.Timings = summarizeDurations(durations)
	jobLogger.Info("completed",
		"duration_ms", time.Since(start).Milliseconds(),
		"anime_id", animeID,
		"run_count", runs,
		"concurrency", concurrency,
		"success_count", summary.SuccessCount,
		"not_found_count", summary.NotFoundCount,
		"error_count", summary.ErrorCount,
	)

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"runId":      runID,
		"durationMs": time.Since(start).Milliseconds(),
		"data":       summary,
	})
}

// ProfileAnimeDetail profiles the individual anime detail subqueries for one anime ID.
func (h *Handler) ProfileAnimeDetail(w http.ResponseWriter, r *http.Request) {
	if h.PG == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Postgres not available")
		return
	}

	animeID := httputil.QueryInt(r, "id", 0)
	if animeID <= 0 {
		httputil.Error(w, http.StatusBadRequest, "id is required")
		return
	}
	runs := httputil.QueryInt(r, "runs", 5)
	if runs < 1 {
		runs = 1
	}
	jobLogger, runID := newOpLogger(r.Context(), "profile_anime_detail")
	start := time.Now()
	jobLogger.Info("started", "anime_id", animeID, "run_count", runs)

	ctx := r.Context()
	internalID, err := lookupAnimeInternalID(ctx, h.PG, animeID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		httputil.DBError(w, err, "profile anime detail")
		return
	}

	sections := map[string][]time.Duration{
		"main":                {},
		"studios":             {},
		"genres":              {},
		"tags":                {},
		"staff":               {},
		"sakuga":              {},
		"similarOps":          {},
		"animeOps":            {},
		"axisVector":          {},
		"metadataSeparate":    {},
		"metadataCombined":    {},
		"opsSeparate":         {},
		"opsCombined":         {},
		"lightweightSeparate": {},
		"lightweightCombined": {},
		"serialTotal":         {},
		"parallelEstimate":    {},
	}

	var counts animeDetailProfileCounts
	for i := 0; i < runs; i++ {
		mainDur, err := profileMainQuery(ctx, h.PG, animeID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail main query")
			return
		}
		sections["main"] = append(sections["main"], mainDur)

		studiosDur, studiosCount, err := profileStudiosQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail studios query")
			return
		}
		sections["studios"] = append(sections["studios"], studiosDur)

		genresDur, genresCount, err := profileGenresQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail genres query")
			return
		}
		sections["genres"] = append(sections["genres"], genresDur)

		tagsDur, tagsCount, err := profileTagsQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail tags query")
			return
		}
		sections["tags"] = append(sections["tags"], tagsDur)

		staffDur, staffCount, err := profileStaffQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail staff query")
			return
		}
		sections["staff"] = append(sections["staff"], staffDur)

		sakugaDur, sakugaCount, err := profileSakugaQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail sakuga query")
			return
		}
		sections["sakuga"] = append(sections["sakuga"], sakugaDur)

		similarDur, similarCount, err := profileSimilarOpsQuery(ctx, h.PG, animeID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail similar ops query")
			return
		}
		sections["similarOps"] = append(sections["similarOps"], similarDur)

		animeOpsDur, animeOpsCount, err := profileAnimeOpsQuery(ctx, h.PG, animeID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail anime ops query")
			return
		}
		sections["animeOps"] = append(sections["animeOps"], animeOpsDur)

		axisDur, axisPresent, err := profileAxisVectorQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile anime detail axis vector query")
			return
		}
		sections["axisVector"] = append(sections["axisVector"], axisDur)

		separateMeta := studiosDur + genresDur + tagsDur
		sections["metadataSeparate"] = append(sections["metadataSeparate"], separateMeta)

		combinedMetaDur, err := profileCombinedMetadataQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile combined metadata query")
			return
		}
		sections["metadataCombined"] = append(sections["metadataCombined"], combinedMetaDur)

		opsSeparate := similarDur + animeOpsDur
		sections["opsSeparate"] = append(sections["opsSeparate"], opsSeparate)

		combinedOpsDur, err := profileCombinedOpsQuery(ctx, h.PG, animeID)
		if err != nil {
			httputil.DBError(w, err, "profile combined ops query")
			return
		}
		sections["opsCombined"] = append(sections["opsCombined"], combinedOpsDur)

		lightSeparate := studiosDur + genresDur + tagsDur + axisDur
		sections["lightweightSeparate"] = append(sections["lightweightSeparate"], lightSeparate)

		combinedLightDur, err := profileCombinedLightweightQuery(ctx, h.PG, internalID)
		if err != nil {
			httputil.DBError(w, err, "profile combined lightweight query")
			return
		}
		sections["lightweightCombined"] = append(sections["lightweightCombined"], combinedLightDur)

		serialTotal := mainDur + studiosDur + genresDur + tagsDur + staffDur + sakugaDur + similarDur + animeOpsDur + axisDur
		sections["serialTotal"] = append(sections["serialTotal"], serialTotal)

		parallelEstimate := mainDur + maxDuration(studiosDur+genresDur+tagsDur, staffDur, sakugaDur, similarDur+animeOpsDur, axisDur)
		sections["parallelEstimate"] = append(sections["parallelEstimate"], parallelEstimate)

		if i == 0 {
			counts = animeDetailProfileCounts{
				StudioCount:    studiosCount,
				GenreCount:     genresCount,
				TagCount:       tagsCount,
				StaffCount:     staffCount,
				SakugaCount:    sakugaCount,
				SimilarOpCount: similarCount,
				AnimeOpCount:   animeOpsCount,
				HasAxisVector:  axisPresent,
			}
		}
	}

	response := animeDetailProfileResponse{
		AnimeID:      animeID,
		InternalID:   internalID,
		RunCount:     runs,
		ResultCounts: counts,
		Sections: map[string]durationSummary{
			"main":       summarizeDurations(sections["main"]),
			"studios":    summarizeDurations(sections["studios"]),
			"genres":     summarizeDurations(sections["genres"]),
			"tags":       summarizeDurations(sections["tags"]),
			"staff":      summarizeDurations(sections["staff"]),
			"sakuga":     summarizeDurations(sections["sakuga"]),
			"similarOps": summarizeDurations(sections["similarOps"]),
			"animeOps":   summarizeDurations(sections["animeOps"]),
			"axisVector": summarizeDurations(sections["axisVector"]),
		},
		EstimatedSerialTotalMs: summarizeDurations(sections["serialTotal"]),
		EstimatedParallelMs:    summarizeDurations(sections["parallelEstimate"]),
		MetadataComparison: animeMetadataComparison{
			Separate: summarizeDurations(sections["metadataSeparate"]),
			Combined: summarizeDurations(sections["metadataCombined"]),
		},
		OpsComparison: animeMetadataComparison{
			Separate: summarizeDurations(sections["opsSeparate"]),
			Combined: summarizeDurations(sections["opsCombined"]),
		},
		LightweightComparison: animeMetadataComparison{
			Separate: summarizeDurations(sections["lightweightSeparate"]),
			Combined: summarizeDurations(sections["lightweightCombined"]),
		},
	}
	jobLogger.Info("completed", "duration_ms", time.Since(start).Milliseconds(), "anime_id", animeID, "run_count", runs)

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"runId":      runID,
		"durationMs": time.Since(start).Milliseconds(),
		"data":       response,
	})
}

// AnimeDetailReport bundles the current anime detail benchmarks, section profile, and
// simulated legacy response strategies into one payload for easier comparison.
func (h *Handler) AnimeDetailReport(w http.ResponseWriter, r *http.Request) {
	if h.PG == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Postgres not available")
		return
	}

	animeID := httputil.QueryInt(r, "id", 0)
	if animeID <= 0 {
		httputil.Error(w, http.StatusBadRequest, "id is required")
		return
	}

	serialRuns := httputil.QueryInt(r, "serialRuns", 10)
	if serialRuns < 1 {
		serialRuns = 1
	}
	concurrentRuns := httputil.QueryInt(r, "concurrentRuns", 20)
	if concurrentRuns < 1 {
		concurrentRuns = 1
	}
	concurrency := httputil.QueryInt(r, "concurrency", 8)
	if concurrency < 1 {
		concurrency = 1
	}
	profileRuns := httputil.QueryInt(r, "profileRuns", 5)
	if profileRuns < 1 {
		profileRuns = 1
	}
	strategyRuns := httputil.QueryInt(r, "strategyRuns", 3)
	if strategyRuns < 1 {
		strategyRuns = 1
	}
	jobLogger, runID := newOpLogger(r.Context(), "anime_detail_report")
	start := time.Now()
	jobLogger.Info("started",
		"anime_id", animeID,
		"serial_run_count", serialRuns,
		"concurrent_run_count", concurrentRuns,
		"concurrency", concurrency,
		"profile_run_count", profileRuns,
		"strategy_run_count", strategyRuns,
	)

	ctx := r.Context()
	internalID, err := lookupAnimeInternalID(ctx, h.PG, animeID)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		httputil.DBError(w, err, "lookup anime")
		return
	}

	serialBenchmark := h.runAnimeDetailBenchmark(r, animeID, serialRuns)
	concurrentBenchmark := h.runAnimeDetailBenchmarkConcurrent(r, animeID, concurrentRuns, concurrency)

	profile, err := h.buildAnimeDetailProfile(ctx, animeID, internalID, profileRuns)
	if err != nil {
		httputil.DBError(w, err, "build anime detail profile")
		return
	}

	strategies, sakugaCompare, err := h.buildAnimeDetailStrategyReport(r, animeID, internalID, strategyRuns)
	if err != nil {
		httputil.DBError(w, err, "build anime detail strategy report")
		return
	}

	report := animeDetailReportResponse{
		AnimeID:             animeID,
		InternalID:          internalID,
		SerialRunCount:      serialRuns,
		ConcurrentRunCount:  concurrentRuns,
		Concurrency:         concurrency,
		ProfileRunCount:     profileRuns,
		StrategyRunCount:    strategyRuns,
		SerialBenchmark:     serialBenchmark,
		ConcurrentBenchmark: concurrentBenchmark,
		Profile:             profile,
		ResponseStrategies:  strategies,
		SakugaQueryCompare:  sakugaCompare,
	}
	jobLogger.Info("completed", "duration_ms", time.Since(start).Milliseconds(), "anime_id", animeID)

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"runId":      runID,
		"durationMs": time.Since(start).Milliseconds(),
		"data":       report,
	})
}

func durationMs(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func summarizeDurations(values []time.Duration) durationSummary {
	if len(values) == 0 {
		return durationSummary{}
	}

	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	var total time.Duration
	for _, value := range sorted {
		total += value
	}

	return durationSummary{
		AvgMs: durationMs(total) / float64(len(sorted)),
		P50Ms: percentileDurationMs(sorted, 0.50),
		P95Ms: percentileDurationMs(sorted, 0.95),
		MaxMs: durationMs(sorted[len(sorted)-1]),
	}
}

func percentileDurationMs(values []time.Duration, percentile float64) float64 {
	if len(values) == 0 {
		return 0
	}
	idx := int(math.Ceil(float64(len(values))*percentile)) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(values) {
		idx = len(values) - 1
	}
	return durationMs(values[idx])
}

func maxDuration(values ...time.Duration) time.Duration {
	var max time.Duration
	for i, value := range values {
		if i == 0 || value > max {
			max = value
		}
	}
	return max
}

func lookupAnimeInternalID(ctx context.Context, pgpool sharedPG, animeID int) (int, error) {
	var internalID int
	err := pgpool.QueryRow(ctx, `SELECT id FROM anime WHERE anilist_id = $1`, animeID).Scan(&internalID)
	return internalID, err
}

type sharedPG interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func profileMainQuery(ctx context.Context, pgpool sharedPG, animeID int) (time.Duration, error) {
	start := time.Now()
	var internalID int
	err := pgpool.QueryRow(ctx, `
		SELECT a.id
		FROM anime a
		LEFT JOIN franchise f ON a.franchise_id = f.id
		WHERE a.anilist_id = $1`, animeID).Scan(&internalID)
	return time.Since(start), err
}

func profileStudiosQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT s.name FROM anime_studio ast
		JOIN studio s ON ast.studio_id = s.id
		WHERE ast.anime_id = $1 AND ast.is_main = true`, internalID)
}

func profileGenresQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT g.name FROM anime_genre ag
		JOIN genre g ON ag.genre_id = g.id
		WHERE ag.anime_id = $1`, internalID)
}

func profileTagsQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT t.name, t.category, at.rank FROM anime_tag at
		JOIN tag t ON at.tag_id = t.id
		WHERE at.anime_id = $1
		ORDER BY at.rank ASC NULLS LAST`, internalID)
}

func profileStaffQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT s.staff_id, s.name_en, s.name_ja, COALESCE(s.image_large, s.image_medium) as image,
			asf.role, asf.weight, s.primary_occupations
		FROM anime_staff asf
		JOIN staff s ON asf.staff_id = s.id
		WHERE asf.anime_id = $1
		ORDER BY asf.weight DESC NULLS LAST`, internalID)
}

func profileSakugaQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT sp.post_id, sp.file_url, sp.preview_url, sp.file_ext, sp.rating
		FROM anime_sakugabooru_post asp
		JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
		WHERE asp.anime_id = $1
			AND LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')
		ORDER BY sp.post_id DESC
		LIMIT 96`, internalID)
}

func profileSimilarOpsQuery(ctx context.Context, pgpool sharedPG, animeID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT so.op_number, so.similar_op_number, sim_emb.title_op,
			rec.anilist_id, COALESCE(NULLIF(rec.title_english,''), rec.title_romaji) as title,
			rec.cover_image_large, rec.cover_image_extra_large,
			so.similarity, rec.average_score::integer, rec.format, rec.season_year
		FROM anime_similar_op so
		JOIN anime a ON so.anime_id = a.id
		JOIN anime rec ON so.similar_anime_id = rec.id
		JOIN anime_op_embedding sim_emb ON sim_emb.anime_id = so.similar_anime_id AND sim_emb.op_number = so.similar_op_number
		WHERE a.anilist_id = $1
		ORDER BY so.op_number, so.rank`, animeID)
}

func profileAnimeOpsQuery(ctx context.Context, pgpool sharedPG, animeID int) (time.Duration, int, error) {
	return profileCountRows(ctx, pgpool, `
		SELECT e.op_number, e.title_op
		FROM anime_op_embedding e
		JOIN anime a ON e.anime_id = a.id
		WHERE a.anilist_id = $1
		ORDER BY e.op_number`, animeID)
}

func profileAxisVectorQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, bool, error) {
	start := time.Now()
	var vecJSON []byte
	err := pgpool.QueryRow(ctx, `
		SELECT dv.axis_vector FROM description_vector dv WHERE dv.anime_id = $1`,
		internalID).Scan(&vecJSON)
	if err == pgx.ErrNoRows {
		return time.Since(start), false, nil
	}
	return time.Since(start), vecJSON != nil, err
}

func profileCombinedMetadataQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, error) {
	start := time.Now()
	var studiosJSON, genresJSON, tagsJSON []byte
	err := pgpool.QueryRow(ctx, `
		SELECT
			COALESCE((
				SELECT json_agg(json_build_object('name', s.name))
				FROM anime_studio ast
				JOIN studio s ON ast.studio_id = s.id
				WHERE ast.anime_id = $1 AND ast.is_main = true
			), '[]'::json),
			COALESCE((
				SELECT json_agg(g.name)
				FROM anime_genre ag
				JOIN genre g ON ag.genre_id = g.id
				WHERE ag.anime_id = $1
			), '[]'::json),
			COALESCE((
				SELECT json_agg(
					json_build_object('name', t.name, 'category', t.category, 'rank', at.rank)
					ORDER BY at.rank ASC NULLS LAST
				)
				FROM anime_tag at
				JOIN tag t ON at.tag_id = t.id
				WHERE at.anime_id = $1
			), '[]'::json)`,
		internalID).Scan(&studiosJSON, &genresJSON, &tagsJSON)
	return time.Since(start), err
}

func profileCombinedOpsQuery(ctx context.Context, pgpool sharedPG, animeID int) (time.Duration, error) {
	start := time.Now()
	var similarJSON, ownJSON []byte
	err := pgpool.QueryRow(ctx, `
		SELECT
			COALESCE((
				SELECT json_agg(
					json_build_object(
						'opNumber', so.op_number,
						'similarOpNumber', so.similar_op_number,
						'similarTitleOp', sim_emb.title_op,
						'anilistId', rec.anilist_id,
						'title', COALESCE(NULLIF(rec.title_english,''), rec.title_romaji),
						'coverImage_large', rec.cover_image_large,
						'coverImage_extraLarge', rec.cover_image_extra_large,
						'similarity', so.similarity,
						'averageScore', rec.average_score::integer,
						'format', rec.format,
						'seasonYear', rec.season_year
					)
					ORDER BY so.op_number, so.rank
				)
				FROM anime_similar_op so
				JOIN anime a ON so.anime_id = a.id
				JOIN anime rec ON so.similar_anime_id = rec.id
				JOIN anime_op_embedding sim_emb ON sim_emb.anime_id = so.similar_anime_id AND sim_emb.op_number = so.similar_op_number
				WHERE a.anilist_id = $1
			), '[]'::json),
			COALESCE((
				SELECT json_agg(
					json_build_object('opNumber', e.op_number, 'titleOp', e.title_op)
					ORDER BY e.op_number
				)
				FROM anime_op_embedding e
				JOIN anime a ON e.anime_id = a.id
				WHERE a.anilist_id = $1
			), '[]'::json)`,
		animeID).Scan(&similarJSON, &ownJSON)
	return time.Since(start), err
}

func profileCombinedLightweightQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, error) {
	start := time.Now()
	var studiosJSON, genresJSON, tagsJSON, axisJSON []byte
	err := pgpool.QueryRow(ctx, `
		SELECT
			COALESCE((
				SELECT json_agg(json_build_object('name', s.name))
				FROM anime_studio ast
				JOIN studio s ON ast.studio_id = s.id
				WHERE ast.anime_id = $1 AND ast.is_main = true
			), '[]'::json),
			COALESCE((
				SELECT json_agg(g.name)
				FROM anime_genre ag
				JOIN genre g ON ag.genre_id = g.id
				WHERE ag.anime_id = $1
			), '[]'::json),
			COALESCE((
				SELECT json_agg(
					json_build_object('name', t.name, 'category', t.category, 'rank', at.rank)
					ORDER BY at.rank ASC NULLS LAST
				)
				FROM anime_tag at
				JOIN tag t ON at.tag_id = t.id
				WHERE at.anime_id = $1
			), '[]'::json),
			COALESCE((
				SELECT dv.axis_vector
				FROM description_vector dv
				WHERE dv.anime_id = $1
			), '{}'::jsonb)`,
		internalID).Scan(&studiosJSON, &genresJSON, &tagsJSON, &axisJSON)
	return time.Since(start), err
}

func profileCountRows(ctx context.Context, pgpool sharedPG, sql string, arg any) (time.Duration, int, error) {
	start := time.Now()
	rows, err := pgpool.Query(ctx, sql, arg)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return 0, 0, err
		}
		count++
		_ = values
	}
	if rows.Err() != nil {
		return 0, 0, rows.Err()
	}
	return time.Since(start), count, nil
}

func (h *Handler) runAnimeDetailBenchmark(r *http.Request, animeID, runs int) animeDetailSingleBenchmark {
	handler := anime.NewHandler(h.PG, nil)
	statuses := make(map[string]int)
	durations := make([]time.Duration, 0, runs)
	start := time.Now()
	summary := animeDetailSingleBenchmark{
		AnimeID:  animeID,
		RunCount: runs,
		Statuses: statuses,
	}

	for i := 0; i < runs; i++ {
		rec, elapsed := runAnimeDetailRequest(r, handler, animeID)
		durations = append(durations, elapsed)
		statuses[strconv.Itoa(rec.Code)]++

		switch rec.Code {
		case http.StatusOK:
			summary.SuccessCount++
		case http.StatusNotFound:
			summary.NotFoundCount++
		default:
			summary.ErrorCount++
		}
	}

	summary.DurationMs = durationMs(time.Since(start))
	summary.Timings = summarizeDurations(durations)
	return summary
}

func (h *Handler) runAnimeDetailBenchmarkConcurrent(r *http.Request, animeID, runs, concurrency int) animeDetailSingleBenchmark {
	handler := anime.NewHandler(h.PG, nil)
	work := make(chan int)
	results := make(chan animeBenchmarkRun, runs)
	var wg sync.WaitGroup

	start := time.Now()
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range work {
				rec, elapsed := runAnimeDetailRequest(r, handler, animeID)
				results <- animeBenchmarkRun{
					id:       animeID,
					status:   rec.Code,
					duration: elapsed,
				}
			}
		}()
	}

	go func() {
		for i := 0; i < runs; i++ {
			work <- i
		}
		close(work)
		wg.Wait()
		close(results)
	}()

	statuses := make(map[string]int)
	durations := make([]time.Duration, 0, runs)
	summary := animeDetailSingleBenchmark{
		AnimeID:     animeID,
		RunCount:    runs,
		Concurrency: concurrency,
		Statuses:    statuses,
	}

	for result := range results {
		durations = append(durations, result.duration)
		statuses[strconv.Itoa(result.status)]++

		switch result.status {
		case http.StatusOK:
			summary.SuccessCount++
		case http.StatusNotFound:
			summary.NotFoundCount++
		default:
			summary.ErrorCount++
		}
	}

	summary.DurationMs = durationMs(time.Since(start))
	summary.Timings = summarizeDurations(durations)
	return summary
}

func runAnimeDetailRequest(r *http.Request, handler *anime.Handler, animeID int) (*httptest.ResponseRecorder, time.Duration) {
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/anime/%d", animeID), nil).WithContext(r.Context())
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.Itoa(animeID))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	start := time.Now()
	handler.GetByID(rec, req)
	return rec, time.Since(start)
}

func (h *Handler) buildAnimeDetailProfile(ctx context.Context, animeID, internalID, runs int) (animeDetailProfileResponse, error) {
	sections := map[string][]time.Duration{
		"main":                {},
		"studios":             {},
		"genres":              {},
		"tags":                {},
		"staff":               {},
		"sakuga":              {},
		"similarOps":          {},
		"animeOps":            {},
		"axisVector":          {},
		"metadataSeparate":    {},
		"metadataCombined":    {},
		"opsSeparate":         {},
		"opsCombined":         {},
		"lightweightSeparate": {},
		"lightweightCombined": {},
		"serialTotal":         {},
		"parallelEstimate":    {},
	}

	var counts animeDetailProfileCounts
	for i := 0; i < runs; i++ {
		mainDur, err := profileMainQuery(ctx, h.PG, animeID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["main"] = append(sections["main"], mainDur)

		studiosDur, studiosCount, err := profileStudiosQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["studios"] = append(sections["studios"], studiosDur)

		genresDur, genresCount, err := profileGenresQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["genres"] = append(sections["genres"], genresDur)

		tagsDur, tagsCount, err := profileTagsQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["tags"] = append(sections["tags"], tagsDur)

		staffDur, staffCount, err := profileStaffQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["staff"] = append(sections["staff"], staffDur)

		sakugaDur, sakugaCount, err := profileSakugaQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["sakuga"] = append(sections["sakuga"], sakugaDur)

		similarDur, similarCount, err := profileSimilarOpsQuery(ctx, h.PG, animeID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["similarOps"] = append(sections["similarOps"], similarDur)

		animeOpsDur, animeOpsCount, err := profileAnimeOpsQuery(ctx, h.PG, animeID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["animeOps"] = append(sections["animeOps"], animeOpsDur)

		axisDur, axisPresent, err := profileAxisVectorQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["axisVector"] = append(sections["axisVector"], axisDur)

		separateMeta := studiosDur + genresDur + tagsDur
		sections["metadataSeparate"] = append(sections["metadataSeparate"], separateMeta)

		combinedMetaDur, err := profileCombinedMetadataQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["metadataCombined"] = append(sections["metadataCombined"], combinedMetaDur)

		opsSeparate := similarDur + animeOpsDur
		sections["opsSeparate"] = append(sections["opsSeparate"], opsSeparate)

		combinedOpsDur, err := profileCombinedOpsQuery(ctx, h.PG, animeID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["opsCombined"] = append(sections["opsCombined"], combinedOpsDur)

		lightSeparate := studiosDur + genresDur + tagsDur + axisDur
		sections["lightweightSeparate"] = append(sections["lightweightSeparate"], lightSeparate)

		combinedLightDur, err := profileCombinedLightweightQuery(ctx, h.PG, internalID)
		if err != nil {
			return animeDetailProfileResponse{}, err
		}
		sections["lightweightCombined"] = append(sections["lightweightCombined"], combinedLightDur)

		serialTotal := mainDur + studiosDur + genresDur + tagsDur + staffDur + sakugaDur + similarDur + animeOpsDur + axisDur
		sections["serialTotal"] = append(sections["serialTotal"], serialTotal)

		parallelEstimate := mainDur + maxDuration(studiosDur+genresDur+tagsDur, staffDur, sakugaDur, similarDur+animeOpsDur, axisDur)
		sections["parallelEstimate"] = append(sections["parallelEstimate"], parallelEstimate)

		if i == 0 {
			counts = animeDetailProfileCounts{
				StudioCount:    studiosCount,
				GenreCount:     genresCount,
				TagCount:       tagsCount,
				StaffCount:     staffCount,
				SakugaCount:    sakugaCount,
				SimilarOpCount: similarCount,
				AnimeOpCount:   animeOpsCount,
				HasAxisVector:  axisPresent,
			}
		}
	}

	return animeDetailProfileResponse{
		AnimeID:      animeID,
		InternalID:   internalID,
		RunCount:     runs,
		ResultCounts: counts,
		Sections: map[string]durationSummary{
			"main":       summarizeDurations(sections["main"]),
			"studios":    summarizeDurations(sections["studios"]),
			"genres":     summarizeDurations(sections["genres"]),
			"tags":       summarizeDurations(sections["tags"]),
			"staff":      summarizeDurations(sections["staff"]),
			"sakuga":     summarizeDurations(sections["sakuga"]),
			"similarOps": summarizeDurations(sections["similarOps"]),
			"animeOps":   summarizeDurations(sections["animeOps"]),
			"axisVector": summarizeDurations(sections["axisVector"]),
		},
		EstimatedSerialTotalMs: summarizeDurations(sections["serialTotal"]),
		EstimatedParallelMs:    summarizeDurations(sections["parallelEstimate"]),
		MetadataComparison: animeMetadataComparison{
			Separate: summarizeDurations(sections["metadataSeparate"]),
			Combined: summarizeDurations(sections["metadataCombined"]),
		},
		OpsComparison: animeMetadataComparison{
			Separate: summarizeDurations(sections["opsSeparate"]),
			Combined: summarizeDurations(sections["opsCombined"]),
		},
		LightweightComparison: animeMetadataComparison{
			Separate: summarizeDurations(sections["lightweightSeparate"]),
			Combined: summarizeDurations(sections["lightweightCombined"]),
		},
	}, nil
}

func (h *Handler) buildAnimeDetailStrategyReport(r *http.Request, animeID, internalID, runs int) (animeDetailResponseStrategyReport, animeDetailSakugaQueryComparison, error) {
	currentDetailDurations := make([]time.Duration, 0, runs)
	currentDetailPlusSakugaDurations := make([]time.Duration, 0, runs)
	legacyInline96Durations := make([]time.Duration, 0, runs)
	legacyInlineFullDurations := make([]time.Duration, 0, runs)
	sakugaCountDurations := make([]time.Duration, 0, runs)
	sakugaPageDurations := make([]time.Duration, 0, runs)
	legacySakuga96Durations := make([]time.Duration, 0, runs)
	legacySakugaFullDurations := make([]time.Duration, 0, runs)

	var currentDetailBytes int
	var currentDetailPlusSakugaBytes int
	var legacyInline96Bytes int
	var legacyInlineFullBytes int

	for i := 0; i < runs; i++ {
		payload, renderDur, err := h.renderCurrentAnimeDetailPayload(r, animeID)
		if err != nil {
			return animeDetailResponseStrategyReport{}, animeDetailSakugaQueryComparison{}, err
		}
		currentDetailDurations = append(currentDetailDurations, renderDur)
		if i == 0 {
			currentDetailBytes = len(payload)
		}

		countDur, _, err := profileStoredSakugaCountFieldQuery(r.Context(), h.PG, internalID)
		if err != nil {
			return animeDetailResponseStrategyReport{}, animeDetailSakugaQueryComparison{}, err
		}
		sakugaCountDurations = append(sakugaCountDurations, countDur)

		pageBody, pageDur, err := h.renderAnimeSakugaPage(r, animeID, 1, 24)
		if err != nil {
			return animeDetailResponseStrategyReport{}, animeDetailSakugaQueryComparison{}, err
		}
		currentDetailPlusSakugaDurations = append(currentDetailPlusSakugaDurations, renderDur+pageDur)
		sakugaPageDurations = append(sakugaPageDurations, pageDur)
		if i == 0 {
			currentDetailPlusSakugaBytes = len(payload) + len(pageBody)
		}

		legacy96Body, legacy96Dur, legacy96QueryDur, err := h.renderLegacyAnimeDetailPayload(r.Context(), animeID, 96)
		if err != nil {
			return animeDetailResponseStrategyReport{}, animeDetailSakugaQueryComparison{}, err
		}
		legacyInline96Durations = append(legacyInline96Durations, legacy96Dur)
		legacySakuga96Durations = append(legacySakuga96Durations, legacy96QueryDur)
		if i == 0 {
			legacyInline96Bytes = len(legacy96Body)
		}

		legacyFullBody, legacyFullDur, legacyFullQueryDur, err := h.renderLegacyAnimeDetailPayload(r.Context(), animeID, 0)
		if err != nil {
			return animeDetailResponseStrategyReport{}, animeDetailSakugaQueryComparison{}, err
		}
		legacyInlineFullDurations = append(legacyInlineFullDurations, legacyFullDur)
		legacySakugaFullDurations = append(legacySakugaFullDurations, legacyFullQueryDur)
		if i == 0 {
			legacyInlineFullBytes = len(legacyFullBody)
		}
	}

	return animeDetailResponseStrategyReport{
			CurrentDetailOnly: animeDetailResponseStrategy{
				ResponseBytes: currentDetailBytes,
				Timings:       summarizeDurations(currentDetailDurations),
			},
			CurrentDetailPlusSakugaPage1: animeDetailResponseStrategy{
				ResponseBytes: currentDetailPlusSakugaBytes,
				Timings:       summarizeDurations(currentDetailPlusSakugaDurations),
			},
			SimulatedLegacyInline96: animeDetailResponseStrategy{
				ResponseBytes: legacyInline96Bytes,
				Timings:       summarizeDurations(legacyInline96Durations),
			},
			SimulatedLegacyInlineFull: animeDetailResponseStrategy{
				ResponseBytes: legacyInlineFullBytes,
				Timings:       summarizeDurations(legacyInlineFullDurations),
			},
		}, animeDetailSakugaQueryComparison{
			CurrentCountOnly:         summarizeDurations(sakugaCountDurations),
			CurrentPaginatedPage1:    summarizeDurations(sakugaPageDurations),
			SimulatedLegacyInline96:  summarizeDurations(legacySakuga96Durations),
			SimulatedLegacyInlineAll: summarizeDurations(legacySakugaFullDurations),
		}, nil
}

func (h *Handler) renderCurrentAnimeDetailPayload(r *http.Request, animeID int) ([]byte, time.Duration, error) {
	handler := anime.NewHandler(h.PG, nil)
	rec, elapsed := runAnimeDetailRequest(r, handler, animeID)
	if rec.Code != http.StatusOK {
		return nil, elapsed, fmt.Errorf("current anime detail returned status %d", rec.Code)
	}
	return rec.Body.Bytes(), elapsed, nil
}

func (h *Handler) renderAnimeSakugaPage(r *http.Request, animeID, page, limit int) ([]byte, time.Duration, error) {
	handler := anime.NewHandler(h.PG, nil)
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/anime/%d/sakuga?page=%d&limit=%d", animeID, page, limit), nil).WithContext(r.Context())
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.Itoa(animeID))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	start := time.Now()
	handler.Sakuga(rec, req)
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		return nil, elapsed, fmt.Errorf("anime sakuga returned status %d", rec.Code)
	}
	return rec.Body.Bytes(), elapsed, nil
}

func (h *Handler) renderLegacyAnimeDetailPayload(ctx context.Context, animeID, sakugaLimit int) ([]byte, time.Duration, time.Duration, error) {
	start := time.Now()

	var row legacyAnimeRow
	var internalID int
	err := h.PG.QueryRow(ctx, `
		SELECT
			a.id,
			a.title, a.title_ja, a.title_native, a.title_romaji, a.title_english,
			a.anilist_id, a.type, a.cover_image, a.cover_image_extra_large,
			a.cover_image_large, a.cover_image_medium, a.cover_image_color,
			a.banner_image, a.episodes, a.duration, a.season_year, a.season,
			a.format, a.status, a.average_score::integer, a.mean_score::integer,
			a.description, a.source, a.country_of_origin, a.is_adult, a.synonyms,
			a.updated_at, a.keyframe_link, a.mal_id, a.sakugabooru_tag,
			a.wikipedia_en, a.wikipedia_ja, a.wikipedia_production_html,
			a.wikidata_qid, a.livechart_id, a.tvdb_id, a.tmdb_movie_id, a.tmdb_tv_id,
			a.trailer_id, a.trailer_site, a.trailer_thumbnail,
			f.id, f.title
		FROM anime a
		LEFT JOIN franchise f ON a.franchise_id = f.id
		WHERE a.anilist_id = $1`, animeID).Scan(
		&internalID,
		&row.Title, &row.TitleJA, &row.TitleNative, &row.TitleRomaji, &row.TitleEnglish,
		&row.AnilistID, &row.Type, &row.CoverImage, &row.CoverImageExtraLarge,
		&row.CoverImageLarge, &row.CoverImageMedium, &row.CoverImageColor,
		&row.BannerImage, &row.Episodes, &row.Duration, &row.SeasonYear, &row.Season,
		&row.Format, &row.Status, &row.AverageScore, &row.MeanScore,
		&row.Description, &row.Source, &row.CountryOfOrigin, &row.IsAdult, &row.Synonyms,
		&row.UpdatedAt, &row.KeyframeLink, &row.MalID, &row.SakugabooruTag,
		&row.WikipediaEn, &row.WikipediaJa, &row.WikipediaProductionHTML,
		&row.WikidataQID, &row.LivechartID, &row.TvdbID, &row.TmdbMovieID, &row.TmdbTvID,
		&row.TrailerID, &row.TrailerSite, &row.TrailerThumbnail,
		&row.FranchiseID, &row.FranchiseTitle,
	)
	if err != nil {
		return nil, 0, 0, err
	}

	type studiosResult struct {
		data []legacyAnimeStudioItem
		err  error
	}
	type genresResult struct {
		data []string
		err  error
	}
	type tagsResult struct {
		data []legacyAnimeTagItem
		err  error
	}
	type staffResult struct {
		data []legacyAnimeStaffItem
		err  error
	}
	type sakuResult struct {
		data      []animeSakugaLegacyPost
		queryTime time.Duration
		err       error
	}
	type similarOpsResult struct {
		data   []legacyAnimeSimilarOpItem
		ownOps []legacyAnimeOwnOpItem
		err    error
	}
	type axisVectorResult struct {
		data json.RawMessage
	}

	studiosCh := make(chan studiosResult, 1)
	genresCh := make(chan genresResult, 1)
	tagsCh := make(chan tagsResult, 1)
	staffCh := make(chan staffResult, 1)
	sakuCh := make(chan sakuResult, 1)
	similarOpsCh := make(chan similarOpsResult, 1)
	axisVecCh := make(chan axisVectorResult, 1)

	go func() {
		var vecJSON []byte
		err := h.PG.QueryRow(ctx, `
			SELECT dv.axis_vector FROM description_vector dv WHERE dv.anime_id = $1`,
			internalID).Scan(&vecJSON)
		if err != nil || vecJSON == nil {
			axisVecCh <- axisVectorResult{}
			return
		}
		axisVecCh <- axisVectorResult{data: vecJSON}
	}()

	go func() {
		rows, err := h.PG.Query(ctx, `
			SELECT s.name FROM anime_studio ast
			JOIN studio s ON ast.studio_id = s.id
			WHERE ast.anime_id = $1 AND ast.is_main = true`, internalID)
		if err != nil {
			studiosCh <- studiosResult{err: err}
			return
		}
		defer rows.Close()
		studios := make([]legacyAnimeStudioItem, 0)
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			studios = append(studios, legacyAnimeStudioItem{Name: name})
		}
		studiosCh <- studiosResult{data: studios}
	}()

	go func() {
		rows, err := h.PG.Query(ctx, `
			SELECT g.name FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = $1`, internalID)
		if err != nil {
			genresCh <- genresResult{err: err}
			return
		}
		defer rows.Close()
		genres := make([]string, 0)
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			genres = append(genres, name)
		}
		genresCh <- genresResult{data: genres}
	}()

	go func() {
		rows, err := h.PG.Query(ctx, `
			SELECT t.name, t.category, at.rank FROM anime_tag at
			JOIN tag t ON at.tag_id = t.id
			WHERE at.anime_id = $1
			ORDER BY at.rank ASC NULLS LAST`, internalID)
		if err != nil {
			tagsCh <- tagsResult{err: err}
			return
		}
		defer rows.Close()
		tags := make([]legacyAnimeTagItem, 0)
		for rows.Next() {
			var name string
			var category *string
			var rank *int
			_ = rows.Scan(&name, &category, &rank)
			tags = append(tags, legacyAnimeTagItem{Name: name, Category: category, Rank: rank})
		}
		tagsCh <- tagsResult{data: tags}
	}()

	go func() {
		rows, err := h.PG.Query(ctx, `
			SELECT s.staff_id, s.name_en, s.name_ja, COALESCE(s.image_large, s.image_medium) as image,
				asf.role, asf.weight, s.primary_occupations
			FROM anime_staff asf
			JOIN staff s ON asf.staff_id = s.id
			WHERE asf.anime_id = $1
			ORDER BY asf.weight DESC NULLS LAST`, internalID)
		if err != nil {
			staffCh <- staffResult{err: err}
			return
		}
		defer rows.Close()
		staff := make([]legacyAnimeStaffItem, 0)
		for rows.Next() {
			var staffID int
			var nameEn, nameJa, image *string
			var role *[]string
			var weight *float64
			var occupations *[]string
			if err := rows.Scan(&staffID, &nameEn, &nameJa, &image, &role, &weight, &occupations); err != nil {
				continue
			}
			var occ []string
			if occupations != nil {
				occ = *occupations
			}
			staff = append(staff, legacyAnimeStaffItem{
				Staff: legacyAnimeStaffPerson{
					StaffID:            staffID,
					NameEn:             nameEn,
					NameJa:             nameJa,
					Image:              image,
					PrimaryOccupations: occ,
				},
				Role:   role,
				Weight: weight,
			})
		}
		staffCh <- staffResult{data: staff}
	}()

	go func() {
		queryStart := time.Now()
		posts, err := loadLegacySakugaPosts(ctx, h.PG, internalID, sakugaLimit)
		sakuCh <- sakuResult{
			data:      posts,
			queryTime: time.Since(queryStart),
			err:       err,
		}
	}()

	go func() {
		rows, err := h.PG.Query(ctx, `
			SELECT so.op_number, so.similar_op_number, sim_emb.title_op,
				rec.anilist_id, COALESCE(NULLIF(rec.title_english,''), rec.title_romaji) as title,
				rec.cover_image_large, rec.cover_image_extra_large,
				so.similarity, rec.average_score::integer, rec.format, rec.season_year
			FROM anime_similar_op so
			JOIN anime a ON so.anime_id = a.id
			JOIN anime rec ON so.similar_anime_id = rec.id
			JOIN anime_op_embedding sim_emb ON sim_emb.anime_id = so.similar_anime_id AND sim_emb.op_number = so.similar_op_number
			WHERE a.anilist_id = $1
			ORDER BY so.op_number, so.rank`, animeID)
		if err != nil {
			similarOpsCh <- similarOpsResult{err: err}
			return
		}
		defer rows.Close()
		ops := make([]legacyAnimeSimilarOpItem, 0)
		for rows.Next() {
			var opNumber, similarOpNumber, recAnilistID int
			var title, similarTitleOP string
			var coverLarge, coverExtraLarge *string
			var similarity float64
			var avgScore *int
			var format *string
			var seasonYear *int
			if err := rows.Scan(&opNumber, &similarOpNumber, &similarTitleOP, &recAnilistID, &title,
				&coverLarge, &coverExtraLarge, &similarity, &avgScore, &format, &seasonYear); err != nil {
				continue
			}
			ops = append(ops, legacyAnimeSimilarOpItem{
				OpNumber:             opNumber,
				SimilarOpNumber:      similarOpNumber,
				SimilarTitleOp:       similarTitleOP,
				AnilistID:            recAnilistID,
				Title:                title,
				CoverImageLarge:      coverLarge,
				CoverImageExtraLarge: coverExtraLarge,
				Similarity:           similarity,
				AverageScore:         avgScore,
				Format:               format,
				SeasonYear:           seasonYear,
			})
		}

		ownOps := make([]legacyAnimeOwnOpItem, 0)
		ownRows, ownErr := h.PG.Query(ctx, `
			SELECT e.op_number, e.title_op
			FROM anime_op_embedding e
			JOIN anime a ON e.anime_id = a.id
			WHERE a.anilist_id = $1
			ORDER BY e.op_number`, animeID)
		if ownErr == nil {
			defer ownRows.Close()
			for ownRows.Next() {
				var opNum int
				var titleOP string
				if err := ownRows.Scan(&opNum, &titleOP); err == nil {
					ownOps = append(ownOps, legacyAnimeOwnOpItem{
						OpNumber: opNum,
						TitleOp:  titleOP,
					})
				}
			}
		}
		similarOpsCh <- similarOpsResult{data: ops, ownOps: ownOps}
	}()

	studiosRes := <-studiosCh
	genresRes := <-genresCh
	tagsRes := <-tagsCh
	staffRes := <-staffCh
	sakuRes := <-sakuCh
	similarOpsRes := <-similarOpsCh
	axisVecRes := <-axisVecCh

	if studiosRes.err != nil {
		return nil, 0, 0, studiosRes.err
	}
	if genresRes.err != nil {
		return nil, 0, 0, genresRes.err
	}
	if tagsRes.err != nil {
		return nil, 0, 0, tagsRes.err
	}
	if staffRes.err != nil {
		return nil, 0, 0, staffRes.err
	}
	if sakuRes.err != nil {
		return nil, 0, 0, sakuRes.err
	}
	if similarOpsRes.err != nil {
		return nil, 0, 0, similarOpsRes.err
	}

	synonyms := row.Synonyms
	if synonyms == nil {
		synonyms = []string{}
	}

	var franchise *legacyAnimeFranchiseRef
	if row.FranchiseID != nil {
		franchise = &legacyAnimeFranchiseRef{ID: *row.FranchiseID, Title: row.FranchiseTitle}
	}

	resp := legacyAnimeDetailResponse{
		Success: true,
		Data: legacyAnimeDetailData{
			Title:                   row.Title,
			TitleJA:                 row.TitleJA,
			TitleNative:             row.TitleNative,
			TitleRomaji:             row.TitleRomaji,
			TitleEnglish:            row.TitleEnglish,
			AnilistID:               row.AnilistID,
			Type:                    row.Type,
			CoverImage:              row.CoverImage,
			CoverImageExtraLarge:    row.CoverImageExtraLarge,
			CoverImageLarge:         row.CoverImageLarge,
			CoverImageMedium:        row.CoverImageMedium,
			CoverImageColor:         row.CoverImageColor,
			BannerImage:             row.BannerImage,
			Episodes:                row.Episodes,
			Duration:                row.Duration,
			SeasonYear:              row.SeasonYear,
			Season:                  row.Season,
			Format:                  row.Format,
			Status:                  row.Status,
			AverageScore:            row.AverageScore,
			MeanScore:               row.MeanScore,
			Description:             row.Description,
			Source:                  row.Source,
			CountryOfOrigin:         row.CountryOfOrigin,
			IsAdult:                 row.IsAdult,
			Synonyms:                synonyms,
			UpdatedAt:               row.UpdatedAt,
			KeyframeLink:            row.KeyframeLink,
			MalID:                   row.MalID,
			TrailerID:               row.TrailerID,
			TrailerSite:             row.TrailerSite,
			TrailerThumbnail:        row.TrailerThumbnail,
			Studios:                 studiosRes.data,
			Genres:                  genresRes.data,
			Tags:                    tagsRes.data,
			Staff:                   staffRes.data,
			SakugabooruTag:          row.SakugabooruTag,
			WikipediaEn:             row.WikipediaEn,
			WikipediaJa:             row.WikipediaJa,
			WikipediaProductionHTML: row.WikipediaProductionHTML,
			WikidataQID:             row.WikidataQID,
			LivechartID:             row.LivechartID,
			TvdbID:                  row.TvdbID,
			TmdbMovieID:             row.TmdbMovieID,
			TmdbTvID:                row.TmdbTvID,
			SakugabooruPosts:        sakuRes.data,
			SimilarOps:              similarOpsRes.data,
			AnimeOps:                similarOpsRes.ownOps,
			Franchise:               franchise,
			AxisVector:              axisVecRes.data,
		},
	}

	body, err := json.Marshal(resp)
	if err != nil {
		return nil, 0, 0, err
	}
	return body, time.Since(start), sakuRes.queryTime, nil
}

func loadLegacySakugaPosts(ctx context.Context, pgpool sharedPG, internalID, limit int) ([]animeSakugaLegacyPost, error) {
	sql := `
		SELECT sp.post_id, sp.file_url, sp.preview_url, sp.source, sp.file_ext, sp.rating
		FROM anime_sakugabooru_post asp
		JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
		WHERE asp.anime_id = $1
			AND LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')
		ORDER BY sp.post_id DESC`

	var (
		rows pgx.Rows
		err  error
	)
	if limit > 0 {
		rows, err = pgpool.Query(ctx, sql+"\nLIMIT $2", internalID, limit)
	} else {
		rows, err = pgpool.Query(ctx, sql, internalID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts := make([]animeSakugaLegacyPost, 0, max(24, limit))
	for rows.Next() {
		var item animeSakugaLegacyPost
		if err := rows.Scan(&item.PostID, &item.FileURL, &item.PreviewURL, &item.FileExt, &item.Rating); err != nil {
			return nil, err
		}
		posts = append(posts, item)
	}
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	if posts == nil {
		posts = []animeSakugaLegacyPost{}
	}
	return posts, nil
}

func profileStoredSakugaCountFieldQuery(ctx context.Context, pgpool sharedPG, internalID int) (time.Duration, int, error) {
	start := time.Now()
	var count int
	err := pgpool.QueryRow(ctx, `
		SELECT COALESCE(sakugabooru_clip_count, 0)
		FROM anime
		WHERE id = $1`,
		internalID).Scan(&count)
	return time.Since(start), count, err
}

// SetupGINIndexes creates GIN indexes for fast genre/tag/studio filtering.
func (h *Handler) SetupGINIndexes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "setup_gin_indexes")

	jobLogger.Info("started")

	results := []string{}

	// 1. Add columns if they don't exist.
	columns := []struct{ name, typ string }{
		{"genre_names", "TEXT[]"},
		{"tag_names", "TEXT[]"},
		{"studio_names", "TEXT[]"},
	}
	for _, col := range columns {
		_, err := h.PG.Exec(ctx, fmt.Sprintf("ALTER TABLE anime ADD COLUMN IF NOT EXISTS %s %s", col.name, col.typ))
		if err != nil {
			jobLogger.Error("add column failed", "column", col.name, "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to add column %s: %v", col.name, err))
			return
		}
		results = append(results, fmt.Sprintf("Added column %s", col.name))
	}

	// 2. Create GIN indexes.
	indexes := []struct{ name, column string }{
		{"idx_anime_genre_names_gin", "genre_names"},
		{"idx_anime_tag_names_gin", "tag_names"},
		{"idx_anime_studio_names_gin", "studio_names"},
	}
	for _, idx := range indexes {
		_, err := h.PG.Exec(ctx, fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON anime USING gin (%s)", idx.name, idx.column))
		if err != nil {
			jobLogger.Error("create index failed", "index", idx.name, "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create index %s: %v", idx.name, err))
			return
		}
		results = append(results, fmt.Sprintf("Created index %s", idx.name))
	}

	// 3. Create trigger functions.
	triggerFunctions := []string{
		`CREATE OR REPLACE FUNCTION refresh_anime_genre_names(p_anime_id INTEGER)
		RETURNS VOID AS $$
		DECLARE
			v_names text[];
		BEGIN
			SELECT array_agg(g.name ORDER BY g.name) INTO v_names
			FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = p_anime_id;

			UPDATE anime SET
				genre_names = v_names,
				is_adult = COALESCE(is_adult, false) OR (v_names && ARRAY['Ecchi','Hentai'])
			WHERE id = p_anime_id;
		END;
		$$ LANGUAGE plpgsql`,

		`CREATE OR REPLACE FUNCTION sync_anime_genre_names()
		RETURNS TRIGGER AS $$
		BEGIN
			IF TG_OP = 'INSERT' OR TG_OP = 'UPDATE' THEN
				PERFORM refresh_anime_genre_names(NEW.anime_id);
				RETURN NEW;
			ELSIF TG_OP = 'DELETE' THEN
				PERFORM refresh_anime_genre_names(OLD.anime_id);
				RETURN OLD;
			END IF;
		END;
		$$ LANGUAGE plpgsql`,

		`CREATE OR REPLACE FUNCTION refresh_anime_tag_names(p_anime_id INTEGER)
		RETURNS VOID AS $$
		BEGIN
			UPDATE anime SET tag_names = (
				SELECT array_agg(t.name ORDER BY t.name)
				FROM anime_tag at
				JOIN tag t ON at.tag_id = t.id
				WHERE at.anime_id = p_anime_id
			)
			WHERE id = p_anime_id;
		END;
		$$ LANGUAGE plpgsql`,

		`CREATE OR REPLACE FUNCTION sync_anime_tag_names()
		RETURNS TRIGGER AS $$
		BEGIN
			IF TG_OP = 'INSERT' OR TG_OP = 'UPDATE' THEN
				PERFORM refresh_anime_tag_names(NEW.anime_id);
				RETURN NEW;
			ELSIF TG_OP = 'DELETE' THEN
				PERFORM refresh_anime_tag_names(OLD.anime_id);
				RETURN OLD;
			END IF;
		END;
		$$ LANGUAGE plpgsql`,

		`CREATE OR REPLACE FUNCTION refresh_anime_studio_names(p_anime_id INTEGER)
		RETURNS VOID AS $$
		BEGIN
			UPDATE anime SET studio_names = (
				SELECT array_agg(s.name ORDER BY s.name)
				FROM anime_studio ast
				JOIN studio s ON ast.studio_id = s.id
				WHERE ast.anime_id = p_anime_id
			)
			WHERE id = p_anime_id;
		END;
		$$ LANGUAGE plpgsql`,

		`CREATE OR REPLACE FUNCTION sync_anime_studio_names()
		RETURNS TRIGGER AS $$
		BEGIN
			IF TG_OP = 'INSERT' OR TG_OP = 'UPDATE' THEN
				PERFORM refresh_anime_studio_names(NEW.anime_id);
				RETURN NEW;
			ELSIF TG_OP = 'DELETE' THEN
				PERFORM refresh_anime_studio_names(OLD.anime_id);
				RETURN OLD;
			END IF;
		END;
		$$ LANGUAGE plpgsql`,
	}
	for _, fn := range triggerFunctions {
		if _, err := h.PG.Exec(ctx, fn); err != nil {
			jobLogger.Error("create function failed", "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create function: %v", err))
			return
		}
	}
	results = append(results, "Created/updated sync functions")

	// 4. Create triggers.
	triggers := []struct{ name, table, function string }{
		{"trigger_sync_genre_names", "anime_genre", "sync_anime_genre_names"},
		{"trigger_sync_tag_names", "anime_tag", "sync_anime_tag_names"},
		{"trigger_sync_studio_names", "anime_studio", "sync_anime_studio_names"},
	}
	for _, trig := range triggers {
		_, _ = h.PG.Exec(ctx, fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s", trig.name, trig.table))
		_, err := h.PG.Exec(ctx, fmt.Sprintf(
			"CREATE TRIGGER %s AFTER INSERT OR UPDATE OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION %s()",
			trig.name, trig.table, trig.function))
		if err != nil {
			jobLogger.Error("create trigger failed", "trigger", trig.name, "table", trig.table, "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create trigger %s: %v", trig.name, err))
			return
		}
	}
	results = append(results, "Created sync triggers")

	// 5. Populate arrays from existing data.
	populateQueries := []struct {
		label string
		sql   string
	}{
		{"genre_names", `UPDATE anime a SET genre_names = subq.names
			FROM (SELECT ag.anime_id, array_agg(g.name ORDER BY g.name) as names
				FROM anime_genre ag JOIN genre g ON ag.genre_id = g.id GROUP BY ag.anime_id) subq
			WHERE a.id = subq.anime_id`},
		{"tag_names", `UPDATE anime a SET tag_names = subq.names
			FROM (SELECT at.anime_id, array_agg(t.name ORDER BY t.name) as names
				FROM anime_tag at JOIN tag t ON at.tag_id = t.id GROUP BY at.anime_id) subq
			WHERE a.id = subq.anime_id`},
		{"studio_names", `UPDATE anime a SET studio_names = subq.names
			FROM (SELECT ast.anime_id, array_agg(s.name ORDER BY s.name) as names
				FROM anime_studio ast JOIN studio s ON ast.studio_id = s.id GROUP BY ast.anime_id) subq
			WHERE a.id = subq.anime_id`},
		{"is_adult_backfill", `UPDATE anime SET is_adult = true
			WHERE is_adult IS NOT true AND genre_names && ARRAY['Ecchi','Hentai']`},
		{"is_adult_nulls", `UPDATE anime SET is_adult = false WHERE is_adult IS NULL`},
	}

	counts := map[string]int64{}
	for _, pq := range populateQueries {
		tag, err := h.PG.Exec(ctx, pq.sql)
		if err != nil {
			jobLogger.Error("populate query failed", "label", pq.label, "error", err)
			httputil.Error(w, http.StatusInternalServerError, fmt.Sprintf("Failed to populate %s: %v", pq.label, err))
			return
		}
		counts[pq.label] = tag.RowsAffected()
		results = append(results, fmt.Sprintf("Populated %s for %d anime", pq.label, tag.RowsAffected()))
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds(), "column_count", len(columns), "index_count", len(indexes), "trigger_count", len(triggers))

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "GIN indexes set up successfully",
		"runId":      runID,
		"durationMs": duration.Milliseconds(),
		"results":    results,
		"counts": map[string]any{
			"genreCount":  counts["genre_names"],
			"tagCount":    counts["tag_names"],
			"studioCount": counts["studio_names"],
		},
	})
}

// CreateIndices creates Elasticsearch indices with autocomplete analyzers.
func (h *Handler) CreateIndices(w http.ResponseWriter, r *http.Request) {
	recreate := r.URL.Query().Get("recreate") == "true"
	jobLogger, runID := newOpLogger(r.Context(), "create_indices")
	start := time.Now()
	jobLogger.Info("started", "recreate", recreate)

	indices := []struct {
		name    string
		mapping map[string]any
	}{
		{"anime", map[string]any{"properties": map[string]any{
			"id":            map[string]any{"type": "keyword"},
			"title":         shared.ESAutocompleteText(true),
			"title_english": shared.ESAutocompleteText(false),
			"title_romaji":  shared.ESAutocompleteText(false),
			"title_native":  map[string]any{"type": "text", "fields": map[string]any{"keyword": map[string]any{"type": "keyword"}}},
			"cover_image":   map[string]any{"type": "keyword"},
			"format":        map[string]any{"type": "keyword"},
			"season_year":   map[string]any{"type": "integer"},
			"season":        map[string]any{"type": "keyword"},
			"average_score": map[string]any{"type": "float"},
		}}},
		{"staff", map[string]any{"properties": map[string]any{
			"id":      map[string]any{"type": "keyword"},
			"name":    shared.ESAutocompleteText(true),
			"name_en": shared.ESAutocompleteText(false),
			"name_ja": map[string]any{"type": "text", "fields": map[string]any{"keyword": map[string]any{"type": "keyword"}}},
			"picture": map[string]any{"type": "keyword"},
		}}},
		{"studios", map[string]any{"properties": map[string]any{
			"studio_id": map[string]any{"type": "keyword"},
			"name":      shared.ESAutocompleteText(true),
		}}},
	}

	resultMap := map[string]any{}

	for _, idx := range indices {
		result := map[string]any{"created": false, "existed": false, "error": nil}

		existsRes, err := h.ES.Indices.Exists([]string{idx.name})
		if err != nil {
			jobLogger.Error("index exists check failed", "index", idx.name, "error", err)
			result["error"] = err.Error()
			resultMap[idx.name] = result
			continue
		}
		_ = existsRes.Body.Close()

		if existsRes.StatusCode == 200 {
			result["existed"] = true
			if recreate {
				delRes, err := h.ES.Indices.Delete([]string{idx.name})
				if err != nil {
					jobLogger.Error("delete existing index failed", "index", idx.name, "error", err)
					result["error"] = err.Error()
					resultMap[idx.name] = result
					continue
				}
				_ = delRes.Body.Close()
				jobLogger.Info("deleted existing index", "index", idx.name)
			} else {
				result["error"] = "Index already exists. Use ?recreate=true to recreate."
				resultMap[idx.name] = result
				continue
			}
		}

		body := map[string]any{
			"settings": shared.ESIndexSettings,
			"mappings": idx.mapping,
		}
		bodyBytes, _ := json.Marshal(body)
		createRes, err := h.ES.Indices.Create(idx.name, h.ES.Indices.Create.WithBody(strings.NewReader(string(bodyBytes))))
		if err != nil {
			jobLogger.Error("create index request failed", "index", idx.name, "error", err)
			result["error"] = err.Error()
			resultMap[idx.name] = result
			continue
		}
		_ = createRes.Body.Close()

		if createRes.IsError() {
			result["error"] = fmt.Sprintf("ES error: %s", createRes.String())
		} else {
			result["created"] = true
			jobLogger.Info("created index", "index", idx.name)
		}
		resultMap[idx.name] = result
	}

	allCreated := true
	anyErrors := false
	for _, v := range resultMap {
		r := v.(map[string]any)
		if !r["created"].(bool) {
			allCreated = false
		}
		if r["error"] != nil {
			anyErrors = true
		}
	}

	msg := "All indices created successfully"
	if !allCreated {
		if anyErrors {
			msg = "Some indices failed to create"
		} else {
			msg = "Some indices already exist"
		}
	}

	jobLogger.Info("completed", "duration_ms", time.Since(start).Milliseconds(), "index_count", len(indices), "success", allCreated && !anyErrors)
	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    allCreated && !anyErrors,
		"message":    msg,
		"runId":      runID,
		"durationMs": time.Since(start).Milliseconds(),
		"results":    resultMap,
	})
}

// ClearDatabases drops and recreates PostgreSQL schema, deletes ES indices, resets Neo4j.
func (h *Handler) ClearDatabases(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	start := time.Now()
	jobLogger, runID := newOpLogger(ctx, "clear_databases")
	jobLogger.Info("started")

	results := map[string]any{}

	// 1. Clear PostgreSQL.
	pgErr := func() error {
		_, err := h.PG.Exec(ctx, "DROP SCHEMA public CASCADE")
		if err != nil {
			return fmt.Errorf("drop schema: %w", err)
		}
		_, err = h.PG.Exec(ctx, "CREATE SCHEMA public")
		if err != nil {
			return fmt.Errorf("create schema: %w", err)
		}
		return nil
	}()
	if pgErr != nil {
		jobLogger.Error("postgres clear failed", "error", pgErr)
		results["postgres"] = map[string]any{"success": false, "error": pgErr.Error()}
	} else {
		results["postgres"] = map[string]any{"success": true}
	}

	// 2. Clear Elasticsearch indices.
	esErr := func() error {
		for _, idx := range []string{"anime", "staff", "studios", "franchises"} {
			res, err := h.ES.Indices.Delete([]string{idx})
			if err != nil {
				return err
			}
			_ = res.Body.Close()
		}
		return nil
	}()
	if esErr != nil {
		jobLogger.Error("elasticsearch clear failed", "error", esErr)
		results["elasticsearch"] = map[string]any{"success": false, "error": esErr.Error()}
	} else {
		results["elasticsearch"] = map[string]any{"success": true}
	}

	// 3. Clear Neo4j (if available).
	if h.Neo4j != nil {
		neo4jErr := func() error {
			session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
			defer func() { _ = session.Close(ctx) }()
			_, err := session.Run(ctx, "MATCH (n) DETACH DELETE n", nil)
			return err
		}()
		if neo4jErr != nil {
			jobLogger.Error("neo4j clear failed", "error", neo4jErr)
			results["neo4j"] = map[string]any{"success": false, "error": neo4jErr.Error()}
		} else {
			results["neo4j"] = map[string]any{"success": true}
		}
	}

	duration := time.Since(start)
	jobLogger.Info("completed", "duration_ms", duration.Milliseconds())

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"message":    "Databases cleared",
		"runId":      runID,
		"durationMs": duration.Milliseconds(),
		"results":    results,
	})
}
