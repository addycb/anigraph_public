package anime

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	"anigraph/backend/internal/api/cfcache"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/api/middleware"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/personalize"
)

var logger = logging.Component("anime_api")

type Handler struct {
	pg          *pgxpool.Pool
	cf          *cfcache.Cache
	personalize *personalize.Service

	// Caches
	randomCacheMu       sync.RWMutex
	randomCache         map[string]*randomCacheEntry
	rerankCacheMu       sync.RWMutex
	rerankCache         map[string]*rerankCacheEntry
	rerankGen           map[string]uint64 // userID -> invalidation generation
	rerankSF            singleflight.Group
	lastRandomRefresh   time.Time
	filterMetaCacheMu   sync.RWMutex
	filterMetaCache     []byte // pre-encoded JSON
	filterMetaCacheTime time.Time
	filterMetaBuildMu   sync.Mutex
	genresTagsCacheMu   sync.RWMutex
	genresTagsCache     map[string][]byte // "safe" or "adult" -> pre-encoded JSON
	genresTagsCacheTime map[string]time.Time
	clustersCacheMu     sync.RWMutex
	clustersCache       map[string][]byte // "<modelVersion>:<limit>:<adult>" -> pre-encoded JSON
}

type randomCacheEntry struct {
	data      []byte // pre-encoded JSON
	timestamp time.Time
	key       string
}

// rerankCacheEntry holds a logged-in user's personalized browse ordering for a
// given filter signature so infinite-scroll pages slice a stable order rather
// than re-running the reranker per page.
type rerankCacheEntry struct {
	order     []int // anilist ids, personalized head order
	timestamp time.Time
}

func NewHandler(pg *pgxpool.Pool, cf *cfcache.Cache) *Handler {
	return &Handler{
		pg:                  pg,
		cf:                  cf,
		randomCache:         make(map[string]*randomCacheEntry),
		rerankCache:         make(map[string]*rerankCacheEntry),
		rerankGen:           make(map[string]uint64),
		genresTagsCache:     make(map[string][]byte),
		genresTagsCacheTime: make(map[string]time.Time),
	}
}

// SetPersonalize wires the interest-based reranker into the handler. Kept out of
// NewHandler so the 7 admin call sites that construct a handler with nil CF do
// not need updating; only the main router sets this.
func (h *Handler) SetPersonalize(p *personalize.Service) { h.personalize = p }

func currentSeasonOrder(now time.Time) int {
	switch now.Month() {
	case time.January, time.February, time.March:
		return 1
	case time.April, time.May, time.June:
		return 2
	case time.July, time.August, time.September:
		return 3
	default:
		return 4
	}
}

func buildReleasedOnlyCondition(now time.Time) string {
	currentDate := now.Format("2006-01-02")
	currentYear := now.Year()
	currentSeason := currentSeasonOrder(now)
	return fmt.Sprintf(`(
		(a.status IS NULL OR a.status != 'NOT_YET_RELEASED')
		AND (
			(a.start_date IS NOT NULL AND a.start_date <= '%s')
			OR (
				a.start_date IS NULL
				AND (
					a.format IN ('MANGA', 'NOVEL', 'ONE_SHOT')
					OR a.season_year IS NULL
					OR a.season_year < %d
					OR (
						a.season_year = %d
						AND CASE a.season
							WHEN 'WINTER' THEN 1
							WHEN 'SPRING' THEN 2
							WHEN 'SUMMER' THEN 3
							WHEN 'FALL' THEN 4
							ELSE 0
						END <= %d
					)
				)
			)
		)
	)`, currentDate, currentYear, currentYear, currentSeason)
}

const filterMetadataRefreshInterval = 30 * time.Minute

func (h *Handler) StartBackgroundWarmers(ctx context.Context) {
	if h.pg == nil {
		return
	}

	go func() {
		h.refreshFilterMetadata(context.Background())

		ticker := time.NewTicker(filterMetadataRefreshInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.refreshFilterMetadata(context.Background())
			}
		}
	}()
}

