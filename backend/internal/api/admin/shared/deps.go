package shared

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/enrichment"
	"anigraph/backend/internal/preprocessor"
	"anigraph/backend/internal/recommendations"
	"anigraph/backend/internal/sakugabooru"
	"anigraph/backend/internal/scraper"
	studioSvc "anigraph/backend/internal/studio"
)

// Deps holds all shared dependencies for admin sub-handlers.
type Deps struct {
	PG    *pgxpool.Pool
	ES    *elasticsearch.Client
	Neo4j neo4j.DriverWithContext

	// Direct service references (no Connect/httptest overhead).
	EnrichmentSvc      *enrichment.Service
	ScraperSvc         *scraper.Service
	SakugabooruSvc     *sakugabooru.Service
	StudioSvc          *studioSvc.Service
	PreprocessorSvc    *preprocessor.Service
	RecommendationsSvc *recommendations.Service
}

// NewDeps creates a Deps with all dependencies wired up.
func NewDeps(
	pg *pgxpool.Pool,
	es *elasticsearch.Client,
	n4j neo4j.DriverWithContext,
	sc *scraper.Service,
	en *enrichment.Service,
	sak *sakugabooru.Service,
	stu *studioSvc.Service,
	pre *preprocessor.Service,
	rec *recommendations.Service,
) *Deps {
	return &Deps{
		PG:                 pg,
		ES:                 es,
		Neo4j:              n4j,
		EnrichmentSvc:      en,
		ScraperSvc:         sc,
		SakugabooruSvc:     sak,
		StudioSvc:          stu,
		PreprocessorSvc:    pre,
		RecommendationsSvc: rec,
	}
}

// NeoSessionConfig returns default Neo4j session config for writes.
func NeoSessionConfig() neo4j.SessionConfig {
	return neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite}
}

// NeoReadSessionConfig returns default Neo4j session config for reads.
func NeoReadSessionConfig() neo4j.SessionConfig {
	return neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead}
}

// NeoInt safely converts a Neo4j value to int64.
func NeoInt(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int:
		return int64(val)
	case float64:
		return int64(val)
	default:
		return 0
	}
}

// DecodeJSON decodes JSON from a reader into dest.
func DecodeJSON(r io.Reader, dest any) error {
	return json.NewDecoder(r).Decode(dest)
}

// ReadBodyJSON decodes JSON request body into dest. Returns false if decoding fails
// (error already written to response).
func ReadBodyJSON(w http.ResponseWriter, r *http.Request, dest any) bool {
	if err := json.NewDecoder(r.Body).Decode(dest); err != nil {
		httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("Invalid request body: %v", err))
		return false
	}
	return true
}

// Deref safely dereferences a *string, returning nil if pointer is nil.
func Deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// DerefInt safely dereferences a *int32, returning nil if pointer is nil.
func DerefInt(i *int32) any {
	if i == nil {
		return nil
	}
	return *i
}

// DerefFloat safely dereferences a *float64, returning nil if pointer is nil.
func DerefFloat(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// JoinInts joins a slice of int32 into a comma-separated string.
func JoinInts(ids []int32) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = fmt.Sprintf("%d", id)
	}
	return strings.Join(s, ",")
}

