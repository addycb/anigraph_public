package search

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elastic/go-elasticsearch/v8"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/openai"
	"anigraph/backend/internal/textembed"
)

var logger = logging.Component("search_api")

type Handler struct {
	es              *elasticsearch.Client
	oa              *openai.Client // for vibes (semantic) search; nil when OPENAI_API_KEY unset
	indexCacheMu    sync.RWMutex
	indexCacheTime  map[string]time.Time
	indexCacheValue map[string]bool
}

func NewHandler(es *elasticsearch.Client) *Handler {
	return &Handler{
		es:              es,
		oa:              openai.NewClient(),
		indexCacheTime:  make(map[string]time.Time),
		indexCacheValue: make(map[string]bool),
	}
}

type genericSearchResult struct {
	Index  string         `json:"index"`
	ID     string         `json:"id"`
	Score  float64        `json:"score"`
	Source map[string]any `json:"source"`
}

type genericSearchResponse struct {
	Success bool                  `json:"success"`
	Total   int                   `json:"total"`
	Hits    []genericSearchResult `json:"hits"`
}

type animeSearchItem struct {
	ID           any            `json:"id"`
	AnilistID    any            `json:"anilistId"`
	Title        any            `json:"title"`
	TitleEnglish any            `json:"titleEnglish"`
	TitleRomaji  any            `json:"titleRomaji"`
	TitleNative  any            `json:"titleNative"`
	CoverImage   any            `json:"coverImage"`
	Format       any            `json:"format"`
	SeasonYear   any            `json:"seasonYear"`
	Season       any            `json:"season"`
	AverageScore any            `json:"averageScore"`
	Score        float64        `json:"score"`
	Highlights   map[string]any `json:"highlights,omitempty"`
}

type animeSearchResponse struct {
	Success bool              `json:"success"`
	Total   int               `json:"total"`
	Data    []animeSearchItem `json:"data"`
}

type unifiedAnimeResult struct {
	ID           any            `json:"id"`
	Title        any            `json:"title"`
	TitleEnglish any            `json:"titleEnglish"`
	TitleRomaji  any            `json:"titleRomaji"`
	TitleNative  any            `json:"titleNative"`
	CoverImage   any            `json:"coverImage"`
	Format       any            `json:"format"`
	SeasonYear   any            `json:"seasonYear"`
	Season       any            `json:"season"`
	AverageScore any            `json:"averageScore"`
	Score        float64        `json:"score"`
	ESScore      float64        `json:"esScore"`
	Highlights   map[string]any `json:"highlights,omitempty"`
}

type unifiedStaffResult struct {
	ID         any            `json:"id"`
	Name       any            `json:"name"`
	NameEn     any            `json:"nameEn"`
	NameJa     any            `json:"nameJa"`
	Picture    any            `json:"picture"`
	Score      float64        `json:"score"`
	ESScore    float64        `json:"esScore"`
	Highlights map[string]any `json:"highlights,omitempty"`
}

type unifiedStudioResult struct {
	StudioID   any            `json:"studioId"`
	Name       any            `json:"name"`
	ImageURL   any            `json:"imageUrl"`
	Score      float64        `json:"score"`
	ESScore    float64        `json:"esScore"`
	Highlights map[string]any `json:"highlights,omitempty"`
}

type unifiedResults struct {
	Anime   []unifiedAnimeResult  `json:"anime"`
	Staff   []unifiedStaffResult  `json:"staff"`
	Studios []unifiedStudioResult `json:"studios"`
}

type unifiedTotals struct {
	Anime   int `json:"anime"`
	Staff   int `json:"staff"`
	Studios int `json:"studios"`
}

type unifiedSearchResponse struct {
	Success  bool           `json:"success"`
	Query    string         `json:"query"`
	Results  unifiedResults `json:"results"`
	Total    unifiedTotals  `json:"total"`
	TotalAll int            `json:"totalAll"`
}