// GetByID handles GET /api/anime/{id} — full anime detail.
func (h *Handler) GetByID(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID")
		return
	}

	ctx := r.Context()

	// Main anime query.
	var row animeRow
	var internalID int
	err = h.pg.QueryRow(ctx, `
		SELECT
			a.id,
			COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title,
			a.title_ja, a.title_native, a.title_romaji, a.title_english,
			a.anilist_id, a.type, a.cover_image, a.cover_image_extra_large,
			a.cover_image_large, a.cover_image_medium, a.cover_image_color,
			a.banner_image, a.episodes, a.duration, a.season_year, a.season,
			a.format, a.status, a.average_score::integer, a.mean_score::integer,
			a.description, a.source, a.country_of_origin, a.is_adult, a.synonyms,
			a.updated_at, a.keyframe_link, a.mal_id, a.sakugabooru_tag, COALESCE(a.sakugabooru_clip_count, 0), COALESCE(a.op_count, 0),
			a.wikipedia_en, a.wikipedia_ja, a.wikipedia_production_html,
			a.wikidata_qid, a.livechart_id, a.notify_id, a.tvdb_id, a.tmdb_movie_id, a.tmdb_tv_id, a.tvmaze_id, a.imdb_id,
			a.anidb_id, a.ann_id, a.animeplanet_slug, a.anisearch_id, a.annict_id, a.kaize_slug, a.kitsu_id,
			a.shikimori_id, a.simkl_id, a.trakt_id, a.trakt_type, a.trakt_season,
			a.trailer_id, a.trailer_site, a.trailer_thumbnail,
			f.id, f.title
		FROM anime a
		LEFT JOIN franchise f ON a.franchise_id = f.id
		WHERE a.anilist_id = $1`, anilistID).Scan(
		&internalID,
		&row.Title, &row.TitleJA, &row.TitleNative, &row.TitleRomaji, &row.TitleEnglish,
		&row.AnilistID, &row.Type, &row.CoverImage, &row.CoverImageExtraLarge,
		&row.CoverImageLarge, &row.CoverImageMedium, &row.CoverImageColor,
		&row.BannerImage, &row.Episodes, &row.Duration, &row.SeasonYear, &row.Season,
		&row.Format, &row.Status, &row.AverageScore, &row.MeanScore,
		&row.Description, &row.Source, &row.CountryOfOrigin, &row.IsAdult, &row.Synonyms,
		&row.UpdatedAt, &row.KeyframeLink, &row.MalID, &row.SakugabooruTag, &row.SakugabooruClipCount, &row.OpCount,
		&row.WikipediaEn, &row.WikipediaJa, &row.WikipediaProductionHTML,
		&row.WikidataQID, &row.LivechartID, &row.NotifyID, &row.TvdbID, &row.TmdbMovieID, &row.TmdbTvID, &row.TvmazeID, &row.IMDbID,
		&row.AniDBID, &row.ANNID, &row.AnimePlanetSlug, &row.AniSearchID, &row.AnnictID, &row.KaizeSlug, &row.KitsuID,
		&row.ShikimoriID, &row.SimklID, &row.TraktID, &row.TraktType, &row.TraktSeason,
		&row.TrailerID, &row.TrailerSite, &row.TrailerThumbnail,
		&row.FranchiseID, &row.FranchiseTitle,
	)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		httputil.DBError(w, err, "fetch anime details")
		return
	}

	// Parallel queries for related data.
	type studiosResult struct {
		data []animeStudioItem
		err  error
	}
	type genresResult struct {
		data []string
		err  error
	}
	type tagsResult struct {
		data []animeTagItem
		err  error
	}
	type staffResult struct {
		data []animeStaffItem
		err  error
	}
	type axisVectorResult struct {
		data json.RawMessage
	}

	studiosCh := make(chan studiosResult, 1)
	genresCh := make(chan genresResult, 1)
	tagsCh := make(chan tagsResult, 1)
	staffCh := make(chan staffResult, 1)
	axisVecCh := make(chan axisVectorResult, 1)

	go func() {
		var vecJSON []byte
		err := h.pg.QueryRow(ctx, `
			SELECT dv.axis_vector FROM description_vector dv WHERE dv.anime_id = $1`,
			internalID).Scan(&vecJSON)
		if err != nil || vecJSON == nil {
			axisVecCh <- axisVectorResult{}
			return
		}
		axisVecCh <- axisVectorResult{data: vecJSON}
	}()

	go func() {
		rows, err := h.pg.Query(ctx, `
			SELECT s.name FROM anime_studio ast
			JOIN studio s ON ast.studio_id = s.id
			WHERE ast.anime_id = $1 AND ast.is_main = true`, internalID)
		if err != nil {
			studiosCh <- studiosResult{err: err}
			return
		}
		defer rows.Close()
		var studios []animeStudioItem
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			studios = append(studios, animeStudioItem{Name: name})
		}
		studiosCh <- studiosResult{data: studios}
	}()

	go func() {
		rows, err := h.pg.Query(ctx, `
			SELECT g.name FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = $1`, internalID)
		if err != nil {
			genresCh <- genresResult{err: err}
			return
		}
		defer rows.Close()
		var genres []string
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			genres = append(genres, name)
		}
		genresCh <- genresResult{data: genres}
	}()

	go func() {
		rows, err := h.pg.Query(ctx, `
			SELECT t.name, t.category, at.rank FROM anime_tag at
			JOIN tag t ON at.tag_id = t.id
			WHERE at.anime_id = $1
			ORDER BY at.rank ASC NULLS LAST`, internalID)
		if err != nil {
			tagsCh <- tagsResult{err: err}
			return
		}
		defer rows.Close()
		var tags []animeTagItem
		for rows.Next() {
			var name string
			var category *string
			var rank *int
			_ = rows.Scan(&name, &category, &rank)
			tags = append(tags, animeTagItem{Name: name, Category: category, Rank: rank})
		}
		tagsCh <- tagsResult{data: tags}
	}()

	go func() {
		rows, err := h.pg.Query(ctx, `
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
		var staff []animeStaffItem
		for rows.Next() {
			var staffID int
			var nameEn, nameJa, image *string
			var role *[]string
			var weight *float64
			var occupations *[]string
			if err := rows.Scan(&staffID, &nameEn, &nameJa, &image, &role, &weight, &occupations); err != nil {
				logger.Warn("anime staff row scan failed", "anime_id", anilistID, "staff_id", staffID, "error", err)
				continue
			}
			var occ []string
			if occupations != nil {
				occ = *occupations
			}
			staff = append(staff, animeStaffItem{
				Staff: animeStaffPerson{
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

	studiosRes := <-studiosCh
	genresRes := <-genresCh
	tagsRes := <-tagsCh
	staffRes := <-staffCh
	axisVecRes := <-axisVecCh

	if studiosRes.err != nil {
		logger.Warn("anime studios query failed", "anime_id", anilistID, "error", studiosRes.err)
	}
	if genresRes.err != nil {
		logger.Warn("anime genres query failed", "anime_id", anilistID, "error", genresRes.err)
	}
	if tagsRes.err != nil {
		logger.Warn("anime tags query failed", "anime_id", anilistID, "error", tagsRes.err)
	}
	if staffRes.err != nil {
		logger.Warn("anime staff query failed", "anime_id", anilistID, "error", staffRes.err)
	}

	studios := studiosRes.data
	if studios == nil {
		studios = []animeStudioItem{}
	}
	genres := genresRes.data
	if genres == nil {
		genres = []string{}
	}
	tags := tagsRes.data
	if tags == nil {
		tags = []animeTagItem{}
	}
	staff := staffRes.data
	if staff == nil {
		staff = []animeStaffItem{}
	}
	sakugaClipCount := row.SakugabooruClipCount
	synonyms := row.Synonyms
	if synonyms == nil {
		synonyms = []string{}
	}

	var franchise *animeFranchiseRef
	if row.FranchiseID != nil {
		franchise = &animeFranchiseRef{ID: *row.FranchiseID, Title: row.FranchiseTitle}
	}

	data := animeDetailData{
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
		Studios:                 studios,
		Genres:                  genres,
		Tags:                    tags,
		Staff:                   staff,
		SakugabooruTag:          row.SakugabooruTag,
		WikipediaEn:             row.WikipediaEn,
		WikipediaJa:             row.WikipediaJa,
		WikipediaProductionHTML: row.WikipediaProductionHTML,
		WikidataQID:             row.WikidataQID,
		LivechartID:             row.LivechartID,
		NotifyID:                row.NotifyID,
		TvdbID:                  row.TvdbID,
		TmdbMovieID:             row.TmdbMovieID,
		TmdbTvID:                row.TmdbTvID,
		TvmazeID:                row.TvmazeID,
		IMDbID:                  row.IMDbID,
		AniDBID:                 row.AniDBID,
		ANNID:                   row.ANNID,
		AnimePlanetSlug:         row.AnimePlanetSlug,
		AniSearchID:             row.AniSearchID,
		AnnictID:                row.AnnictID,
		KaizeSlug:               row.KaizeSlug,
		KitsuID:                 row.KitsuID,
		ShikimoriID:             row.ShikimoriID,
		SimklID:                 row.SimklID,
		TraktID:                 row.TraktID,
		TraktType:               row.TraktType,
		TraktSeason:             row.TraktSeason,
		SakugabooruClipCount:    sakugaClipCount,
		OpCount:                 row.OpCount,
		Franchise:               franchise,
		AxisVector:              axisVecRes.data,
	}

	httputil.JSON(w, http.StatusOK, animeDetailResponse{Success: true, Data: data})
}

// subtractStrings returns the elements of a that are not present in remove, preserving
// order. Comparison is exact (both lists are already trimmed by QueryCSV), so only true
// duplicates are dropped. The input slice is not mutated.
func subtractStrings(a, remove []string) []string {
	if len(a) == 0 || len(remove) == 0 {
		return a
	}
	skip := make(map[string]struct{}, len(remove))
	for _, s := range remove {
		skip[s] = struct{}{}
	}
	out := make([]string, 0, len(a))
	for _, s := range a {
		if _, drop := skip[s]; !drop {
			out = append(out, s)
		}
	}
	return out
}

// Popular handles GET /api/anime/popular — popular anime with sorting/filtering.
func (h *Handler) Popular(w http.ResponseWriter, r *http.Request) {
	limit := httputil.QueryInt(r, "limit", 20)
	offset := httputil.QueryInt(r, "offset", 0)
	eras := httputil.QueryStringSlice(r, "eras")
	yearMin := httputil.QueryIntPtr(r, "yearMin")
	yearMax := httputil.QueryIntPtr(r, "yearMax")
	genres := httputil.QueryCSV(r, "genres")
	tags := httputil.QueryCSV(r, "tags")
	excludeGenres := httputil.QueryCSV(r, "excludeGenres")
	excludeTags := httputil.QueryCSV(r, "excludeTags")
	// Exclude wins over include: drop any genre/tag present in both lists. Otherwise the
	// query gets contradictory "must have X" + "must not have X" conditions and silently
	// returns zero rows. The FilterPanel UI already keeps the two lists disjoint, but a
	// hand-crafted or shared URL can still send overlapping params.
	genres = subtractStrings(genres, excludeGenres)
	tags = subtractStrings(tags, excludeTags)
	includeAdult := httputil.QueryBool(r, "includeAdult")
	sort := httputil.QueryString(r, "sort", "random")
	// The as-requested sort, before any for-you -> random fallback below. Only
	// non-personalized URLs may carry a public cache header: a sort=for-you URL
	// serves different bodies per user, so it must never be cached by key.
	requestedSort := sort
	sortOrderParam := "DESC"
	if strings.ToUpper(httputil.QueryString(r, "order", "DESC")) == "ASC" {
		sortOrderParam = "ASC"
	}
	format := r.URL.Query().Get("format")
	season := r.URL.Query().Get("season")
	mediaType := r.URL.Query().Get("type")
	hasRating := httputil.QueryBool(r, "hasRating")
	releasedOnly := httputil.QueryBool(r, "releasedOnly")
	minStaff := httputil.QueryInt(r, "minStaff", 0)
	scoreMin := httputil.QueryIntPtr(r, "scoreMin")
	scoreMax := httputil.QueryIntPtr(r, "scoreMax")
	episodesMin := httputil.QueryIntPtr(r, "episodesMin")
	episodesMax := httputil.QueryIntPtr(r, "episodesMax")

	ctx := r.Context()
	var conditions []string
	var params []any
	paramIdx := 1

	// Type filter.
	if format == "" {
		switch mediaType {
		case "manga":
			conditions = append(conditions, `a.format IN ('MANGA', 'NOVEL', 'ONE_SHOT')`)
		case "anime":
			conditions = append(conditions, `a.format IN ('TV', 'MOVIE', 'OVA', 'ONA', 'SPECIAL', 'TV_SHORT', 'MUSIC')`)
		}
	}

	// Era filter.
	if len(eras) > 0 {
		var yearConds []string
		for _, era := range eras {
			switch era {
			case "pre-1960":
				yearConds = append(yearConds, "a.season_year < 1960")
			case "1960s-1980s":
				yearConds = append(yearConds, "(a.season_year >= 1960 AND a.season_year < 1990)")
			case "1990s-2000s":
				yearConds = append(yearConds, "(a.season_year >= 1990 AND a.season_year < 2010)")
			case "2010s":
				yearConds = append(yearConds, "(a.season_year >= 2010 AND a.season_year < 2020)")
			case "2020s":
				yearConds = append(yearConds, "a.season_year >= 2020")
			}
		}
		if len(yearConds) > 0 {
			conditions = append(conditions, "("+strings.Join(yearConds, " OR ")+")")
		}
	}

	if yearMin != nil {
		conditions = append(conditions, fmt.Sprintf("a.season_year IS NOT NULL AND a.season_year >= $%d", paramIdx))
		params = append(params, *yearMin)
		paramIdx++
	}
	if yearMax != nil {
		conditions = append(conditions, fmt.Sprintf("a.season_year IS NOT NULL AND a.season_year <= $%d", paramIdx))
		params = append(params, *yearMax)
		paramIdx++
	}

	// Adult filter.
	if !includeAdult {
		conditions = append(conditions, "a.is_adult = false")
		conditions = append(conditions, `NOT EXISTS (
			SELECT 1
			FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = a.id
			  AND g.name IN ('Hentai', 'Ecchi')
		)`)
	}

	// Format filter.
	if format != "" {
		conditions = append(conditions, fmt.Sprintf("a.format = $%d", paramIdx))
		params = append(params, format)
		paramIdx++
	}

	if season != "" {
		conditions = append(conditions, fmt.Sprintf("a.season = $%d", paramIdx))
		params = append(params, season)
		paramIdx++
	}

	// Score filter.
	if sort == "top" || sort == "score" || hasRating {
		conditions = append(conditions, "a.average_score IS NOT NULL")
	}
	if scoreMin != nil {
		conditions = append(conditions, fmt.Sprintf("a.average_score IS NOT NULL AND a.average_score >= $%d", paramIdx))
		params = append(params, *scoreMin)
		paramIdx++
	}
	if scoreMax != nil {
		conditions = append(conditions, fmt.Sprintf("a.average_score IS NOT NULL AND a.average_score <= $%d", paramIdx))
		params = append(params, *scoreMax)
		paramIdx++
	}
	if episodesMin != nil {
		conditions = append(conditions, fmt.Sprintf("a.episodes IS NOT NULL AND a.episodes >= $%d", paramIdx))
		params = append(params, *episodesMin)
		paramIdx++
	}
	if episodesMax != nil {
		conditions = append(conditions, fmt.Sprintf("a.episodes IS NOT NULL AND a.episodes <= $%d", paramIdx))
		params = append(params, *episodesMax)
		paramIdx++
	}

	// Genre filter (ALL must match).
	if len(genres) > 0 {
		placeholders := make([]string, len(genres))
		for i, g := range genres {
			placeholders[i] = fmt.Sprintf("$%d", paramIdx)
			params = append(params, g)
			paramIdx++
		}
		conditions = append(conditions, fmt.Sprintf(`(
			SELECT COUNT(DISTINCT g.name) FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = a.id AND g.name IN (%s)) = %d`,
			strings.Join(placeholders, ", "), len(genres)))
	}

	// Tag filter (ALL must match).
	if len(tags) > 0 {
		placeholders := make([]string, len(tags))
		for i, t := range tags {
			placeholders[i] = fmt.Sprintf("$%d", paramIdx)
			params = append(params, t)
			paramIdx++
		}
		conditions = append(conditions, fmt.Sprintf(`(
			SELECT COUNT(DISTINCT t.name) FROM anime_tag at
			JOIN tag t ON at.tag_id = t.id
			WHERE at.anime_id = a.id AND t.name IN (%s)) = %d`,
			strings.Join(placeholders, ", "), len(tags)))
	}

	// Exclude-genre filter (NONE may match).
	if len(excludeGenres) > 0 {
		placeholders := make([]string, len(excludeGenres))
		for i, g := range excludeGenres {
			placeholders[i] = fmt.Sprintf("$%d", paramIdx)
			params = append(params, g)
			paramIdx++
		}
		conditions = append(conditions, fmt.Sprintf(`NOT EXISTS (
			SELECT 1 FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = a.id AND g.name IN (%s))`,
			strings.Join(placeholders, ", ")))
	}

	// Exclude-tag filter (NONE may match).
	if len(excludeTags) > 0 {
		placeholders := make([]string, len(excludeTags))
		for i, t := range excludeTags {
			placeholders[i] = fmt.Sprintf("$%d", paramIdx)
			params = append(params, t)
			paramIdx++
		}
		conditions = append(conditions, fmt.Sprintf(`NOT EXISTS (
			SELECT 1 FROM anime_tag at
			JOIN tag t ON at.tag_id = t.id
			WHERE at.anime_id = a.id AND t.name IN (%s))`,
			strings.Join(placeholders, ", ")))
	}

	// Min staff filter. Uses the denormalized a.staff_count (maintained by the
	// trigger on anime_staff) so this is an indexed scan, not a correlated
	// COUNT(DISTINCT) subquery run per candidate row.
	if minStaff > 0 {
		conditions = append(conditions, fmt.Sprintf("a.staff_count >= $%d", paramIdx))
		params = append(params, minStaff)
		paramIdx++
	}

	// Released only filter.
	if releasedOnly {
		conditions = append(conditions, buildReleasedOnlyCondition(time.Now()))
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = "WHERE " + strings.Join(conditions, " AND ")
	}

	// Interest-based personalized browse for logged-in, eligible users. At this
	// point `params` holds only the filter params (no limit/offset yet). Falls
	// through to the standard sort below when the gate doesn't open (anon user,
	// reranker disabled, or too little signal).
	if sort == "for-you" {
		if userID := middleware.GetUserID(ctx); userID != "" {
			if h.servePersonalizedBrowse(ctx, w, userID, whereClause, params, limit, offset) {
				return
			}
		}
		sort = "random"
	}

	// Check random cache.
	if sort == "random" && limit > 1 {
		cacheKey := fmt.Sprintf("%v-%v-%v-%v-%v-%v-%v-%v-%s-%s-%s-%v-%v-%d-%v-%v-%v-%v-%d-%d",
			eras, yearMin, yearMax, genres, tags, excludeGenres, excludeTags, includeAdult, format, season, mediaType, hasRating, releasedOnly, minStaff, scoreMin, scoreMax, episodesMin, episodesMax, limit, offset)
		h.randomCacheMu.RLock()
		entry := h.randomCache[cacheKey]
		h.randomCacheMu.RUnlock()
		if entry != nil && time.Since(entry.timestamp) < time.Minute {
			if requestedSort != "for-you" {
				w.Header().Set("Cache-Control", "public, max-age=60")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(entry.data)
			return
		}
	}

	// Refresh random ranks if needed.
	if sort == "random" {
		h.refreshRandomRanks(ctx)
	}

	// Sort order.
	var orderBy string
	switch sort {
	case "top":
		orderBy = "ORDER BY a.average_score DESC NULLS LAST, a.popularity DESC NULLS LAST"
	case "new":
		orderBy = `ORDER BY a.season_year DESC NULLS LAST,
			CASE a.season WHEN 'FALL' THEN 4 WHEN 'SUMMER' THEN 3 WHEN 'SPRING' THEN 2 WHEN 'WINTER' THEN 1 ELSE 0 END DESC,
			a.popularity DESC NULLS LAST`
	case "newest-id":
		orderBy = "ORDER BY a.anilist_id DESC"
	case "score":
		orderBy = fmt.Sprintf("ORDER BY a.average_score %s NULLS LAST, a.popularity DESC NULLS LAST", sortOrderParam)
	case "year":
		orderBy = fmt.Sprintf(`ORDER BY a.season_year %s NULLS LAST,
			CASE a.season WHEN 'FALL' THEN 4 WHEN 'SUMMER' THEN 3 WHEN 'SPRING' THEN 2 WHEN 'WINTER' THEN 1 ELSE 0 END %s NULLS LAST,
			a.popularity DESC NULLS LAST`, sortOrderParam, sortOrderParam)
	case "title":
		inverted := "ASC"
		if sortOrderParam == "ASC" {
			inverted = "DESC"
		}
		orderBy = fmt.Sprintf("ORDER BY a.title %s", inverted)
	case "trending", "popular":
		orderBy = "ORDER BY a.popularity DESC NULLS LAST"
	case "most-staff":
		orderBy = "ORDER BY staff_count DESC NULLS LAST, a.average_score DESC NULLS LAST"
	default:
		orderBy = "ORDER BY a.random_rank"
	}

	// Random start for single-item requests.
	randomStartCondition := ""
	if sort == "random" && limit <= 1 {
		randomStart := rand.Float64()
		params = append(params, randomStart)
		if len(conditions) > 0 {
			randomStartCondition = fmt.Sprintf(" AND a.random_rank >= $%d", paramIdx)
		} else {
			randomStartCondition = fmt.Sprintf(" WHERE a.random_rank >= $%d", paramIdx)
		}
		paramIdx++
	}

	params = append(params, limit)
	limitParam := fmt.Sprintf("$%d", paramIdx)
	paramIdx++
	params = append(params, offset)
	offsetParam := fmt.Sprintf("$%d", paramIdx)

	needStaffCount := sort == "most-staff" || minStaff > 0
	staffCountCol := ""
	if needStaffCount {
		// Denormalized column (trigger-maintained) instead of a per-row
		// COUNT(DISTINCT) subquery.
		staffCountCol = ",\n\t\t\ta.staff_count as staff_count"
	}

	sql := fmt.Sprintf(`
		SELECT a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title, a.cover_image, a.cover_image_extra_large,
			a.cover_image_large, a.cover_image_medium, a.episodes, a.season,
			a.season_year, a.average_score::integer as average_score, a.popularity,
			a.format, a.description%s
		FROM anime a %s%s %s LIMIT %s OFFSET %s`,
		staffCountCol, whereClause, randomStartCondition, orderBy, limitParam, offsetParam)

	rows, err := h.pg.Query(ctx, sql, params...)
	if err != nil {
		httputil.DBError(w, err, "fetch anime")
		return
	}
	defer rows.Close()

	animeList := h.scanPopularRows(rows, sort, needStaffCount)

	// Wraparound for random with no results.
	if len(animeList) == 0 && randomStartCondition != "" {
		fallbackParams := append(params[:len(params)-3], params[len(params)-2:]...)
		fallbackSQL := fmt.Sprintf(`
			SELECT a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji, a.title) AS title, a.cover_image, a.cover_image_extra_large,
				a.cover_image_large, a.cover_image_medium, a.episodes, a.season,
				a.season_year, a.average_score::integer as average_score, a.popularity,
				a.format, a.description%s
			FROM anime a %s %s LIMIT %s OFFSET %s`,
			staffCountCol, whereClause, orderBy, limitParam, offsetParam)
		rows2, err := h.pg.Query(ctx, fallbackSQL, fallbackParams...)
		if err == nil {
			defer rows2.Close()
			animeList = h.scanPopularRows(rows2, sort, needStaffCount)
		}
	}

	result := map[string]any{"success": true, "data": animeList}

	// Matches the in-process random cache window; personalized URLs excluded.
	if requestedSort != "for-you" {
		w.Header().Set("Cache-Control", "public, max-age=60")
	}

	// Cache random results.
	if sort == "random" && limit > 1 {
		if encoded, err := json.Marshal(result); err == nil {
			cacheKey := fmt.Sprintf("%v-%v-%v-%v-%v-%v-%v-%v-%s-%s-%s-%v-%v-%d-%v-%v-%v-%v-%d-%d",
				eras, yearMin, yearMax, genres, tags, excludeGenres, excludeTags, includeAdult, format, season, mediaType, hasRating, releasedOnly, minStaff, scoreMin, scoreMax, episodesMin, episodesMax, limit, offset)
			h.randomCacheMu.Lock()
			h.randomCache[cacheKey] = &randomCacheEntry{data: encoded, timestamp: time.Now(), key: cacheKey}
			if len(h.randomCache) > 100 {
				h.pruneRandomCache()
			}
			h.randomCacheMu.Unlock()
		}
	}

	httputil.JSON(w, http.StatusOK, result)
}

// AdvancedSearch handles GET /api/anime/advanced-search.
func (h *Handler) AdvancedSearch(w http.ResponseWriter, r *http.Request) {
	textQuery := r.URL.Query().Get("q")
	studios := httputil.QueryCSV(r, "studios")
	genres := httputil.QueryCSV(r, "genres")
	tags := httputil.QueryCSV(r, "tags")
	formats := httputil.QueryCSV(r, "formats")
	excludeAnimeID := httputil.QueryIntPtr(r, "excludeAnimeId")
	excludeRelated := httputil.QueryCSVInts(r, "excludeRelatedAnilistIds")
	excludeFranchiseID := httputil.QueryIntPtr(r, "excludeFranchiseId")
	yearMin := httputil.QueryIntPtr(r, "yearMin")
	yearMax := httputil.QueryIntPtr(r, "yearMax")
	scoreMin := httputil.QueryIntPtr(r, "scoreMin")
	scoreMax := httputil.QueryIntPtr(r, "scoreMax")
	format := r.URL.Query().Get("format")
	season := r.URL.Query().Get("season")
	episodesMin := httputil.QueryIntPtr(r, "episodesMin")
	episodesMax := httputil.QueryIntPtr(r, "episodesMax")
	sortBy := httputil.QueryString(r, "sort", "score")
	sortOrder := httputil.QueryString(r, "order", "desc")
	mediaType := r.URL.Query().Get("type")
	includeAdult := httputil.QueryBool(r, "includeAdult")
	page := httputil.QueryInt(r, "page", 1)
	limit := httputil.QueryInt(r, "limit", 18)
	skip := (page - 1) * limit

	ctx := r.Context()
	var conditions []string
	var params []any
	paramIdx := 1

	switch mediaType {
	case "manga":
		conditions = append(conditions, `a.format IN ('MANGA', 'NOVEL', 'ONE_SHOT')`)
	case "anime":
		conditions = append(conditions, `a.format IN ('TV', 'MOVIE', 'OVA', 'ONA', 'SPECIAL', 'TV_SHORT', 'MUSIC')`)
	}

	if textQuery != "" {
		conditions = append(conditions, fmt.Sprintf(`(a.title ILIKE $%d OR a.title_english ILIKE $%d OR a.title_romaji ILIKE $%d)`, paramIdx, paramIdx, paramIdx))
		params = append(params, "%"+textQuery+"%")
		paramIdx++
	}

	if len(studios) > 0 {
		conditions = append(conditions, fmt.Sprintf("a.studio_names @> $%d", paramIdx))
		params = append(params, studios)
		paramIdx++
	}
	if len(genres) > 0 {
		conditions = append(conditions, fmt.Sprintf("a.genre_names @> $%d", paramIdx))
		params = append(params, genres)
		paramIdx++
	}
	if len(tags) > 0 {
		conditions = append(conditions, fmt.Sprintf("a.tag_names @> $%d", paramIdx))
		params = append(params, tags)
		paramIdx++
	}

	if yearMin != nil {
		conditions = append(conditions, fmt.Sprintf("a.season_year IS NOT NULL AND a.season_year >= $%d", paramIdx))
		params = append(params, *yearMin)
		paramIdx++
	}
	if yearMax != nil {
		conditions = append(conditions, fmt.Sprintf("a.season_year IS NOT NULL AND a.season_year <= $%d", paramIdx))
		params = append(params, *yearMax)
		paramIdx++
	}
	if scoreMin != nil {
		conditions = append(conditions, fmt.Sprintf("a.average_score IS NOT NULL AND a.average_score >= $%d", paramIdx))
		params = append(params, *scoreMin)
		paramIdx++
	}
	if scoreMax != nil {
		conditions = append(conditions, fmt.Sprintf("a.average_score IS NOT NULL AND a.average_score <= $%d", paramIdx))
		params = append(params, *scoreMax)
		paramIdx++
	}

	if format != "" {
		conditions = append(conditions, fmt.Sprintf("a.format = $%d", paramIdx))
		params = append(params, format)
		paramIdx++
	} else if len(formats) > 0 {
		placeholders := make([]string, len(formats))
		for i, f := range formats {
			placeholders[i] = fmt.Sprintf("$%d", paramIdx)
			params = append(params, f)
			paramIdx++
		}
		conditions = append(conditions, fmt.Sprintf("a.format IN (%s)", strings.Join(placeholders, ", ")))
	}

	if season != "" {
		conditions = append(conditions, fmt.Sprintf("a.season = $%d", paramIdx))
		params = append(params, season)
		paramIdx++
	}

	if episodesMin != nil {
		conditions = append(conditions, fmt.Sprintf("a.episodes IS NOT NULL AND a.episodes >= $%d", paramIdx))
		params = append(params, *episodesMin)
		paramIdx++
	}
	if episodesMax != nil {
		conditions = append(conditions, fmt.Sprintf("a.episodes IS NOT NULL AND a.episodes <= $%d", paramIdx))
		params = append(params, *episodesMax)
		paramIdx++
	}

	if excludeAnimeID != nil {
		conditions = append(conditions, fmt.Sprintf("a.anilist_id <> $%d", paramIdx))
		params = append(params, *excludeAnimeID)
		paramIdx++
	}
	if len(excludeRelated) > 0 {
		conditions = append(conditions, fmt.Sprintf("a.anilist_id <> ALL($%d)", paramIdx))
		params = append(params, excludeRelated)
		paramIdx++
	}
	if excludeFranchiseID != nil {
		conditions = append(conditions, fmt.Sprintf("(a.franchise_id IS NULL OR a.franchise_id <> $%d)", paramIdx))
		params = append(params, *excludeFranchiseID)
		paramIdx++
	}

	if sortBy == "year" {
		conditions = append(conditions, "a.season_year IS NOT NULL")
	}

	if !includeAdult {
		conditions = append(conditions, "a.is_adult = false")
		conditions = append(conditions, `NOT EXISTS (
			SELECT 1
			FROM anime_genre ag
			JOIN genre g ON ag.genre_id = g.id
			WHERE ag.anime_id = a.id
			  AND g.name IN ('Hentai', 'Ecchi')
		)`)
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = "WHERE " + strings.Join(conditions, " AND ")
	}

	// Sort.
	order := "DESC"
	if strings.ToUpper(sortOrder) == "ASC" {
		order = "ASC"
	}
	var orderByClause string
	switch sortBy {
	case "score":
		orderByClause = fmt.Sprintf("ORDER BY a.average_score %s NULLS LAST, a.popularity DESC NULLS LAST", order)
	case "year":
		orderByClause = fmt.Sprintf(`ORDER BY a.season_year %s NULLS LAST,
			CASE a.season WHEN 'WINTER' THEN 1 WHEN 'SPRING' THEN 2 WHEN 'SUMMER' THEN 3 WHEN 'FALL' THEN 4 ELSE 0 END %s NULLS LAST,
			a.popularity DESC NULLS LAST`, order, order)
	case "title":
		orderByClause = fmt.Sprintf("ORDER BY a.title %s", order)
	case "relevance":
		if textQuery != "" {
			params = append(params, strings.ToLower(textQuery))
			textParamIdx := paramIdx
			paramIdx++
			orderByClause = fmt.Sprintf(`ORDER BY
				CASE
					WHEN LOWER(a.title) = $%d OR LOWER(a.title_english) = $%d OR LOWER(a.title_romaji) = $%d THEN 0
					WHEN LOWER(a.title) LIKE $%d || '%%' OR LOWER(a.title_english) LIKE $%d || '%%' OR LOWER(a.title_romaji) LIKE $%d || '%%' THEN 1
					ELSE 2
				END ASC, a.average_score DESC NULLS LAST`,
				textParamIdx, textParamIdx, textParamIdx, textParamIdx, textParamIdx, textParamIdx)
		} else {
			orderByClause = "ORDER BY a.average_score DESC NULLS LAST"
		}
	default:
		orderByClause = "ORDER BY a.average_score DESC NULLS LAST"
	}

	params = append(params, limit)
	limitParam := fmt.Sprintf("$%d", paramIdx)
	paramIdx++
	params = append(params, skip)
	offsetParam := fmt.Sprintf("$%d", paramIdx)

	sql := fmt.Sprintf(`
		SELECT a.title, a.title_english, a.title_romaji, a.anilist_id,
			a.cover_image, a.cover_image_extra_large, a.cover_image_large, a.cover_image_medium,
			a.format, a.season_year, a.season, a.average_score::integer as average_score,
			a.episodes, a.description, a.popularity,
			a.studio_names as studios,
			a.genre_names as genres,
			COUNT(*) OVER() as total_count
		FROM anime a %s %s LIMIT %s OFFSET %s`, whereClause, orderByClause, limitParam, offsetParam)

	rows, err := h.pg.Query(ctx, sql, params...)
	if err != nil {
		httputil.DBError(w, err, "perform advanced search")
		return
	}
	defer rows.Close()

	var animeList []animeListItem
	var total int
	for rows.Next() {
		var title string
		var titleEn, titleRomaji, coverImage, coverImageXL, coverImageL, coverImageM *string
		var anilistID int
		var formatVal, seasonVal, description *string
		var seasonYear, averageScore, episodes, popularity *int
		var pStudioNames, pGenreNames *[]string
		var totalCount int

		if err := rows.Scan(&title, &titleEn, &titleRomaji, &anilistID,
			&coverImage, &coverImageXL, &coverImageL, &coverImageM,
			&formatVal, &seasonYear, &seasonVal, &averageScore,
			&episodes, &description, &popularity, &pStudioNames, &pGenreNames, &totalCount); err != nil {
			logger.Warn("advanced search row scan failed", "error", err)
			continue
		}
		total = totalCount

		studioNames := []string{}
		if pStudioNames != nil {
			studioNames = *pStudioNames
		}
		genreNames := []string{}
		if pGenreNames != nil {
			genreNames = *pGenreNames
		}

		animeList = append(animeList, animeListItem{
			Title:                title,
			TitleEnglish:         titleEn,
			TitleRomaji:          titleRomaji,
			AnilistID:            anilistID,
			CoverImage:           coverImage,
			CoverImageExtraLarge: coverImageXL,
			CoverImageLarge:      coverImageL,
			CoverImageMedium:     coverImageM,
			Format:               formatVal,
			SeasonYear:           seasonYear,
			Season:               seasonVal,
			AverageScore:         averageScore,
			Episodes:             episodes,
			Description:          description,
			Popularity:           popularity,
			Studios:              studioNames,
			Genres:               genreNames,
		})
	}
	if animeList == nil {
		animeList = []animeListItem{}
	}
	totalPages := int(math.Ceil(float64(total) / float64(limit)))

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"total":       total,
		"page":        page,
		"totalPages":  totalPages,
		"hasNextPage": page < totalPages,
		"hasPrevPage": page > 1,
		"data":        animeList,
	})
}

// Recommendations handles GET /api/anime/{id}/recommendations.
// Blends up to 3 signals: tag Jaccard, description similarity, and CF cluster neighbors.
func (h *Handler) Recommendations(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID format")
		return
	}

	page := httputil.QueryInt(r, "page", 1)
	limit := httputil.QueryInt(r, "limit", 24)
	ctx := r.Context()

	// Resolve anime_id from anilist_id.
	var animeID int
	err = h.pg.QueryRow(ctx, `SELECT id FROM anime WHERE anilist_id = $1`, anilistID).Scan(&animeID)
	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": true,
			"data": animeRecommendationsData{
				Recommendations: []animeRecommendationItem{},
				Pagination:      animeRecommendationPagination{Page: 1, Limit: limit},
			},
		})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "resolve anime id")
		return
	}

	// Collect scored candidates from all signals.
	type candidate struct {
		recAnimeID int
		jaccardSim float64
		descSim    float64
		clusterSim float64
		blendedSim float64
		avgScore   int
	}
	byAnimeID := map[int]*candidate{}

	getOrCreate := func(aid int) *candidate {
		if c, ok := byAnimeID[aid]; ok {
			return c
		}
		c := &candidate{recAnimeID: aid}
		byAnimeID[aid] = c
		return c
	}

	// Signal 1: Tag Jaccard (anime_recommendation).
	jRows, err := h.pg.Query(ctx, `
		SELECT ar.recommended_anime_id, ar.similarity
		FROM anime_recommendation ar
		WHERE ar.anime_id = $1
		ORDER BY ar.similarity DESC LIMIT 100`, animeID)
	if err == nil {
		defer jRows.Close()
		for jRows.Next() {
			var recID int
			var sim float64
			if jRows.Scan(&recID, &sim) == nil {
				getOrCreate(recID).jaccardSim = sim
			}
		}
	}

	// Signal 2: Description similarity (anime_similar_description).
	dRows, err := h.pg.Query(ctx, `
		SELECT asd.similar_anime_id, asd.similarity
		FROM anime_similar_description asd
		WHERE asd.anime_id = $1
		ORDER BY asd.similarity DESC LIMIT 50`, animeID)
	if err == nil {
		defer dRows.Close()
		for dRows.Next() {
			var recID int
			var sim float64
			if dRows.Scan(&recID, &sim) == nil {
				getOrCreate(recID).descSim = sim
			}
		}
	}

	// Signal 3: CF cluster neighbors (only if this specific anime has a CF embedding).
	hasCFForAnime := false
	if h.cf != nil && h.cf.Ready() {
		clusterID := h.cf.GetItemCluster(animeID)
		if clusterID >= 0 {
			hasCFForAnime = true
			neighbors := h.cf.ClusterNeighbors(clusterID, 100)
			for _, n := range neighbors {
				if n.AnimeID != animeID {
					getOrCreate(n.AnimeID).clusterSim = float64(n.Score)
				}
			}
		}
	}

	// Blend scores. Weights depend on available signals.
	for _, c := range byAnimeID {
		if hasCFForAnime {
			c.blendedSim = 0.35*c.jaccardSim + 0.30*c.descSim + 0.35*c.clusterSim
		} else {
			c.blendedSim = 0.55*c.jaccardSim + 0.45*c.descSim
		}
	}

	// Fallback: if all three signals returned zero candidates, fill in with
	// genre-overlap matches scoped to the same format and a ±10 year window.
	// Catches titles with no tags, no description, and no CF presence (e.g.
	// older manga entries) that would otherwise show an empty rail.
	if len(byAnimeID) == 0 {
		// Uses the GIN index on anime.genre_names (idx_anime_genre_names_gin)
		// via the && array-overlap operator. Faster than joining the
		// anime_genre junction table because it skips the per-candidate PK
		// lookup into anime.
		fRows, ferr := h.pg.Query(ctx, `
			WITH src AS (
				SELECT format, season_year, is_adult, genre_names
				FROM anime
				WHERE id = $1
			)
			SELECT a.id,
				cardinality(ARRAY(
					SELECT unnest(a.genre_names) INTERSECT SELECT unnest(src.genre_names)
				))::int AS overlap,
				cardinality(src.genre_names) AS src_genre_count
			FROM anime a
			CROSS JOIN src
			WHERE a.genre_names && src.genre_names
			  AND a.id <> $1
			  AND a.format IS NOT DISTINCT FROM src.format
			  AND (src.season_year IS NULL OR a.season_year IS NULL
			       OR a.season_year BETWEEN src.season_year - 10 AND src.season_year + 10)
			  AND a.is_adult IS NOT DISTINCT FROM src.is_adult
			ORDER BY overlap DESC, a.average_score DESC NULLS LAST
			LIMIT 100`, animeID)
		if ferr == nil {
			defer fRows.Close()
			for fRows.Next() {
				var recID, overlap, srcGenreCount int
				if fRows.Scan(&recID, &overlap, &srcGenreCount) == nil {
					c := getOrCreate(recID)
					if srcGenreCount > 0 {
						c.blendedSim = float64(overlap) / float64(srcGenreCount)
					} else {
						c.blendedSim = float64(overlap)
					}
				}
			}
		}
	}

	sorted := make([]*candidate, 0, len(byAnimeID))
	for _, c := range byAnimeID {
		sorted = append(sorted, c)
	}

	// Resolve franchise_id (for the per-franchise cap) and average_score (a
	// stable tiebreaker) for the full candidate set in one query, before the
	// sort and before pagination — so the cap behaves identically on every page
	// and the order is deterministic across the per-page requests.
	franchiseByID := map[int]*int{}
	if len(sorted) > 0 {
		candIDs := make([]int, len(sorted))
		for i, c := range sorted {
			candIDs[i] = c.recAnimeID
		}
		metaRows, ferr := h.pg.Query(ctx,
			`SELECT id, franchise_id, COALESCE(average_score, 0)::integer FROM anime WHERE id = ANY($1)`, candIDs)
		if ferr == nil {
			for metaRows.Next() {
				var dbID, score int
				var fid *int
				if metaRows.Scan(&dbID, &fid, &score) == nil {
					franchiseByID[dbID] = fid
					if c, ok := byAnimeID[dbID]; ok {
						c.avgScore = score
					}
				}
			}
			metaRows.Close()
		}
	}

	// Sort by blended score, breaking ties by average score then internal id.
	// The tiebreaker matters because the tag-Jaccard signal can saturate (all
	// candidates at similarity 1.0); without it sort.Slice would leave ties in
	// random map-iteration order that differs per request, so a title could
	// land on different pages across separate paginated fetches and appear
	// duplicated as the user pages through.
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.blendedSim != b.blendedSim {
			return a.blendedSim > b.blendedSim
		}
		if a.avgScore != b.avgScore {
			return a.avgScore > b.avgScore
		}
		return a.recAnimeID < b.recAnimeID
	})

	// Per-franchise cap, applied in sorted order. Primary/overflow pattern:
	// items past the franchise cap sink to the end of the sorted list rather
	// than being dropped, so the post-cap total matches the pre-cap total.
	const maxPerFranchise = 3
	if len(sorted) > 0 {
		franchiseCount := map[int]int{}
		primary := make([]*candidate, 0, len(sorted))
		overflow := make([]*candidate, 0)
		for _, c := range sorted {
			fid := franchiseByID[c.recAnimeID]
			if fid == nil {
				primary = append(primary, c)
				continue
			}
			if franchiseCount[*fid] >= maxPerFranchise {
				overflow = append(overflow, c)
				continue
			}
			franchiseCount[*fid]++
			primary = append(primary, c)
		}
		if len(overflow) > 0 {
			sorted = append(primary, overflow...)
		} else {
			sorted = primary
		}
	}

	total := len(sorted)
	totalPages := int(math.Ceil(float64(total) / float64(limit)))
	skip := (page - 1) * limit
	end := skip + limit
	if skip > len(sorted) {
		skip = len(sorted)
	}
	if end > len(sorted) {
		end = len(sorted)
	}
	pageItems := sorted[skip:end]

	// Fetch display info for the page.
	if len(pageItems) == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": true,
			"data": animeRecommendationsData{
				Recommendations: []animeRecommendationItem{},
				Pagination: animeRecommendationPagination{
					Page: page, Limit: limit, Total: total, TotalPages: totalPages,
				},
			},
		})
		return
	}

	recIDs := make([]int, len(pageItems))
	for i, c := range pageItems {
		recIDs[i] = c.recAnimeID
	}

	infoRows, err := h.pg.Query(ctx, `
		SELECT id, anilist_id, COALESCE(NULLIF(title_english, ''), title_romaji) as title,
			cover_image_large, cover_image_extra_large,
			average_score::integer as average_score, description, format, season_year
		FROM anime WHERE id = ANY($1)`, recIDs)
	if err != nil {
		httputil.DBError(w, err, "fetch recommendation details")
		return
	}
	defer infoRows.Close()

	type animeInfo struct {
		anilistID   int
		title       string
		coverL      *string
		coverXL     *string
		avgScore    *int
		description *string
		format      *string
		seasonYear  *int
	}
	infoMap := map[int]animeInfo{}
	for infoRows.Next() {
		var dbID int
		var info animeInfo
		if infoRows.Scan(&dbID, &info.anilistID, &info.title, &info.coverL, &info.coverXL,
			&info.avgScore, &info.description, &info.format, &info.seasonYear) == nil {
			infoMap[dbID] = info
		}
	}

	var recs []animeRecommendationItem
	for _, c := range pageItems {
		info, ok := infoMap[c.recAnimeID]
		if !ok {
			continue
		}
		var coverImage any
		if info.coverXL != nil {
			coverImage = *info.coverXL
		} else if info.coverL != nil {
			coverImage = *info.coverL
		}
		recs = append(recs, animeRecommendationItem{
			AnilistID:    info.anilistID,
			Title:        info.title,
			CoverImage:   coverImage,
			Similarity:   c.blendedSim,
			AverageScore: info.avgScore,
			Description:  info.description,
			Format:       info.format,
			SeasonYear:   info.seasonYear,
		})
	}
	if recs == nil {
		recs = []animeRecommendationItem{}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": animeRecommendationsData{
			Recommendations: recs,
			Pagination: animeRecommendationPagination{
				Page:       page,
				Limit:      limit,
				Total:      total,
				TotalPages: totalPages,
				HasMore:    page < totalPages,
			},
		},
	})
}

// CollaborativeRecommendations handles GET /api/anime/{id}/collaborative.
// Returns item-to-item CF matches from the cached item embeddings for the
// current anime. This powers a separate "watched by similar viewers" rail.
func (h *Handler) CollaborativeRecommendations(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID format")
		return
	}
	if h.cf == nil || !h.cf.Ready() {
		httputil.JSON(w, http.StatusOK, collaborativeRecommendationResponse{Success: true, Data: []animeRecommendationItem{}})
		return
	}

	limit := httputil.QueryInt(r, "limit", 18)
	if limit <= 0 {
		limit = 18
	}
	if limit > 50 {
		limit = 50
	}
	includeAdult := httputil.QueryBool(r, "includeAdult")
	ctx := r.Context()

	var animeID int
	err = h.pg.QueryRow(ctx, `SELECT id FROM anime WHERE anilist_id = $1`, anilistID).Scan(&animeID)
	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, collaborativeRecommendationResponse{Success: true, Data: []animeRecommendationItem{}})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "resolve anime id")
		return
	}

	itemEmb := h.cf.GetItemEmbedding(animeID)
	// Over-fetch so renderCFRecs has headroom to apply the per-franchise cap
	// (3x: enough to absorb a single dominant franchise without truncating).
	candidateN := limit * 3
	scored := h.cf.DirectItemNeighbors(animeID, candidateN)
	if len(scored) == 0 {
		if len(itemEmb) == 0 {
			httputil.JSON(w, http.StatusOK, collaborativeRecommendationResponse{Success: true, Data: []animeRecommendationItem{}})
			return
		}
		topN := h.cf.TopN(itemEmb, candidateN, map[int]bool{animeID: true})
		scored = make([]cfcache.ClusterRec, 0, len(topN))
		for _, rec := range topN {
			scored = append(scored, cfcache.ClusterRec(rec))
		}
	}
	h.renderCFRecs(w, ctx, scored, includeAdult, limit, "fetch collaborative recommendations")
}

// ModelPicks handles GET /api/anime/{id}/model-picks.
// Returns both "same shelf" (cluster) and "closest match" (direct) recs in a
// single response, with duplicates removed from the direct list.
func (h *Handler) ModelPicks(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID format")
		return
	}
	if h.cf == nil || !h.cf.Ready() {
		httputil.JSON(w, http.StatusOK, modelPicksResponse{Success: true})
		return
	}

	includeAdult := httputil.QueryBool(r, "includeAdult")
	ctx := r.Context()

	var animeID int
	err = h.pg.QueryRow(ctx, `SELECT id FROM anime WHERE anilist_id = $1`, anilistID).Scan(&animeID)
	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, modelPicksResponse{Success: true})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "resolve anime id")
		return
	}

	const (
		shelfCandidateN     = 60
		directCandidateN    = 120
		displayN            = 30
		maxPerFranchiseRail = 3
	)

	// 1. Fetch directly-related anime IDs (prequels/sequels/side-stories/etc.) — these
	// are already surfaced in the "Franchise path" rail on the anime page, so we exclude
	// them from model picks to avoid visual duplication.
	relatedIDs := make(map[int]bool)
	relRows, err := h.pg.Query(ctx, `SELECT related_anime_id FROM anime_relation WHERE anime_id = $1`, animeID)
	if err == nil {
		for relRows.Next() {
			var rid int
			if relRows.Scan(&rid) == nil {
				relatedIDs[rid] = true
			}
		}
		relRows.Close()
	}

	// 2. Over-fetch shelf recs so we have backup after filtering.
	var shelfRecs []cfcache.ClusterRec
	itemEmb := h.cf.GetItemEmbedding(animeID)
	clusterID := h.cf.GetItemCluster(animeID)
	if clusterID >= 0 && len(itemEmb) > 0 {
		topCluster := h.cf.ClusterTopN(itemEmb, clusterID, shelfCandidateN, animeID)
		shelfRecs = make([]cfcache.ClusterRec, 0, len(topCluster))
		for _, rec := range topCluster {
			shelfRecs = append(shelfRecs, cfcache.ClusterRec(rec))
		}
	}

	// 3. Over-fetch direct recs.
	directAll := h.cf.DirectItemNeighbors(animeID, directCandidateN)
	if len(directAll) == 0 && len(itemEmb) > 0 {
		topN := h.cf.TopN(itemEmb, directCandidateN, map[int]bool{animeID: true})
		directAll = make([]cfcache.ClusterRec, 0, len(topN))
		for _, rec := range topN {
			directAll = append(directAll, cfcache.ClusterRec(rec))
		}
	}

	// 4. Resolve metadata (incl. franchise_id) for all candidate IDs in one query.
	allRecs := make([]cfcache.ClusterRec, 0, len(shelfRecs)+len(directAll))
	allRecs = append(allRecs, shelfRecs...)
	allRecs = append(allRecs, directAll...)

	if len(allRecs) == 0 {
		httputil.JSON(w, http.StatusOK, modelPicksResponse{Success: true})
		return
	}

	recIDs := make([]int, 0, len(allRecs))
	for _, rec := range allRecs {
		recIDs = append(recIDs, rec.AnimeID)
	}

	infoRows, err := h.pg.Query(ctx, `
		SELECT id, anilist_id, COALESCE(NULLIF(title_english, ''), title_romaji) as title,
			cover_image_large, cover_image_extra_large,
			average_score::integer as average_score, description, format, season_year,
			franchise_id
		FROM anime
		WHERE id = ANY($1)
			AND ($2 OR (
				is_adult = false
				AND NOT EXISTS (
					SELECT 1
					FROM anime_genre ag
					JOIN genre g ON ag.genre_id = g.id
					WHERE ag.anime_id = anime.id
					  AND g.name IN ('Hentai', 'Ecchi')
				)
			))`, recIDs, includeAdult)
	if err != nil {
		httputil.DBError(w, err, "fetch model picks")
		return
	}
	defer infoRows.Close()

	type animeInfo struct {
		anilistID   int
		title       string
		coverL      *string
		coverXL     *string
		avgScore    *int
		description *string
		format      *string
		seasonYear  *int
		franchiseID *int
	}
	infoMap := map[int]animeInfo{}
	for infoRows.Next() {
		var dbID int
		var info animeInfo
		if infoRows.Scan(&dbID, &info.anilistID, &info.title, &info.coverL, &info.coverXL,
			&info.avgScore, &info.description, &info.format, &info.seasonYear, &info.franchiseID) == nil {
			infoMap[dbID] = info
		}
	}

	// 5. Apply per-rail filters: drop directly-related + cap same-franchise at 3 per rail.
	// Shelf and direct get independent caps; dedupe direct against shelf as before.
	filterRail := func(recs []cfcache.ClusterRec, skip map[int]bool) []cfcache.ClusterRec {
		out := make([]cfcache.ClusterRec, 0, displayN)
		franchiseCount := map[int]int{}
		for _, rec := range recs {
			if rec.AnimeID == animeID || relatedIDs[rec.AnimeID] || skip[rec.AnimeID] {
				continue
			}
			info, ok := infoMap[rec.AnimeID]
			if !ok {
				continue
			}
			if info.franchiseID != nil {
				if franchiseCount[*info.franchiseID] >= maxPerFranchiseRail {
					continue
				}
				franchiseCount[*info.franchiseID]++
			}
			out = append(out, rec)
			if len(out) >= displayN {
				break
			}
		}
		return out
	}

	shelfFiltered := filterRail(shelfRecs, nil)
	shelfIDs := make(map[int]bool, len(shelfFiltered))
	for _, rec := range shelfFiltered {
		shelfIDs[rec.AnimeID] = true
	}
	directFiltered := filterRail(directAll, shelfIDs)

	toItems := func(recs []cfcache.ClusterRec, clusterID *int) []animeRecommendationItem {
		items := make([]animeRecommendationItem, 0, len(recs))
		for _, rec := range recs {
			info, ok := infoMap[rec.AnimeID]
			if !ok {
				continue
			}
			var cover any
			if info.coverXL != nil {
				cover = *info.coverXL
			} else if info.coverL != nil {
				cover = *info.coverL
			}
			items = append(items, animeRecommendationItem{
				AnilistID:    info.anilistID,
				Title:        info.title,
				CoverImage:   cover,
				Similarity:   math.Round(float64(rec.Score)*1000) / 1000,
				AverageScore: info.avgScore,
				Description:  info.description,
				Format:       info.format,
				SeasonYear:   info.seasonYear,
				ClusterID:    clusterID,
			})
		}
		return items
	}

	var shelfClusterID *int
	if clusterID >= 0 {
		shelfClusterID = &clusterID
	}

	httputil.JSON(w, http.StatusOK, modelPicksResponse{
		Success: true,
		Data: modelPicksData{
			Shelf:  toItems(shelfFiltered, shelfClusterID),
			Direct: toItems(directFiltered, nil),
		},
	})
}

// Clusters handles GET /api/clusters.
func (h *Handler) Clusters(w http.ResponseWriter, r *http.Request) {
	if h.cf == nil || !h.cf.Ready() {
		httputil.JSON(w, http.StatusOK, clustersResponse{Success: true, Data: clustersData{Clusters: []clusterSummaryItem{}}})
		return
	}

	ctx := r.Context()
	includeAdult := httputil.QueryBool(r, "includeAdult")
	limit := httputil.QueryInt(r, "limit", 6)
	if limit <= 0 {
		limit = 6
	}
	if limit > 12 {
		limit = 12
	}

	// Cache by (modelVersion, limit, includeAdult): a model swap rotates the
	// version and naturally invalidates stale entries.
	cacheKey := fmt.Sprintf("%d:%d:%t", h.cf.ModelVersion(), limit, includeAdult)
	h.clustersCacheMu.RLock()
	if cached, ok := h.clustersCache[cacheKey]; ok {
		h.clustersCacheMu.RUnlock()
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(cached)
		return
	}
	h.clustersCacheMu.RUnlock()

	sizes := h.cf.ClusterSizes()
	clusterIDs := make([]int, 0, len(sizes))
	for cid := range sizes {
		clusterIDs = append(clusterIDs, cid)
	}
	sort.Ints(clusterIDs)

	// Over-fetch ~16x so the per-franchise cap below has a wide enough pool to
	// surface diverse representatives even in franchise-dominated clusters
	// (e.g. an all-Persona shelf still gets 5 distinct franchises in the top 12).
	candidateLimit := limit * 16
	if !includeAdult && candidateLimit < limit*8 {
		candidateLimit = limit * 8
	}

	allRecs := make([]cfcache.ClusterRec, 0, len(clusterIDs)*candidateLimit)
	byCluster := make(map[int][]cfcache.ClusterRec, len(clusterIDs))
	for _, cid := range clusterIDs {
		recs := h.cf.ClusterNeighbors(cid, candidateLimit)
		byCluster[cid] = recs
		allRecs = append(allRecs, recs...)
	}

	infoMap, err := h.fetchClusterAnimeInfo(ctx, allRecs, includeAdult)
	if err != nil {
		httputil.DBError(w, err, "fetch cluster summaries")
		return
	}

	const maxPerFranchise = 3
	clusters := make([]clusterSummaryItem, 0, len(clusterIDs))
	for _, cid := range clusterIDs {
		full := h.clusterRecsToItems(byCluster[cid], infoMap)
		// Primary/overflow cap: surface up to 3 per franchise first, then sink
		// the rest so we still fill `limit` when the pool is dominated by a
		// single franchise.
		franchiseCount := map[int]int{}
		primary := make([]animeRecommendationItem, 0, limit)
		overflow := make([]animeRecommendationItem, 0)
		for _, item := range full {
			if item.Franchise != nil {
				if franchiseCount[item.Franchise.ID] >= maxPerFranchise {
					overflow = append(overflow, item)
					continue
				}
				franchiseCount[item.Franchise.ID]++
			}
			primary = append(primary, item)
			if len(primary) >= limit {
				break
			}
		}
		representative := primary
		if len(representative) < limit && len(overflow) > 0 {
			need := limit - len(representative)
			if need > len(overflow) {
				need = len(overflow)
			}
			representative = append(representative, overflow[:need]...)
		}
		clusters = append(clusters, clusterSummaryItem{
			ID:             cid,
			Size:           sizes[cid],
			Representative: representative,
		})
	}

	payload, err := json.Marshal(clustersResponse{
		Success: true,
		Data: clustersData{
			ModelVersion: h.cf.ModelVersion(),
			Clusters:     clusters,
		},
	})
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "encode clusters")
		return
	}

	h.clustersCacheMu.Lock()
	if h.clustersCache == nil {
		h.clustersCache = map[string][]byte{}
	}
	h.clustersCache[cacheKey] = payload
	h.clustersCacheMu.Unlock()

	// Anonymous and keyed by model version server-side; 5 min of browser reuse
	// is well within a model swap's rollout window.
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

// ClusterDetail handles GET /api/clusters/{id}.
func (h *Handler) ClusterDetail(w http.ResponseWriter, r *http.Request) {
	if h.cf == nil || !h.cf.Ready() {
		httputil.JSON(w, http.StatusOK, clusterDetailResponse{Success: true})
		return
	}

	clusterID, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid cluster ID format")
		return
	}

	ctx := r.Context()
	includeAdult := httputil.QueryBool(r, "includeAdult")
	itemLimit := httputil.QueryInt(r, "limit", 0)
	if itemLimit < 0 {
		itemLimit = 0
	}
	itemOffset := httputil.QueryInt(r, "offset", 0)
	if itemOffset < 0 {
		itemOffset = 0
	}
	bridgeLimit := httputil.QueryInt(r, "bridgeLimit", 30)
	if bridgeLimit <= 0 {
		bridgeLimit = 30
	}
	if bridgeLimit > 60 {
		bridgeLimit = 60
	}

	sizes := h.cf.ClusterSizes()
	if _, ok := sizes[clusterID]; !ok {
		httputil.JSON(w, http.StatusNotFound, clusterDetailResponse{Success: false})
		return
	}

	// Fetch the whole cluster and filter BEFORE applying offset/limit.
	// The adult filter drops rows, so paginating the raw list would make
	// the client's offset (counted in items it received) point backwards
	// into already-served positions, duplicating titles across pages.
	// Filtering first keeps offset/limit and size in the space the client
	// actually sees.
	clusterRecs := h.cf.ClusterNeighborsRange(clusterID, 0, 0)
	// Bridges only come back on the first page.
	var bridges []cfcache.ClusterRec
	if itemOffset == 0 {
		bridges = h.cf.BridgeNeighbors(clusterID, bridgeLimit)
	}
	allRecs := make([]cfcache.ClusterRec, 0, len(clusterRecs)+len(bridges))
	allRecs = append(allRecs, clusterRecs...)
	allRecs = append(allRecs, bridges...)

	infoMap, err := h.fetchClusterAnimeInfo(ctx, allRecs, includeAdult)
	if err != nil {
		httputil.DBError(w, err, "fetch cluster detail")
		return
	}

	items, size := filterAndWindowClusterRecs(clusterRecs, infoMap, itemOffset, itemLimit)

	httputil.JSON(w, http.StatusOK, clusterDetailResponse{
		Success: true,
		Data: clusterDetailData{
			ID:           clusterID,
			Size:         size,
			ModelVersion: h.cf.ModelVersion(),
			Items:        h.clusterRecsToItems(items, infoMap),
			Bridges:      h.clusterRecsToItems(bridges, infoMap),
		},
	})
}

// renderCFRecs resolves a slice of CF cache scored items into JSON response.
// Applies a per-franchise cap (max 3 same-franchise per response) using the
// primary/overflow pattern, then trims to displayLimit.
func (h *Handler) renderCFRecs(w http.ResponseWriter, ctx context.Context, scored []cfcache.ClusterRec, includeAdult bool, displayLimit int, errLabel string) {
	if len(scored) == 0 {
		httputil.JSON(w, http.StatusOK, collaborativeRecommendationResponse{Success: true, Data: []animeRecommendationItem{}})
		return
	}

	recIDs := make([]int, 0, len(scored))
	for _, rec := range scored {
		recIDs = append(recIDs, rec.AnimeID)
	}

	infoRows, err := h.pg.Query(ctx, `
		SELECT id, anilist_id, COALESCE(NULLIF(title_english, ''), title_romaji) as title,
			cover_image_large, cover_image_extra_large,
			average_score::integer as average_score, description, format, season_year,
			franchise_id
		FROM anime
		WHERE id = ANY($1)
			AND ($2 OR (
				is_adult = false
				AND NOT EXISTS (
					SELECT 1
					FROM anime_genre ag
					JOIN genre g ON ag.genre_id = g.id
					WHERE ag.anime_id = anime.id
					  AND g.name IN ('Hentai', 'Ecchi')
				)
			))`, recIDs, includeAdult)
	if err != nil {
		httputil.DBError(w, err, errLabel)
		return
	}
	defer infoRows.Close()

	type animeInfo struct {
		anilistID   int
		title       string
		coverL      *string
		coverXL     *string
		avgScore    *int
		description *string
		format      *string
		seasonYear  *int
		franchiseID *int
	}
	infoMap := map[int]animeInfo{}
	for infoRows.Next() {
		var dbID int
		var info animeInfo
		if infoRows.Scan(&dbID, &info.anilistID, &info.title, &info.coverL, &info.coverXL,
			&info.avgScore, &info.description, &info.format, &info.seasonYear, &info.franchiseID) == nil {
			infoMap[dbID] = info
		}
	}

	const maxPerFranchise = 3
	franchiseCount := map[int]int{}
	primary := make([]animeRecommendationItem, 0, len(scored))
	overflow := make([]animeRecommendationItem, 0)
	for _, rec := range scored {
		info, ok := infoMap[rec.AnimeID]
		if !ok {
			continue
		}
		var cover any
		if info.coverXL != nil {
			cover = *info.coverXL
		} else if info.coverL != nil {
			cover = *info.coverL
		}
		item := animeRecommendationItem{
			AnilistID:    info.anilistID,
			Title:        info.title,
			CoverImage:   cover,
			Similarity:   math.Round(float64(rec.Score)*1000) / 1000,
			AverageScore: info.avgScore,
			Description:  info.description,
			Format:       info.format,
			SeasonYear:   info.seasonYear,
		}
		if info.franchiseID != nil {
			if franchiseCount[*info.franchiseID] >= maxPerFranchise {
				overflow = append(overflow, item)
				continue
			}
			franchiseCount[*info.franchiseID]++
		}
		primary = append(primary, item)
	}

	items := primary
	if len(overflow) > 0 {
		items = append(items, overflow...)
	}
	if displayLimit > 0 && len(items) > displayLimit {
		items = items[:displayLimit]
	}

	httputil.JSON(w, http.StatusOK, collaborativeRecommendationResponse{Success: true, Data: items})
}

type clusterAnimeInfo struct {
	anilistID      int
	title          string
	coverL         *string
	coverXL        *string
	avgScore       *int
	description    *string
	format         *string
	seasonYear     *int
	franchiseID    *int
	franchiseTitle *string
}

func (h *Handler) fetchClusterAnimeInfo(ctx context.Context, recs []cfcache.ClusterRec, includeAdult bool) (map[int]clusterAnimeInfo, error) {
	if len(recs) == 0 {
		return map[int]clusterAnimeInfo{}, nil
	}

	recIDs := make([]int, 0, len(recs))
	seen := make(map[int]bool, len(recs))
	for _, rec := range recs {
		if seen[rec.AnimeID] {
			continue
		}
		seen[rec.AnimeID] = true
		recIDs = append(recIDs, rec.AnimeID)
	}

	rows, err := h.pg.Query(ctx, `
		SELECT a.id, a.anilist_id, COALESCE(NULLIF(a.title_english, ''), a.title_romaji) as title,
			a.cover_image_large, a.cover_image_extra_large,
			a.average_score::integer as average_score, a.description, a.format, a.season_year,
			a.franchise_id, f.title as franchise_title
		FROM anime a
		LEFT JOIN franchise f ON a.franchise_id = f.id
		WHERE a.id = ANY($1)
			AND ($2 OR (
				a.is_adult = false
				AND NOT EXISTS (
					SELECT 1
					FROM anime_genre ag
					JOIN genre g ON ag.genre_id = g.id
					WHERE ag.anime_id = a.id
					  AND g.name IN ('Hentai', 'Ecchi')
				)
			))`, recIDs, includeAdult)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	infoMap := make(map[int]clusterAnimeInfo, len(recIDs))
	for rows.Next() {
		var dbID int
		var info clusterAnimeInfo
		if err := rows.Scan(&dbID, &info.anilistID, &info.title, &info.coverL, &info.coverXL,
			&info.avgScore, &info.description, &info.format, &info.seasonYear,
			&info.franchiseID, &info.franchiseTitle); err != nil {
			return nil, err
		}
		infoMap[dbID] = info
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return infoMap, nil
}

// filterAndWindowClusterRecs drops recs missing from infoMap (adult-filtered
// or absent from the DB), then applies offset/limit in the filtered space.
// limit <= 0 means "to the end". Returns the window and the filtered total.
func filterAndWindowClusterRecs(recs []cfcache.ClusterRec, infoMap map[int]clusterAnimeInfo, offset, limit int) ([]cfcache.ClusterRec, int) {
	filtered := make([]cfcache.ClusterRec, 0, len(recs))
	for _, rec := range recs {
		if _, ok := infoMap[rec.AnimeID]; ok {
			filtered = append(filtered, rec)
		}
	}
	size := len(filtered)

	if offset >= len(filtered) {
		return nil, size
	}
	window := filtered[offset:]
	if limit > 0 && len(window) > limit {
		window = window[:limit]
	}
	return window, size
}

func (h *Handler) clusterRecsToItems(recs []cfcache.ClusterRec, infoMap map[int]clusterAnimeInfo) []animeRecommendationItem {
	items := make([]animeRecommendationItem, 0, len(recs))
	for _, rec := range recs {
		info, ok := infoMap[rec.AnimeID]
		if !ok {
			continue
		}
		var cover any
		if info.coverXL != nil {
			cover = *info.coverXL
		} else if info.coverL != nil {
			cover = *info.coverL
		}
		clusterID := h.cf.GetItemCluster(rec.AnimeID)
		var franchise *animeFranchiseRef
		if info.franchiseID != nil {
			franchise = &animeFranchiseRef{ID: *info.franchiseID, Title: info.franchiseTitle}
		}
		items = append(items, animeRecommendationItem{
			AnilistID:    info.anilistID,
			Title:        info.title,
			CoverImage:   cover,
			Similarity:   math.Round(float64(rec.Score)*1000) / 1000,
			AverageScore: info.avgScore,
			Description:  info.description,
			Format:       info.format,
			SeasonYear:   info.seasonYear,
			ClusterID:    &clusterID,
			Franchise:    franchise,
		})
	}
	return items
}

// Relations handles GET /api/anime/{id}/relations.
func (h *Handler) Relations(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Anime ID is required")
		return
	}
	ctx := r.Context()

	var animeID int
	err = h.pg.QueryRow(ctx, "SELECT id FROM anime WHERE anilist_id = $1", anilistID).Scan(&animeID)
	if err == pgx.ErrNoRows {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": []any{}})
		return
	}
	if err != nil {
		httputil.DBError(w, err, "fetch anime relations")
		return
	}

	rows, err := h.pg.Query(ctx, `
		SELECT related.anilist_id, related.title, related.title_romaji, related.title_english,
			related.title_native, related.cover_image, related.cover_image_extra_large,
			related.cover_image_large, related.cover_image_medium, related.cover_image_color,
			related.banner_image, related.format, related.status,
			related.average_score::integer as average_score, related.season_year, related.season,
			related.episodes, related.description, ar.relation_type, ar.relation_type_rank
		FROM anime_relation ar
		JOIN anime related ON ar.related_anime_id = related.id
		WHERE ar.anime_id = $1
		ORDER BY ar.relation_type_rank ASC,
			related.season_year DESC NULLS LAST,
			CASE related.season WHEN 'FALL' THEN 4 WHEN 'SUMMER' THEN 3 WHEN 'SPRING' THEN 2 WHEN 'WINTER' THEN 1 ELSE 0 END DESC NULLS LAST`, animeID)
	if err != nil {
		httputil.DBError(w, err, "fetch anime relations")
		return
	}
	defer rows.Close()

	var relations []animeRelationItem
	for rows.Next() {
		var relAnilistID int
		var title, relationType *string
		var titleRomaji, titleEn, titleNative *string
		var coverImage, coverImageXL, coverImageL, coverImageM, coverImageColor, bannerImage *string
		var formatVal, status, seasonVal *string
		var description *string
		var averageScore, seasonYear, episodes *int
		var relationTypeRank *int

		_ = rows.Scan(&relAnilistID, &title, &titleRomaji, &titleEn, &titleNative,
			&coverImage, &coverImageXL, &coverImageL, &coverImageM, &coverImageColor,
			&bannerImage, &formatVal, &status, &averageScore, &seasonYear, &seasonVal,
			&episodes, &description, &relationType, &relationTypeRank)

		relations = append(relations, animeRelationItem{
			AnilistID:            relAnilistID,
			Title:                title,
			TitleRomaji:          titleRomaji,
			TitleEnglish:         titleEn,
			TitleNative:          titleNative,
			CoverImage:           coverImage,
			CoverImageExtraLarge: coverImageXL,
			CoverImageLarge:      coverImageL,
			CoverImageMedium:     coverImageM,
			CoverImageColor:      coverImageColor,
			BannerImage:          bannerImage,
			Format:               formatVal,
			Status:               status,
			AverageScore:         averageScore,
			SeasonYear:           seasonYear,
			Season:               seasonVal,
			Episodes:             episodes,
			Description:          description,
			RelationType:         relationType,
		})
	}
	if relations == nil {
		relations = []animeRelationItem{}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": relations})
}

// Bulk handles GET /api/anime/bulk — batch fetch anime by IDs.
func (h *Handler) Bulk(w http.ResponseWriter, r *http.Request) {
	ids := httputil.QueryCSVInts(r, "ids")
	if len(ids) == 0 {
		httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": []any{}})
		return
	}

	rows, err := h.pg.Query(r.Context(),
		"SELECT anilist_id, description FROM anime WHERE anilist_id = ANY($1::int[])", ids)
	if err != nil {
		httputil.DBError(w, err, "fetch anime")
		return
	}
	defer rows.Close()

	var data []animeBulkItem
	for rows.Next() {
		var anilistID int
		var description *string
		_ = rows.Scan(&anilistID, &description)
		data = append(data, animeBulkItem{ID: anilistID, Description: description})
	}
	if data == nil {
		data = []animeBulkItem{}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

// FilterCounts handles GET /api/anime/filter-counts.
func (h *Handler) FilterCounts(w http.ResponseWriter, r *http.Request) {
	checkStudios := httputil.QueryCSV(r, "checkStudios")
	checkGenres := httputil.QueryCSV(r, "checkGenres")
	checkTags := httputil.QueryCSV(r, "checkTags")
	excludeAnimeID := httputil.QueryIntPtr(r, "excludeAnimeId")
	mediaType := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("type")))
	if mediaType != "ANIME" && mediaType != "MANGA" {
		mediaType = ""
	}

	ctx := r.Context()
	counts := map[string]any{
		"studios": map[string]int{},
		"genres":  map[string]int{},
		"tags":    map[string]int{},
	}

	studioCounts := counts["studios"].(map[string]int)
	genreCounts := counts["genres"].(map[string]int)
	tagCounts := counts["tags"].(map[string]int)

	for _, s := range checkStudios {
		studioCounts[s] = 0
	}
	for _, g := range checkGenres {
		genreCounts[g] = 0
	}
	for _, t := range checkTags {
		tagCounts[t] = 0
	}

	countByName := func(joinTable, joinCol, lookupTable string, names []string, sink map[string]int) {
		if len(names) == 0 {
			return
		}
		placeholders := make([]string, len(names))
		params := make([]any, 0, len(names)+1)
		for i, n := range names {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
			params = append(params, n)
		}

		var query string
		if mediaType != "" {
			params = append(params, mediaType)
			query = fmt.Sprintf(`
				SELECT l.name, COUNT(DISTINCT a.id)
				FROM %s l
				LEFT JOIN %s j ON j.%s = l.id
				LEFT JOIN anime a ON a.id = j.anime_id AND a.type = $%d
				WHERE l.name IN (%s)
				GROUP BY l.name`,
				lookupTable, joinTable, joinCol, len(names)+1, strings.Join(placeholders, ", "))
		} else {
			query = fmt.Sprintf(
				"SELECT name, COALESCE(anime_count, 0) FROM %s WHERE name IN (%s)",
				lookupTable, strings.Join(placeholders, ", "))
		}

		rows, err := h.pg.Query(ctx, query, params...)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var count int
			_ = rows.Scan(&name, &count)
			sink[name] = count
		}
	}

	countByName("anime_studio", "studio_id", "studio", checkStudios, studioCounts)
	countByName("anime_genre", "genre_id", "genre", checkGenres, genreCounts)
	countByName("anime_tag", "tag_id", "tag", checkTags, tagCounts)

	// Exclude anime.
	if excludeAnimeID != nil {
		var exStudios, exGenres, exTags []string
		_ = h.pg.QueryRow(ctx, `
			SELECT
				(SELECT array_agg(s.name) FROM anime_studio ast JOIN studio s ON ast.studio_id = s.id WHERE ast.anime_id = a.id),
				(SELECT array_agg(g.name) FROM anime_genre ag JOIN genre g ON ag.genre_id = g.id WHERE ag.anime_id = a.id),
				(SELECT array_agg(t.name) FROM anime_tag at JOIN tag t ON at.tag_id = t.id WHERE at.anime_id = a.id)
			FROM anime a WHERE a.anilist_id = $1`, *excludeAnimeID).Scan(&exStudios, &exGenres, &exTags)

		for _, s := range exStudios {
			if _, ok := studioCounts[s]; ok {
				studioCounts[s] = max(0, studioCounts[s]-1)
			}
		}
		for _, g := range exGenres {
			if _, ok := genreCounts[g]; ok {
				genreCounts[g] = max(0, genreCounts[g]-1)
			}
		}
		for _, t := range exTags {
			if _, ok := tagCounts[t]; ok {
				tagCounts[t] = max(0, tagCounts[t]-1)
			}
		}
	}

	httputil.JSON(w, http.StatusOK, map[string]any{"success": true, "counts": counts})
}

// FilterMetadata handles GET /api/anime/filter-metadata — lightweight metadata for ALL anime.
func (h *Handler) FilterMetadata(w http.ResponseWriter, r *http.Request) {
	h.filterMetaCacheMu.RLock()
	cached := h.filterMetaCache
	h.filterMetaCacheMu.RUnlock()

	if cached != nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cached)
		return
	}

	// Fallback for startup races before the background warmer populates the cache.
	encoded, err := h.buildFilterMetadata(r.Context())
	if err != nil {
		logger.Error("filter metadata build failed", "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to get filter metadata")
		return
	}

	h.filterMetaCacheMu.Lock()
	h.filterMetaCache = encoded
	h.filterMetaCacheTime = time.Now()
	h.filterMetaCacheMu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(encoded)
}

func (h *Handler) refreshFilterMetadata(ctx context.Context) {
	encoded, err := h.buildFilterMetadata(ctx)
	if err != nil {
		logger.Error("filter metadata refresh failed", "error", err)
		return
	}

	h.filterMetaCacheMu.Lock()
	h.filterMetaCache = encoded
	h.filterMetaCacheTime = time.Now()
	h.filterMetaCacheMu.Unlock()
}

func (h *Handler) buildFilterMetadata(ctx context.Context) ([]byte, error) {
	h.filterMetaBuildMu.Lock()
	defer h.filterMetaBuildMu.Unlock()

	type idName struct {
		ID   int
		Name string
	}

	var wg sync.WaitGroup
	query := func(sql string) ([]idName, error) {
		rows, err := h.pg.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []idName
		for rows.Next() {
			var r idName
			_ = rows.Scan(&r.ID, &r.Name)
			out = append(out, r)
		}
		return out, nil
	}

	var studioRows, genreRows, tagRows []idName
	var studioErr, genreErr, tagErr error
	wg.Add(3)
	go func() { defer wg.Done(); studioRows, studioErr = query("SELECT id, name FROM studio ORDER BY name") }()
	go func() { defer wg.Done(); genreRows, genreErr = query("SELECT id, name FROM genre ORDER BY name") }()
	go func() { defer wg.Done(); tagRows, tagErr = query("SELECT id, name FROM tag ORDER BY name") }()
	wg.Wait()

	if studioErr != nil || genreErr != nil || tagErr != nil {
		return nil, fmt.Errorf("lookup query failed")
	}

	// Build index maps.
	studioIdx := make(map[int]int, len(studioRows))
	for i, r := range studioRows {
		studioIdx[r.ID] = i
	}
	genreIdx := make(map[int]int, len(genreRows))
	for i, r := range genreRows {
		genreIdx[r.ID] = i
	}
	tagIdx := make(map[int]int, len(tagRows))
	for i, r := range tagRows {
		tagIdx[r.ID] = i
	}

	// Get anime metadata.
	rows, err := h.pg.Query(ctx, `
		SELECT a.anilist_id, a.type,
			array_agg(DISTINCT ast.studio_id) FILTER (WHERE ast.studio_id IS NOT NULL) as studio_ids,
			array_agg(DISTINCT ag.genre_id) FILTER (WHERE ag.genre_id IS NOT NULL) as genre_ids,
			array_agg(DISTINCT at.tag_id) FILTER (WHERE at.tag_id IS NOT NULL) as tag_ids
		FROM anime a
		LEFT JOIN anime_studio ast ON a.id = ast.anime_id
		LEFT JOIN anime_genre ag ON a.id = ag.anime_id
		LEFT JOIN anime_tag at ON a.id = at.anime_id
		GROUP BY a.id, a.anilist_id, a.type ORDER BY a.anilist_id`)
	if err != nil {
		return nil, fmt.Errorf("anime metadata query failed: %w", err)
	}
	defer rows.Close()

	type compactAnime struct {
		ID      int    `json:"id"`
		Type    string `json:"tp,omitempty"`
		Studios []int  `json:"s"`
		Genres  []int  `json:"g"`
		Tags    []int  `json:"t"`
	}

	var animeMetadata []compactAnime
	for rows.Next() {
		var anilistID int
		var typeStr *string
		var pSIDs, pGIDs, pTIDs *[]int32
		if err := rows.Scan(&anilistID, &typeStr, &pSIDs, &pGIDs, &pTIDs); err != nil {
			logger.Warn("filter metadata row scan failed", "anime_id", anilistID, "error", err)
			continue
		}
		var sIDs, gIDs, tIDs []int32
		if pSIDs != nil {
			sIDs = *pSIDs
		}
		if pGIDs != nil {
			gIDs = *pGIDs
		}
		if pTIDs != nil {
			tIDs = *pTIDs
		}

		s := mapIDs(sIDs, studioIdx)
		g := mapIDs(gIDs, genreIdx)
		t := mapIDs(tIDs, tagIdx)

		entry := compactAnime{ID: anilistID, Studios: s, Genres: g, Tags: t}
		if typeStr != nil {
			entry.Type = *typeStr
		}
		animeMetadata = append(animeMetadata, entry)
	}

	studioNames := make([]string, len(studioRows))
	for i, r := range studioRows {
		studioNames[i] = r.Name
	}
	genreNames := make([]string, len(genreRows))
	for i, r := range genreRows {
		genreNames[i] = r.Name
	}
	tagNames := make([]string, len(tagRows))
	for i, r := range tagRows {
		tagNames[i] = r.Name
	}

	now := time.Now().UnixMilli()
	response := map[string]any{
		"success":    true,
		"count":      len(animeMetadata),
		"data":       animeMetadata,
		"useBitmaps": true,
		"lookups": map[string]any{
			"studios": studioNames,
			"genres":  genreNames,
			"tags":    tagNames,
		},
		"cached":    false,
		"timestamp": now,
	}

	encoded, err := json.Marshal(response)
	if err != nil {
		return nil, fmt.Errorf("encode filter metadata: %w", err)
	}

	return encoded, nil
}

// GenresTags handles GET /api/anime/genres-tags.
func (h *Handler) GenresTags(w http.ResponseWriter, r *http.Request) {
	includeAdult := httputil.QueryBool(r, "includeAdult")
	cacheKey := "safe"
	if includeAdult {
		cacheKey = "adult"
	}

	h.genresTagsCacheMu.RLock()
	cached := h.genresTagsCache[cacheKey]
	cacheTime := h.genresTagsCacheTime[cacheKey]
	h.genresTagsCacheMu.RUnlock()

	if cached != nil && time.Since(cacheTime) < time.Hour {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cached)
		return
	}

	ctx := r.Context()
	adultGenres := map[string]bool{"Hentai": true, "Ecchi": true}

	genreRows, err := h.pg.Query(ctx, "SELECT name FROM genre WHERE name IS NOT NULL AND name <> '' ORDER BY name")
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch genres and tags")
		return
	}
	defer genreRows.Close()

	var genres []string
	for genreRows.Next() {
		var name string
		_ = genreRows.Scan(&name)
		if !includeAdult && adultGenres[name] {
			continue
		}
		genres = append(genres, name)
	}

	tagRows, err := h.pg.Query(ctx, "SELECT name FROM tag WHERE name IS NOT NULL AND name <> '' ORDER BY name")
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "Failed to fetch genres and tags")
		return
	}
	defer tagRows.Close()

	var tagsArr []string
	for tagRows.Next() {
		var name string
		_ = tagRows.Scan(&name)
		tagsArr = append(tagsArr, name)
	}

	allFilters := make([]string, 0, len(genres)+len(tagsArr))
	allFilters = append(allFilters, genres...)
	allFilters = append(allFilters, tagsArr...)
	sortStrings(allFilters)

	response := map[string]any{
		"success":    true,
		"genres":     genres,
		"tags":       tagsArr,
		"allFilters": allFilters,
	}

	// Genre/tag vocab changes on scraper cadence at most; matches the 1h
	// in-process cache above.
	w.Header().Set("Cache-Control", "public, max-age=3600")

	if encoded, err := json.Marshal(response); err == nil {
		h.genresTagsCacheMu.Lock()
		h.genresTagsCache[cacheKey] = encoded
		h.genresTagsCacheTime[cacheKey] = time.Now()
		h.genresTagsCacheMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
		return
	}

	httputil.JSON(w, http.StatusOK, response)
}

// --- internal helpers ---

type animeRow struct {
	Title, TitleJA, TitleNative, TitleRomaji, TitleEnglish *string
	AnilistID                                              int
	Type                                                   *string
	CoverImage, CoverImageExtraLarge, CoverImageLarge      *string
	CoverImageMedium, CoverImageColor, BannerImage         *string
	Episodes, Duration                                     *int
	SeasonYear                                             *int
	Season, Format, Status                                 *string
	AverageScore, MeanScore                                *int
	Description, Source, CountryOfOrigin                   *string
	IsAdult                                                *bool
	Synonyms                                               []string
	UpdatedAt, KeyframeLink                                *string
	MalID                                                  *int
	SakugabooruTag                                         *string
	SakugabooruClipCount                                   int
	OpCount                                                int
	WikipediaEn, WikipediaJa, WikipediaProductionHTML      *string
	WikidataQID, LivechartID, NotifyID, TvdbID             *string
	TmdbMovieID, TmdbTvID, TvmazeID, IMDbID                *string
	AniDBID, ANNID, AniSearchID, AnnictID, KitsuID         *int
	AnimePlanetSlug, KaizeSlug                             *string
	ShikimoriID, SimklID, TraktID, TraktSeason             *int
	TraktType                                              *string
	TrailerID, TrailerSite, TrailerThumbnail               *string
	FranchiseID                                            *int
	FranchiseTitle                                         *string
}

type animeListItem struct {
	Title                string   `json:"title"`
	TitleEnglish         *string  `json:"title_english,omitempty"`
	TitleRomaji          *string  `json:"title_romaji,omitempty"`
	ID                   int      `json:"id"`
	AnilistID            int      `json:"anilistId"`
	CoverImage           *string  `json:"coverImage,omitempty"`
	CoverImageExtraLarge *string  `json:"coverImage_extraLarge,omitempty"`
	CoverImageLarge      *string  `json:"coverImage_large,omitempty"`
	CoverImageMedium     *string  `json:"coverImage_medium,omitempty"`
	BannerImage          *string  `json:"bannerImage,omitempty"`
	Format               *string  `json:"format,omitempty"`
	SeasonYear           *int     `json:"seasonYear,omitempty"`
	Season               *string  `json:"season,omitempty"`
	AverageScore         *int     `json:"averageScore,omitempty"`
	Episodes             *int     `json:"episodes,omitempty"`
	Description          *string  `json:"description,omitempty"`
	Popularity           *int     `json:"popularity,omitempty"`
	Studios              []string `json:"studios,omitempty"`
	Genres               []string `json:"genres,omitempty"`
	StaffCount           int64    `json:"staffCount,omitempty"`
}

type animeRecommendationItem struct {
	AnilistID    int                `json:"anilistId"`
	Title        string             `json:"title"`
	CoverImage   any                `json:"coverImage"`
	Similarity   float64            `json:"similarity"`
	AverageScore *int               `json:"averageScore,omitempty"`
	Description  *string            `json:"description,omitempty"`
	Format       *string            `json:"format,omitempty"`
	SeasonYear   *int               `json:"seasonYear,omitempty"`
	ClusterID    *int               `json:"clusterId,omitempty"`
	Franchise    *animeFranchiseRef `json:"franchise,omitempty"`
}

type animeRecommendationPagination struct {
	Page       int  `json:"page"`
	Limit      int  `json:"limit"`
	Total      int  `json:"total"`
	TotalPages int  `json:"totalPages"`
	HasMore    bool `json:"hasMore"`
}

type animeRecommendationsData struct {
	Recommendations []animeRecommendationItem     `json:"recommendations"`
	Pagination      animeRecommendationPagination `json:"pagination"`
}

type collaborativeRecommendationResponse struct {
	Success bool                      `json:"success"`
	Data    []animeRecommendationItem `json:"data"`
}

type modelPicksData struct {
	Shelf  []animeRecommendationItem `json:"shelf"`
	Direct []animeRecommendationItem `json:"direct"`
}

type modelPicksResponse struct {
	Success bool           `json:"success"`
	Data    modelPicksData `json:"data"`
}

type clusterSummaryItem struct {
	ID             int                       `json:"id"`
	Size           int                       `json:"size"`
	Representative []animeRecommendationItem `json:"representative"`
}

type clustersData struct {
	ModelVersion int                  `json:"modelVersion"`
	Clusters     []clusterSummaryItem `json:"clusters"`
}

type clustersResponse struct {
	Success bool         `json:"success"`
	Data    clustersData `json:"data"`
}

type clusterDetailData struct {
	ID           int                       `json:"id"`
	Size         int                       `json:"size"`
	ModelVersion int                       `json:"modelVersion"`
	Items        []animeRecommendationItem `json:"items"`
	Bridges      []animeRecommendationItem `json:"bridges"`
}

type clusterDetailResponse struct {
	Success bool              `json:"success"`
	Data    clusterDetailData `json:"data"`
}

type animeSakugaData struct {
	Posts      []sakugabooruPostItem         `json:"posts"`
	Pagination animeRecommendationPagination `json:"pagination"`
}

type animeSakugaResponse struct {
	Success bool            `json:"success"`
	Data    animeSakugaData `json:"data"`
}

type animeSimilarOpsData struct {
	OpNumber   int                           `json:"opNumber"`
	TitleOp    *string                       `json:"titleOp"`
	TotalOps   int                           `json:"totalOps"`
	Items      []animeSimilarOpItem          `json:"items"`
	Pagination animeRecommendationPagination `json:"pagination"`
}

type animeSimilarOpsResponse struct {
	Success bool                `json:"success"`
	Data    animeSimilarOpsData `json:"data"`
}

type animeRelationItem struct {
	AnilistID            int     `json:"anilistId"`
	Title                *string `json:"title"`
	TitleRomaji          *string `json:"title_romaji,omitempty"`
	TitleEnglish         *string `json:"title_english,omitempty"`
	TitleNative          *string `json:"title_native,omitempty"`
	CoverImage           *string `json:"coverImage,omitempty"`
	CoverImageExtraLarge *string `json:"coverImage_extraLarge,omitempty"`
	CoverImageLarge      *string `json:"coverImage_large,omitempty"`
	CoverImageMedium     *string `json:"coverImage_medium,omitempty"`
	CoverImageColor      *string `json:"coverImage_color,omitempty"`
	BannerImage          *string `json:"bannerImage,omitempty"`
	Format               *string `json:"format,omitempty"`
	Status               *string `json:"status,omitempty"`
	AverageScore         *int    `json:"averageScore,omitempty"`
	SeasonYear           *int    `json:"seasonYear,omitempty"`
	Season               *string `json:"season,omitempty"`
	Episodes             *int    `json:"episodes,omitempty"`
	Description          *string `json:"description,omitempty"`
	RelationType         *string `json:"relationType,omitempty"`
}

type animeBulkItem struct {
	ID          int     `json:"id"`
	Description *string `json:"description"`
}

type similarAnimeItem struct {
	AnilistID            int     `json:"anilistId"`
	Title                string  `json:"title"`
	CoverImageLarge      *string `json:"coverImage_large,omitempty"`
	CoverImageExtraLarge *string `json:"coverImage_extraLarge,omitempty"`
	AverageScore         *int    `json:"averageScore,omitempty"`
	Format               *string `json:"format,omitempty"`
	SeasonYear           *int    `json:"seasonYear,omitempty"`
	Description          *string `json:"description,omitempty"`
	Similarity           float64 `json:"similarity"`
}

type similarAnimeResponse struct {
	Success bool               `json:"success"`
	Data    []similarAnimeItem `json:"data"`
}

type animeStudioItem struct {
	Name string `json:"name"`
}

type animeTagItem struct {
	Name     string  `json:"name"`
	Category *string `json:"category"`
	Rank     *int    `json:"rank"`
}

type animeStaffPerson struct {
	StaffID            int      `json:"staff_id"`
	NameEn             *string  `json:"name_en"`
	NameJa             *string  `json:"name_ja"`
	Image              *string  `json:"image"`
	PrimaryOccupations []string `json:"primaryOccupations"`
}

type animeStaffItem struct {
	Staff  animeStaffPerson `json:"staff"`
	Role   *[]string        `json:"role"`
	Weight *float64         `json:"weight"`
}

type sakugabooruPostItem struct {
	PostID     int     `json:"postId"`
	FileURL    string  `json:"fileUrl"`
	PreviewURL *string `json:"previewUrl"`
	FileExt    *string `json:"fileExt"`
	Rating     *string `json:"rating"`
}

type animeSimilarOpItem struct {
	OpNumber             int     `json:"opNumber"`
	SimilarOpNumber      int     `json:"similarOpNumber"`
	SimilarTitleOp       string  `json:"similarTitleOp"`
	AnilistID            int     `json:"anilistId"`
	Title                string  `json:"title"`
	CoverImageLarge      *string `json:"coverImage_large"`
	CoverImageExtraLarge *string `json:"coverImage_extraLarge"`
	Similarity           float64 `json:"similarity"`
	AverageScore         *int    `json:"averageScore"`
	Format               *string `json:"format"`
	SeasonYear           *int    `json:"seasonYear"`
	Description          *string `json:"description"`
}

type animeFranchiseRef struct {
	ID    int     `json:"id"`
	Title *string `json:"title"`
}

type animeDetailData struct {
	Title                   *string            `json:"title"`
	TitleJA                 *string            `json:"title_ja"`
	TitleNative             *string            `json:"title_native"`
	TitleRomaji             *string            `json:"title_romaji"`
	TitleEnglish            *string            `json:"title_english"`
	AnilistID               int                `json:"anilistId"`
	Type                    *string            `json:"type"`
	CoverImage              *string            `json:"coverImage"`
	CoverImageExtraLarge    *string            `json:"coverImage_extraLarge"`
	CoverImageLarge         *string            `json:"coverImage_large"`
	CoverImageMedium        *string            `json:"coverImage_medium"`
	CoverImageColor         *string            `json:"coverImage_color"`
	BannerImage             *string            `json:"bannerImage"`
	Episodes                *int               `json:"episodes"`
	Duration                *int               `json:"duration"`
	SeasonYear              *int               `json:"seasonYear"`
	Season                  *string            `json:"season"`
	Format                  *string            `json:"format"`
	Status                  *string            `json:"status"`
	AverageScore            *int               `json:"averageScore"`
	MeanScore               *int               `json:"meanScore"`
	Description             *string            `json:"description"`
	Source                  *string            `json:"source"`
	CountryOfOrigin         *string            `json:"countryOfOrigin"`
	IsAdult                 *bool              `json:"isAdult"`
	Synonyms                []string           `json:"synonyms"`
	UpdatedAt               *string            `json:"updatedAt"`
	KeyframeLink            *string            `json:"keyframeLink"`
	MalID                   *int               `json:"malId"`
	TrailerID               *string            `json:"trailer_id"`
	TrailerSite             *string            `json:"trailer_site"`
	TrailerThumbnail        *string            `json:"trailer_thumbnail"`
	Studios                 []animeStudioItem  `json:"studios"`
	Genres                  []string           `json:"genres"`
	Tags                    []animeTagItem     `json:"tags"`
	Staff                   []animeStaffItem   `json:"staff"`
	SakugabooruTag          *string            `json:"sakugabooruTag"`
	WikipediaEn             *string            `json:"wikipediaEn"`
	WikipediaJa             *string            `json:"wikipediaJa"`
	WikipediaProductionHTML *string            `json:"wikipediaProductionHtml"`
	WikidataQID             *string            `json:"wikidataQid"`
	LivechartID             *string            `json:"livechartId"`
	NotifyID                *string            `json:"notifyId"`
	TvdbID                  *string            `json:"tvdbId"`
	TmdbMovieID             *string            `json:"tmdbMovieId"`
	TmdbTvID                *string            `json:"tmdbTvId"`
	TvmazeID                *string            `json:"tvmazeId"`
	IMDbID                  *string            `json:"imdbId"`
	AniDBID                 *int               `json:"anidbId"`
	ANNID                   *int               `json:"annId"`
	AnimePlanetSlug         *string            `json:"animeplanetSlug"`
	AniSearchID             *int               `json:"anisearchId"`
	AnnictID                *int               `json:"annictId"`
	KaizeSlug               *string            `json:"kaizeSlug"`
	KitsuID                 *int               `json:"kitsuId"`
	ShikimoriID             *int               `json:"shikimoriId"`
	SimklID                 *int               `json:"simklId"`
	TraktID                 *int               `json:"traktId"`
	TraktType               *string            `json:"traktType"`
	TraktSeason             *int               `json:"traktSeason"`
	SakugabooruClipCount    int                `json:"sakugabooruClipCount"`
	OpCount                 int                `json:"opCount"`
	Franchise               *animeFranchiseRef `json:"franchise"`
	AxisVector              json.RawMessage    `json:"axisVector"`
}

type animeDetailResponse struct {
	Success bool            `json:"success"`
	Data    animeDetailData `json:"data"`
}

func (h *Handler) scanPopularRows(rows pgx.Rows, sort string, needStaffCount bool) []animeListItem {
	var list []animeListItem
	for rows.Next() {
		var anilistID int
		var title string
		var coverImage, coverImageXL, coverImageL, coverImageM *string
		var episodes *int
		var season *string
		var seasonYear, averageScore, popularity *int
		var formatVal, description *string

		dest := []any{&anilistID, &title, &coverImage, &coverImageXL,
			&coverImageL, &coverImageM, &episodes, &season,
			&seasonYear, &averageScore, &popularity, &formatVal, &description}

		var staffCount *int64
		if needStaffCount {
			dest = append(dest, &staffCount)
		}

		_ = rows.Scan(dest...)

		item := animeListItem{
			ID:                   anilistID,
			AnilistID:            anilistID,
			Title:                title,
			CoverImage:           coverImage,
			CoverImageExtraLarge: coverImageXL,
			CoverImageLarge:      coverImageL,
			CoverImageMedium:     coverImageM,
			Episodes:             episodes,
			Season:               season,
			SeasonYear:           seasonYear,
			AverageScore:         averageScore,
			Popularity:           popularity,
			Format:               formatVal,
			Description:          description,
		}
		if sort == "most-staff" && staffCount != nil {
			item.StaffCount = *staffCount
		}
		list = append(list, item)
	}
	if list == nil {
		list = []animeListItem{}
	}
	return list
}

func (h *Handler) refreshRandomRanks(ctx context.Context) {
	h.randomCacheMu.Lock()
	if time.Since(h.lastRandomRefresh) < time.Minute {
		h.randomCacheMu.Unlock()
		return
	}
	h.lastRandomRefresh = time.Now()
	h.randomCacheMu.Unlock()
	go func() {
		_, err := h.pg.Exec(context.Background(), "SELECT refresh_random_ranks()")
		if err != nil {
			logger.Warn("refresh random ranks failed", "error", err)
		} else {
			logger.Info("refreshed random_rank values")
			h.randomCacheMu.Lock()
			h.randomCache = make(map[string]*randomCacheEntry)
			h.randomCacheMu.Unlock()
		}
	}()
}

func (h *Handler) pruneRandomCache() {
	if len(h.randomCache) <= 100 {
		return
	}
	// Batch evict the 20 oldest entries.
	type kv struct {
		key string
		ts  time.Time
	}
	entries := make([]kv, 0, len(h.randomCache))
	for k, v := range h.randomCache {
		entries = append(entries, kv{k, v.timestamp})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].ts.Before(entries[j].ts)
	})
	evict := 20
	if evict > len(entries) {
		evict = len(entries)
	}
	for _, e := range entries[:evict] {
		delete(h.randomCache, e.key)
	}
}

func mapIDs(ids []int32, indexMap map[int]int) []int {
	if ids == nil {
		return []int{}
	}
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if idx, ok := indexMap[int(id)]; ok {
			out = append(out, idx)
		}
	}
	return out
}

func sortStrings(s []string) {
	sort.Strings(s)
}

// Similar handles GET /api/anime/{id}/similar — top-20 semantically similar anime from precomputed table.
func (h *Handler) Similar(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID")
		return
	}

	ctx := r.Context()

	rows, err := h.pg.Query(ctx, `
		SELECT sa.anilist_id, COALESCE(NULLIF(sa.title_english, ''), sa.title_romaji) AS title,
			sa.cover_image_large, sa.cover_image_extra_large,
			sa.average_score::integer, sa.format, sa.season_year, sa.description,
			asd.similarity
		FROM anime_similar_description asd
		JOIN anime src ON asd.anime_id = src.id
		JOIN anime sa  ON asd.similar_anime_id = sa.id
		WHERE src.anilist_id = $1
		ORDER BY asd.rank`, anilistID)
	if err != nil {
		httputil.DBError(w, err, "fetch similar anime")
		return
	}
	defer rows.Close()

	data := make([]similarAnimeItem, 0, 18)
	for rows.Next() {
		var aid int
		var title string
		var coverL, coverXL, formatVal, description *string
		var avgScore, seasonYear *int
		var similarity float64
		_ = rows.Scan(&aid, &title, &coverL, &coverXL, &avgScore, &formatVal, &seasonYear, &description, &similarity)
		data = append(data, similarAnimeItem{
			AnilistID:            aid,
			Title:                title,
			CoverImageLarge:      coverL,
			CoverImageExtraLarge: coverXL,
			AverageScore:         avgScore,
			Format:               formatVal,
			SeasonYear:           seasonYear,
			Description:          description,
			Similarity:           math.Round(similarity*1000) / 1000,
		})
	}

	httputil.JSON(w, http.StatusOK, similarAnimeResponse{Success: true, Data: data})
}

// SimilarOps handles GET /api/anime/{id}/similar-ops — one OP group per page.
func (h *Handler) SimilarOps(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID")
		return
	}

	page := httputil.QueryInt(r, "page", 1)
	if page < 1 {
		page = 1
	}

	ctx := r.Context()

	var totalOps int
	err = h.pg.QueryRow(ctx, `
		SELECT COALESCE(op_count, 0)
		FROM anime
		WHERE anilist_id = $1`, anilistID).Scan(&totalOps)
	if err == pgx.ErrNoRows {
		httputil.Error(w, http.StatusNotFound, "Anime not found")
		return
	}
	if err != nil {
		httputil.DBError(w, err, "fetch anime op count")
		return
	}

	if totalOps == 0 {
		httputil.JSON(w, http.StatusOK, animeSimilarOpsResponse{
			Success: true,
			Data: animeSimilarOpsData{
				OpNumber: page,
				TotalOps: 0,
				Items:    []animeSimilarOpItem{},
				Pagination: animeRecommendationPagination{
					Page:       page,
					Limit:      1,
					Total:      0,
					TotalPages: 0,
					HasMore:    false,
				},
			},
		})
		return
	}

	if page > totalOps {
		page = totalOps
	}

	var titleOp *string
	_ = h.pg.QueryRow(ctx, `
		SELECT e.title_op
		FROM anime_op_embedding e
		JOIN anime a ON e.anime_id = a.id
		WHERE a.anilist_id = $1 AND e.op_number = $2`,
		anilistID, page).Scan(&titleOp)

	rows, err := h.pg.Query(ctx, `
		SELECT so.op_number, so.similar_op_number, sim_emb.title_op,
			rec.anilist_id, COALESCE(NULLIF(rec.title_english,''), rec.title_romaji) as title,
			rec.cover_image_large, rec.cover_image_extra_large,
			so.similarity, rec.average_score::integer, rec.format, rec.season_year, rec.description
		FROM anime_similar_op so
		JOIN anime a ON so.anime_id = a.id
		JOIN anime rec ON so.similar_anime_id = rec.id
		JOIN anime_op_embedding sim_emb ON sim_emb.anime_id = so.similar_anime_id AND sim_emb.op_number = so.similar_op_number
		WHERE a.anilist_id = $1 AND so.op_number = $2
		ORDER BY so.rank`, anilistID, page)
	if err != nil {
		httputil.DBError(w, err, "fetch similar ops")
		return
	}
	defer rows.Close()

	items := make([]animeSimilarOpItem, 0)
	for rows.Next() {
		var item animeSimilarOpItem
		if err := rows.Scan(
			&item.OpNumber,
			&item.SimilarOpNumber,
			&item.SimilarTitleOp,
			&item.AnilistID,
			&item.Title,
			&item.CoverImageLarge,
			&item.CoverImageExtraLarge,
			&item.Similarity,
			&item.AverageScore,
			&item.Format,
			&item.SeasonYear,
			&item.Description,
		); err != nil {
			continue
		}
		items = append(items, item)
	}
	if items == nil {
		items = []animeSimilarOpItem{}
	}

	httputil.JSON(w, http.StatusOK, animeSimilarOpsResponse{
		Success: true,
		Data: animeSimilarOpsData{
			OpNumber: page,
			TitleOp:  titleOp,
			TotalOps: totalOps,
			Items:    items,
			Pagination: animeRecommendationPagination{
				Page:       page,
				Limit:      1,
				Total:      totalOps,
				TotalPages: totalOps,
				HasMore:    page < totalOps,
			},
		},
	})
}

// Sakuga handles GET /api/anime/{id}/sakuga — paginated sakugabooru clips for one anime.
func (h *Handler) Sakuga(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	anilistID, err := strconv.Atoi(idStr)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "Invalid anime ID")
		return
	}

	page := httputil.QueryInt(r, "page", 1)
	if page < 1 {
		page = 1
	}
	limit := httputil.QueryInt(r, "limit", 12)
	if limit < 1 {
		limit = 12
	}
	if limit > 96 {
		limit = 96
	}
	offset := (page - 1) * limit

	ctx := r.Context()

	var total int
	err = h.pg.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM anime_sakugabooru_post asp
		JOIN anime a ON asp.anime_id = a.id
		JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
		WHERE a.anilist_id = $1
			AND LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')`,
		anilistID).Scan(&total)
	if err != nil {
		httputil.DBError(w, err, "fetch anime sakuga count")
		return
	}

	rows, err := h.pg.Query(ctx, `
		SELECT sp.post_id, sp.file_url, sp.preview_url, sp.file_ext, sp.rating
		FROM anime_sakugabooru_post asp
		JOIN anime a ON asp.anime_id = a.id
		JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
		WHERE a.anilist_id = $1
			AND LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')
		ORDER BY sp.post_id DESC
		LIMIT $2 OFFSET $3`, anilistID, limit, offset)
	if err != nil {
		httputil.DBError(w, err, "fetch anime sakuga")
		return
	}
	defer rows.Close()

	posts := make([]sakugabooruPostItem, 0, limit)
	for rows.Next() {
		var postID int
		var fileURL string
		var previewURL, fileExt, rating *string
		_ = rows.Scan(&postID, &fileURL, &previewURL, &fileExt, &rating)
		posts = append(posts, sakugabooruPostItem{
			PostID:     postID,
			FileURL:    fileURL,
			PreviewURL: previewURL,
			FileExt:    fileExt,
			Rating:     rating,
		})
	}
	if posts == nil {
		posts = []sakugabooruPostItem{}
	}

	totalPages := int(math.Ceil(float64(total) / float64(limit)))
	if totalPages == 0 {
		totalPages = 1
	}

	httputil.JSON(w, http.StatusOK, animeSakugaResponse{
		Success: true,
		Data: animeSakugaData{
			Posts: posts,
			Pagination: animeRecommendationPagination{
				Page:       page,
				Limit:      limit,
				Total:      total,
				TotalPages: totalPages,
				HasMore:    page < totalPages,
			},
		},
	})
}