// ESIndexSettings contains the shared Elasticsearch index settings with autocomplete analyzers.
var ESIndexSettings = map[string]any{
	"analysis": map[string]any{
		"char_filter": map[string]any{
			// Strip decorative star characters before tokenization so titles like
			// "Yu☆Gi☆Oh!" and "Yuu☆Yuu☆Hakusho" collapse into a single letter run
			// ("YuGiOh!", "YuuYuuHakusho") and become matchable without the stars.
			// Applied on both index and search analyzers, so pasting the real
			// starred title still matches too.
			"strip_decorative_stars": map[string]any{
				"type": "mapping",
				"mappings": []string{
					"☆=>", "★=>", "✩=>", "✰=>", "⭐=>",
				},
			},
			// Like strip_decorative_stars, but also removes spaces ( ) so the
			// whole title collapses into one run. Powers the ".joined" sub-field,
			// which makes space-insensitive queries work: "yuyuhakusho" matches
			// "Yu Yu Hakusho", "yugioh" matches "Yu☆Gi☆Oh!".
			"strip_stars_and_spaces": map[string]any{
				"type": "mapping",
				"mappings": []string{
					"☆=>", "★=>", "✩=>", "✰=>", "⭐=>", "\\u0020=>",
				},
			},
		},
		"analyzer": map[string]any{
			"autocomplete_analyzer": map[string]any{
				"type": "custom", "tokenizer": "autocomplete_tokenizer",
				"char_filter": []string{"strip_decorative_stars"},
				"filter":      []string{"lowercase", "asciifolding"},
			},
			"autocomplete_search_analyzer": map[string]any{
				"type": "custom", "tokenizer": "standard",
				"char_filter": []string{"strip_decorative_stars"},
				"filter":      []string{"lowercase", "asciifolding"},
			},
			// Space/star-insensitive variants for the ".joined" sub-field.
			"join_analyzer": map[string]any{
				"type": "custom", "tokenizer": "autocomplete_tokenizer",
				"char_filter": []string{"strip_stars_and_spaces"},
				"filter":      []string{"lowercase", "asciifolding"},
			},
			"join_search_analyzer": map[string]any{
				"type": "custom", "tokenizer": "standard",
				"char_filter": []string{"strip_stars_and_spaces"},
				"filter":      []string{"lowercase", "asciifolding"},
			},
		},
		"tokenizer": map[string]any{
			"autocomplete_tokenizer": map[string]any{
				"type": "edge_ngram", "min_gram": 2, "max_gram": 20,
				"token_chars": []string{"letter", "digit"},
			},
		},
	},
}

// ESAutocompleteText returns an ES text field mapping with autocomplete analyzers.
// It includes a ".joined" sub-field that strips spaces and decorative stars, so
// space-insensitive queries match (e.g. "yuyuhakusho" -> "Yu Yu Hakusho").
func ESAutocompleteText(hasStandard bool) map[string]any {
	fields := map[string]any{
		"keyword": map[string]any{"type": "keyword"},
		"joined": map[string]any{
			"type": "text", "analyzer": "join_analyzer",
			"search_analyzer": "join_search_analyzer",
		},
	}
	if hasStandard {
		fields["standard"] = map[string]any{"type": "text"}
	}
	return map[string]any{
		"type": "text", "analyzer": "autocomplete_analyzer",
		"search_analyzer": "autocomplete_search_analyzer", "fields": fields,
	}
}

// FetchARMData downloads the ARM (Anime Relations Mapping) dataset.
func FetchARMData() (map[int32]int32, error) {
	resp, err := http.Get("https://raw.githubusercontent.com/kawaiioverflow/arm/master/arm.json")
	if err != nil {
		return nil, fmt.Errorf("fetch ARM data: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ARM data HTTP %d", resp.StatusCode)
	}

	var entries []struct {
		AnilistID *int32 `json:"anilist_id"`
		MalID     *int32 `json:"mal_id"`
	}

	if err := DecodeJSON(resp.Body, &entries); err != nil {
		return nil, fmt.Errorf("decode ARM data: %w", err)
	}

	m := make(map[int32]int32, len(entries))
	for _, e := range entries {
		if e.AnilistID != nil && e.MalID != nil {
			m[*e.AnilistID] = *e.MalID
		}
	}
	return m, nil
}

// WikidataResult holds the result of a Wikidata enrichment lookup.
type WikidataResult struct {
	AnilistID                                                                                          int32
	WikidataQID, Method, WikipediaEn, WikipediaJa                                                      string
	LivechartID, NotifyID, TvdbID, TmdbMovieID, TmdbTvID, TvmazeID, MywaifulistID, UnconsentingMediaID string
	MalID                                                                                              int32
	AnnID, AnimeplanetSlug                                                                             string
}