// Suggest handles GET /api/search/suggest — completion suggester for near-instant anime autocomplete.
func (h *Handler) Suggest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Data: []animeSearchItem{}})
		return
	}

	limit := httputil.QueryInt(r, "limit", 5)
	fuzzy := httputil.QueryBool(r, "fuzzy")

	suggest := map[string]any{
		"prefix":     q,
		"completion": map[string]any{"field": "suggest", "size": limit, "skip_duplicates": true},
	}
	if fuzzy {
		suggest["completion"].(map[string]any)["fuzzy"] = map[string]any{"fuzziness": "AUTO"}
	}

	body := map[string]any{
		"suggest": map[string]any{"anime-suggest": suggest},
		"_source": []string{"anilist_id", "title", "title_english", "title_romaji", "title_native", "cover_image", "format", "season_year", "average_score"},
	}

	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(body)

	res, err := h.es.Search(
		h.es.Search.WithIndex("anime"),
		h.es.Search.WithBody(&buf),
	)
	if err != nil {
		logger.Error("suggest request failed", "query", q, "limit", limit, "fuzzy", fuzzy, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to get suggestions")
		return
	}
	defer func() { _ = res.Body.Close() }()

	var result struct {
		Suggest map[string][]struct {
			Options []struct {
				Source map[string]any `json:"_source"`
				Score  float64        `json:"_score"`
				Text   string         `json:"text"`
			} `json:"options"`
		} `json:"suggest"`
	}
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		logger.Error("suggest response decode failed", "query", q, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to decode suggestions")
		return
	}

	var data []animeSearchItem
	if suggestions, ok := result.Suggest["anime-suggest"]; ok && len(suggestions) > 0 {
		for _, opt := range suggestions[0].Options {
			src := opt.Source
			data = append(data, animeSearchItem{
				ID:           src["anilist_id"],
				AnilistID:    src["anilist_id"],
				Title:        src["title"],
				TitleEnglish: src["title_english"],
				TitleRomaji:  src["title_romaji"],
				TitleNative:  src["title_native"],
				CoverImage:   src["cover_image"],
				Format:       src["format"],
				SeasonYear:   src["season_year"],
				AverageScore: src["average_score"],
				Score:        opt.Score,
			})
		}
	}
	if data == nil {
		data = []animeSearchItem{}
	}

	httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Total: len(data), Data: data})
}

// Autocomplete handles GET /api/search/autocomplete — fast anime-only prefix search (no fuzziness).
func (h *Handler) Autocomplete(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Data: []animeSearchItem{}})
		return
	}

	limit := httputil.QueryInt(r, "limit", 5)

	exists, err := h.indexExists("anime")
	if err != nil || !exists {
		httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Data: []animeSearchItem{}})
		return
	}

	body := map[string]any{
		"query": map[string]any{
			"bool": map[string]any{
				"should": []any{
					map[string]any{"multi_match": map[string]any{
						"query": q, "fields": []string{
							"title^4", "title_english^3", "title_romaji^3", "title_native^2",
							"title.joined^2", "title_english.joined^1.5", "title_romaji.joined",
						},
						"type": "best_fields",
					}},
					map[string]any{"match": map[string]any{
						"title": map[string]any{"query": q, "operator": "and", "boost": 2},
					}},
				},
				"must_not": []any{
					map[string]any{"term": map[string]any{"is_adult": true}},
				},
			},
		},
		"size":    limit,
		"_source": []string{"anilist_id", "title", "title_english", "title_romaji", "title_native", "cover_image", "format", "season_year", "average_score"},
	}

	hits, total, err := h.doSearch("anime", body)
	if err != nil {
		logger.Error("autocomplete search failed", "query", q, "limit", limit, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to search anime")
		return
	}

	data := make([]animeSearchItem, len(hits))
	for i, hit := range hits {
		src := hit.Source
		data[i] = animeSearchItem{
			ID:           src["anilist_id"],
			AnilistID:    src["anilist_id"],
			Title:        src["title"],
			TitleEnglish: src["title_english"],
			TitleRomaji:  src["title_romaji"],
			TitleNative:  src["title_native"],
			CoverImage:   src["cover_image"],
			Format:       src["format"],
			SeasonYear:   src["season_year"],
			AverageScore: src["average_score"],
			Score:        hit.Score,
		}
	}

	httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Total: total, Data: data})
}

// Search handles GET /api/search — generic multi-index search.
func (h *Handler) Search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	index := httputil.QueryString(r, "index", "_all")

	if q == "" {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": `Query parameter "q" is required`,
			"hits":    []any{},
		})
		return
	}

	body := map[string]any{
		"query": map[string]any{
			"multi_match": map[string]any{
				"query":     q,
				"fields":    []string{"*"},
				"type":      "best_fields",
				"fuzziness": "AUTO",
				"operator":  "or",
			},
		},
		"size": 10,
	}

	hits, total, err := h.doSearch(index, body)
	if err != nil {
		logger.Error("generic search failed", "query", q, "index", index, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to search in Elasticsearch")
		return
	}

	results := make([]genericSearchResult, len(hits))
	for i, hit := range hits {
		results[i] = genericSearchResult{Index: hit.Index, ID: hit.ID, Score: hit.Score, Source: hit.Source}
	}

	httputil.JSON(w, http.StatusOK, genericSearchResponse{Success: true, Total: total, Hits: results})
}

// AnimeSearch handles GET /api/anime/search — anime-specific search.
func (h *Handler) AnimeSearch(w http.ResponseWriter, r *http.Request) {
	q := httputil.QueryString(r, "q", "*")
	limit := httputil.QueryInt(r, "limit", 20)
	fuzzy := httputil.QueryBool(r, "fuzzy")
	vibes := httputil.QueryBool(r, "vibes")

	exists, err := h.indexExists("anime")
	if err != nil || !exists {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": true,
			"total":   0,
			"data":    []any{},
			"message": "No anime data indexed yet. Please run data ingestion first.",
		})
		return
	}

	// Vibes (semantic) search: embed the query and kNN over text_embedding
	// instead of lexical title matching. Falls through to lexical search for
	// an empty/wildcard query, where there's no phrase to embed.
	if vibes && q != "" && q != "*" {
		h.vibesAnimeSearch(w, q, limit)
		return
	}

	multiMatch := map[string]any{
		"query": q,
		"fields": []string{
			"title^4", "title_english^3", "title_romaji^3", "title_native^2",
			"title.joined^2", "title_english.joined^1.5", "title_romaji.joined",
		},
		"type": "best_fields",
	}
	if fuzzy {
		multiMatch["fuzziness"] = "AUTO"
	}

	body := map[string]any{
		"query": map[string]any{
			"bool": map[string]any{
				"should": []any{
					map[string]any{"multi_match": multiMatch},
					map[string]any{
						"match": map[string]any{
							"title": map[string]any{
								"query":    q,
								"operator": "and",
								"boost":    2,
							},
						},
					},
				},
			},
		},
		"size": limit,
		"highlight": map[string]any{
			"fields": map[string]any{
				"title":         map[string]any{},
				"title_english": map[string]any{},
				"title_romaji":  map[string]any{},
			},
		},
	}

	hits, total, err := h.doSearch("anime", body)
	if err != nil {
		logger.Error("anime search failed", "query", q, "limit", limit, "fuzzy", fuzzy, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to search anime")
		return
	}

	data := make([]animeSearchItem, len(hits))
	for i, hit := range hits {
		src := hit.Source
		data[i] = animeSearchItem{
			ID:           src["anilist_id"],
			AnilistID:    src["anilist_id"],
			Title:        src["title"],
			TitleEnglish: src["title_english"],
			TitleRomaji:  src["title_romaji"],
			TitleNative:  src["title_native"],
			CoverImage:   src["cover_image"],
			Format:       src["format"],
			SeasonYear:   src["season_year"],
			Season:       src["season"],
			AverageScore: src["average_score"],
			Score:        hit.Score,
			Highlights:   hit.Highlight,
		}
	}

	httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Total: total, Data: data})
}

// vibesAnimeSearch embeds the query and runs a kNN search over the anime
// index's text_embedding field, returning the same shape as AnimeSearch.
func (h *Handler) vibesAnimeSearch(w http.ResponseWriter, q string, limit int) {
	if h.oa == nil || !h.oa.Configured() {
		httputil.Error(w, http.StatusServiceUnavailable, "Vibes search unavailable: OPENAI_API_KEY not configured")
		return
	}

	vecs, err := h.oa.Embed(context.Background(), []string{q}, "", textembed.DefaultDims)
	if err != nil || len(vecs) == 0 {
		logger.Error("vibes embed failed", "query", q, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to embed query")
		return
	}

	numCandidates := limit * 10
	if numCandidates < 100 {
		numCandidates = 100
	}
	body := map[string]any{
		"knn": map[string]any{
			"field":          "text_embedding",
			"query_vector":   vecs[0],
			"k":              limit,
			"num_candidates": numCandidates,
		},
		"size": limit,
	}

	hits, total, err := h.doSearch("anime", body)
	if err != nil {
		logger.Error("vibes search failed", "query", q, "limit", limit, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to search anime")
		return
	}

	data := make([]animeSearchItem, len(hits))
	for i, hit := range hits {
		src := hit.Source
		data[i] = animeSearchItem{
			ID:           src["anilist_id"],
			AnilistID:    src["anilist_id"],
			Title:        src["title"],
			TitleEnglish: src["title_english"],
			TitleRomaji:  src["title_romaji"],
			TitleNative:  src["title_native"],
			CoverImage:   src["cover_image"],
			Format:       src["format"],
			SeasonYear:   src["season_year"],
			Season:       src["season"],
			AverageScore: src["average_score"],
			Score:        hit.Score,
		}
	}

	httputil.JSON(w, http.StatusOK, animeSearchResponse{Success: true, Total: total, Data: data})
}

// Unified handles GET /api/search/unified — multi-index search across anime, staff, studios.
func (h *Handler) Unified(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success": false,
			"message": `Query parameter "q" is required`,
		})
		return
	}

	qLower := strings.ToLower(q)
	qWords := strings.Fields(qLower)

	limit := httputil.QueryInt(r, "limit", 10)
	from := httputil.QueryInt(r, "from", 0)
	typesParam := httputil.QueryString(r, "types", "anime,staff,studios")
	fuzzy := httputil.QueryBool(r, "fuzzy")
	includeAdult := httputil.QueryBool(r, "includeAdult")
	mediaType := r.URL.Query().Get("type")
	format := r.URL.Query().Get("format")
	yearMin := httputil.QueryIntPtr(r, "yearMin")
	yearMax := httputil.QueryIntPtr(r, "yearMax")
	eras := httputil.QueryStringSlice(r, "eras")
	sort := r.URL.Query().Get("sort")
	sortOrder := "desc"
	if strings.ToLower(r.URL.Query().Get("order")) == "asc" {
		sortOrder = "asc"
	}

	requestedTypes := strings.Split(typesParam, ",")
	for i := range requestedTypes {
		requestedTypes[i] = strings.TrimSpace(requestedTypes[i])
	}

	// Check if indices exist.
	for _, t := range requestedTypes {
		idx := t
		if idx == "anime" || idx == "staff" || idx == "studios" {
			exists, _ := h.indexExists(idx)
			if !exists {
				httputil.JSON(w, http.StatusOK, map[string]any{
					"success": true,
					"results": map[string]any{"anime": []any{}, "staff": []any{}, "studios": []any{}},
					"total":   map[string]any{"anime": 0, "staff": 0, "studios": 0},
					"message": "One or more indices do not exist. Please run the ingestion script first.",
				})
				return
			}
		}
	}

	// Build msearch body.
	var buf bytes.Buffer
	typeSet := make(map[string]bool)
	for _, t := range requestedTypes {
		typeSet[t] = true
	}

	if typeSet["anime"] {
		writeNDJSON(&buf, map[string]any{"index": "anime"})
		animeQuery := buildAnimeSearchQuery(q, limit, from, includeAdult, fuzzy, mediaType, format, yearMin, yearMax, eras, sort, sortOrder)
		writeNDJSON(&buf, animeQuery)
	}

	if typeSet["staff"] {
		staffMultiMatch := map[string]any{
			"query": q, "fields": []string{"name^4", "name_en^3", "name_ja^2"},
			"type": "best_fields",
		}
		if fuzzy {
			staffMultiMatch["fuzziness"] = "AUTO"
		}
		writeNDJSON(&buf, map[string]any{"index": "staff"})
		writeNDJSON(&buf, map[string]any{
			"query": map[string]any{
				"bool": map[string]any{
					"should": []any{
						map[string]any{"multi_match": staffMultiMatch},
						map[string]any{"match": map[string]any{
							"name": map[string]any{"query": q, "operator": "and", "boost": 2},
						}},
					},
				},
			},
			"size":    limit,
			"_source": []string{"id", "staff_id", "name", "name_en", "name_ja", "image"},
			"highlight": map[string]any{
				"fields": map[string]any{"name": map[string]any{}, "name_en": map[string]any{}},
			},
		})
	}

	if typeSet["studios"] {
		studioMultiMatch := map[string]any{
			"query": q, "fields": []string{"name^3"},
			"type": "best_fields",
		}
		if fuzzy {
			studioMultiMatch["fuzziness"] = "AUTO"
		}
		writeNDJSON(&buf, map[string]any{"index": "studios"})
		writeNDJSON(&buf, map[string]any{
			"query": map[string]any{
				"bool": map[string]any{
					"should": []any{
						map[string]any{"multi_match": studioMultiMatch},
						map[string]any{"match": map[string]any{
							"name": map[string]any{"query": q, "operator": "and", "boost": 2},
						}},
					},
				},
			},
			"size":    limit,
			"_source": []string{"id", "name", "image_url"},
			"highlight": map[string]any{
				"fields": map[string]any{"name": map[string]any{}},
			},
		})
	}

	// Execute msearch.
	res, err := h.es.Msearch(bytes.NewReader(buf.Bytes()))
	if err != nil {
		logger.Error("unified search request failed",
			"query", q,
			"limit", limit,
			"from", from,
			"types", requestedTypes,
			"fuzzy", fuzzy,
			"include_adult", includeAdult,
			"error", err,
		)
		httputil.Error(w, http.StatusInternalServerError, "Failed to execute unified search")
		return
	}
	defer func() { _ = res.Body.Close() }()

	var msResult struct {
		Responses []searchResponse `json:"responses"`
	}
	if err := json.NewDecoder(res.Body).Decode(&msResult); err != nil {
		logger.Error("unified search response decode failed", "query", q, "error", err)
		httputil.Error(w, http.StatusInternalServerError, "Failed to decode search results")
		return
	}

	results := unifiedResults{
		Anime:   []unifiedAnimeResult{},
		Staff:   []unifiedStaffResult{},
		Studios: []unifiedStudioResult{},
	}
	totals := unifiedTotals{}

	idx := 0
	if typeSet["anime"] && idx < len(msResult.Responses) {
		resp := msResult.Responses[idx]
		idx++
		totals.Anime = resp.totalValue()
		items := make([]unifiedAnimeResult, len(resp.Hits.Hits))
		for i, hit := range resp.Hits.Hits {
			displayName := strOr(hit.Source["title_english"], hit.Source["title_romaji"], hit.Source["title"])
			items[i] = unifiedAnimeResult{
				ID:           orVal(hit.Source["anilist_id"], hit.Source["id"]),
				Title:        hit.Source["title"],
				TitleEnglish: hit.Source["title_english"],
				TitleRomaji:  hit.Source["title_romaji"],
				TitleNative:  hit.Source["title_native"],
				CoverImage:   hit.Source["cover_image"],
				Format:       hit.Source["format"],
				SeasonYear:   hit.Source["season_year"],
				Season:       hit.Source["season"],
				AverageScore: hit.Source["average_score"],
				Score:        matchQuality(displayName, qLower, qWords),
				ESScore:      hit.Score,
				Highlights:   hit.Highlight,
			}
		}
		results.Anime = items
	}

	if typeSet["staff"] && idx < len(msResult.Responses) {
		resp := msResult.Responses[idx]
		idx++
		totals.Staff = resp.totalValue()
		items := make([]unifiedStaffResult, len(resp.Hits.Hits))
		for i, hit := range resp.Hits.Hits {
			displayName := strOr(hit.Source["name_en"], hit.Source["name"])
			items[i] = unifiedStaffResult{
				ID:         orVal(hit.Source["staff_id"], hit.ID),
				Name:       hit.Source["name"],
				NameEn:     hit.Source["name_en"],
				NameJa:     hit.Source["name_ja"],
				Picture:    hit.Source["image"],
				Score:      matchQuality(displayName, qLower, qWords),
				ESScore:    hit.Score,
				Highlights: hit.Highlight,
			}
		}
		results.Staff = items
	}

	if typeSet["studios"] && idx < len(msResult.Responses) {
		resp := msResult.Responses[idx]
		totals.Studios = resp.totalValue()
		items := make([]unifiedStudioResult, len(resp.Hits.Hits))
		for i, hit := range resp.Hits.Hits {
			displayName := strOr(hit.Source["name"])
			items[i] = unifiedStudioResult{
				StudioID:   orVal(hit.Source["id"], hit.ID),
				Name:       hit.Source["name"],
				ImageURL:   hit.Source["image_url"],
				Score:      matchQuality(displayName, qLower, qWords),
				ESScore:    hit.Score,
				Highlights: hit.Highlight,
			}
		}
		results.Studios = items
	}

	httputil.JSON(w, http.StatusOK, unifiedSearchResponse{
		Success:  true,
		Query:    q,
		Results:  results,
		Total:    totals,
		TotalAll: totals.Anime + totals.Staff + totals.Studios,
	})
}

// --- helpers ---

type searchHit struct {
	Index     string         `json:"_index"`
	ID        string         `json:"_id"`
	Score     float64        `json:"_score"`
	Source    map[string]any `json:"_source"`
	Highlight map[string]any `json:"highlight,omitempty"`
}

type searchResponse struct {
	Hits struct {
		Total json.RawMessage `json:"total"`
		Hits  []searchHit     `json:"hits"`
	} `json:"hits"`
	Error *json.RawMessage `json:"error,omitempty"`
}

func (sr searchResponse) totalValue() int {
	// total can be {"value":N,"relation":"eq"} or just N.
	var obj struct {
		Value int `json:"value"`
	}
	if err := json.Unmarshal(sr.Hits.Total, &obj); err == nil {
		return obj.Value
	}
	var n int
	_ = json.Unmarshal(sr.Hits.Total, &n)
	return n
}

func (h *Handler) doSearch(index string, body map[string]any) ([]searchHit, int, error) {
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(body)

	res, err := h.es.Search(
		h.es.Search.WithIndex(index),
		h.es.Search.WithBody(&buf),
	)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = res.Body.Close() }()

	var result searchResponse
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		return nil, 0, err
	}

	return result.Hits.Hits, result.totalValue(), nil
}

func (h *Handler) indexExists(index string) (bool, error) {
	const cacheTTL = 60 * time.Second

	h.indexCacheMu.RLock()
	if t, ok := h.indexCacheTime[index]; ok && time.Since(t) < cacheTTL {
		v := h.indexCacheValue[index]
		h.indexCacheMu.RUnlock()
		return v, nil
	}
	h.indexCacheMu.RUnlock()

	res, err := h.es.Indices.Exists([]string{index})
	if err != nil {
		return false, err
	}
	_ = res.Body.Close()
	exists := res.StatusCode == 200

	h.indexCacheMu.Lock()
	h.indexCacheTime[index] = time.Now()
	h.indexCacheValue[index] = exists
	h.indexCacheMu.Unlock()

	return exists, nil
}

func buildAnimeSearchQuery(q string, limit, from int, includeAdult, fuzzy bool, mediaType, format string, yearMin, yearMax *int, eras []string, sort, sortOrder string) map[string]any {
	filters := []any{}

	switch mediaType {
	case "manga":
		filters = append(filters, map[string]any{"terms": map[string]any{"format": []string{"MANGA", "NOVEL", "ONE_SHOT"}}})
	case "anime":
		filters = append(filters, map[string]any{"terms": map[string]any{"format": []string{"TV", "MOVIE", "OVA", "ONA", "SPECIAL"}}})
	}

	if format != "" {
		filters = append(filters, map[string]any{"term": map[string]any{"format": format}})
	}

	if yearMin != nil || yearMax != nil {
		rangeQ := map[string]any{}
		if yearMin != nil {
			rangeQ["gte"] = *yearMin
		}
		if yearMax != nil {
			rangeQ["lte"] = *yearMax
		}
		filters = append(filters, map[string]any{"range": map[string]any{"season_year": rangeQ}})
	}

	if len(eras) > 0 {
		eraConditions := []any{}
		for _, era := range eras {
			switch era {
			case "pre-1960":
				eraConditions = append(eraConditions, map[string]any{"range": map[string]any{"season_year": map[string]any{"lt": 1960}}})
			case "1960s-1980s":
				eraConditions = append(eraConditions, map[string]any{"range": map[string]any{"season_year": map[string]any{"gte": 1960, "lt": 1990}}})
			case "1990s-2000s":
				eraConditions = append(eraConditions, map[string]any{"range": map[string]any{"season_year": map[string]any{"gte": 1990, "lt": 2010}}})
			case "2010s":
				eraConditions = append(eraConditions, map[string]any{"range": map[string]any{"season_year": map[string]any{"gte": 2010, "lt": 2020}}})
			case "2020s":
				eraConditions = append(eraConditions, map[string]any{"range": map[string]any{"season_year": map[string]any{"gte": 2020, "lt": 2030}}})
			}
		}
		if len(eraConditions) == 1 {
			filters = append(filters, eraConditions[0])
		} else if len(eraConditions) > 1 {
			filters = append(filters, map[string]any{"bool": map[string]any{"should": eraConditions, "minimum_should_match": 1}})
		}
	}

	multiMatch := map[string]any{
		"query": q, "fields": []string{
			"title^4", "title_english^3", "title_romaji^3", "title_native^2",
			// Space/star-insensitive sub-fields: let "yuyuhakusho" match
			// "Yu Yu Hakusho" and "yugioh" match "Yu☆Gi☆Oh!". Lower boost so
			// normal token matches still win when they exist.
			"title.joined^2", "title_english.joined^1.5", "title_romaji.joined",
		},
		"type": "best_fields",
	}
	if fuzzy {
		multiMatch["fuzziness"] = "AUTO"
	}

	boolQ := map[string]any{
		"should": []any{
			map[string]any{"multi_match": multiMatch},
			map[string]any{"match": map[string]any{
				"title": map[string]any{"query": q, "operator": "and", "boost": 2},
			}},
		},
		"filter": filters,
	}

	if !includeAdult {
		boolQ["must_not"] = []any{
			map[string]any{"term": map[string]any{"is_adult": true}},
		}
	}

	query := map[string]any{
		"query": map[string]any{"bool": boolQ},
		"size":  limit,
		"from":  from,
		"_source": []string{
			"id", "anilist_id", "title", "title_english", "title_romaji", "title_native",
			"cover_image", "format", "season_year", "season", "average_score", "is_adult",
		},
		"highlight": map[string]any{
			"fields": map[string]any{
				"title": map[string]any{}, "title_english": map[string]any{}, "title_romaji": map[string]any{},
			},
		},
	}

	switch sort {
	case "score":
		query["sort"] = []any{map[string]any{"average_score": map[string]any{"order": sortOrder, "missing": "_last"}}, "_score"}
	case "year":
		query["sort"] = []any{map[string]any{"season_year": map[string]any{"order": sortOrder, "missing": "_last"}}, "_score"}
	case "title":
		query["sort"] = []any{map[string]any{"title.keyword": map[string]any{"order": sortOrder, "missing": "_last"}}, "_score"}
	}

	return query
}

func writeNDJSON(buf *bytes.Buffer, v any) {
	_ = json.NewEncoder(buf).Encode(v)
}

// matchQuality calculates string containment quality.
// queryLower and queryWords should be pre-computed once per search request
// via strings.ToLower(query) and strings.Fields(queryLower).
func matchQuality(displayName, queryLower string, queryWords []string) float64 {
	name := strings.ToLower(displayName)

	if name == queryLower {
		return 1.0
	}
	if strings.HasPrefix(name, queryLower) {
		return 0.9
	}
	if strings.Contains(name, queryLower) {
		return 0.8
	}

	if len(queryWords) > 0 {
		allPresent := true
		for _, w := range queryWords {
			if !strings.Contains(name, w) {
				allPresent = false
				break
			}
		}
		if allPresent {
			return 0.7
		}
	}

	return 0.5
}

// strOr returns the first non-empty string from the values.
func strOr(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// orVal returns the first non-nil value.
func orVal(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}
