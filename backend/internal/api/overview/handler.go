package overview

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/graphpayload"
)

// stripGraphPrefix removes "anime-" or "staff-" prefix and returns the numeric ID.
func stripGraphPrefix(id string) int {
	s := id
	if strings.HasPrefix(s, "anime-") {
		s = s[6:]
	} else if strings.HasPrefix(s, "staff-") {
		s = s[6:]
	}
	n, _ := strconv.Atoi(s)
	return n
}

// featuredEntry defines a hardcoded "From the team behind..." carousel.
type featuredEntry struct {
	AnimeID      int      `json:"animeId"`
	Title        string   `json:"title"`
	GenreFilter  []string `json:"-"` // filter related anime by genre (all must match)
	FormatFilter []string `json:"-"` // filter related anime by format
}

// graphNode is the minimal shape of a node in the cached graph JSON.
// IDs are strings because graph nodes use prefixed IDs (e.g. "anime-165", "staff-12345").
type graphNode struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	Label        string `json:"label"`
	Image        string `json:"image"`
	AverageScore *int   `json:"averageScore"`
	Format       string `json:"format"`
	Season       string `json:"season"`
	SeasonYear   *int   `json:"seasonYear"`
}

type graphLink struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type graphData struct {
	Center string      `json:"center"`
	Nodes  []graphNode `json:"nodes"`
	Links  []graphLink `json:"links"`
}

type relatedAnime struct {
	ID           int    `json:"id"`
	AnilistID    int    `json:"anilistId"`
	Title        string `json:"title"`
	CoverImage   string `json:"coverImage,omitempty"`
	AverageScore *int   `json:"averageScore,omitempty"`
	Format       string `json:"format,omitempty"`
	Season       string `json:"season,omitempty"`
	SeasonYear   *int   `json:"seasonYear,omitempty"`
	StaffCount   int    `json:"staffCount"`
}

type featuredResult struct {
	AnimeID    int              `json:"animeId"`
	Title      string           `json:"title"`
	StaffTotal int              `json:"staffTotal"`
	Items      []map[string]any `json:"items"`
}

type overviewResponse struct {
	FeaturedConnections []featuredResult `json:"featuredConnections"`
	FilteredCarousel    *featuredResult  `json:"filteredCarousel"`
	MostDocumented      []map[string]any `json:"mostDocumented"`
	Genres              []string         `json:"genres"`
}

type Handler struct {
	pg     *pgxpool.Pool
	cached []byte // pre-serialized JSON response
}

var logger = slog.Default().With("component", "overview")

func NewHandler(pg *pgxpool.Pool) *Handler {
	return &Handler{pg: pg}
}

// Precompute builds the overview data once. Call this at server startup.
func (h *Handler) Precompute(ctx context.Context) {
	featured := []featuredEntry{
		{AnimeID: 1, Title: "Cowboy Bebop"},
	}
	filtered := featuredEntry{
		AnimeID:      9756,
		Title:        "Madoka Magica",
		GenreFilter:  []string{"Fantasy"},
		FormatFilter: []string{"TV"},
	}

	resp := overviewResponse{}

	// Featured connections.
	for _, f := range featured {
		result := h.computeFeatured(ctx, f)
		resp.FeaturedConnections = append(resp.FeaturedConnections, result)
	}

	// Filtered carousel.
	filteredResult := h.computeFeatured(ctx, filtered)
	resp.FilteredCarousel = &filteredResult

	// Most documented works.
	resp.MostDocumented = h.queryMostDocumented(ctx)

	// Genres.
	resp.Genres = h.queryGenres(ctx)

	data, err := json.Marshal(map[string]any{
		"success": true,
		"data":    resp,
	})
	if err != nil {
		logger.Error("failed to marshal overview response", "error", err)
		return
	}
	h.cached = data
	logger.Info("overview precomputed",
		"bytes", len(data),
		"featured_count", len(resp.FeaturedConnections),
		"filtered_count", len(resp.FilteredCarousel.Items),
		"documented_count", len(resp.MostDocumented),
		"genre_count", len(resp.Genres),
	)
}

// Get handles GET /api/overview — returns the precomputed overview data.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	if h.cached == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "Overview data not yet available")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(h.cached)
}

// computeFeatured parses a cached graph and extracts related anime ranked by shared staff.
func (h *Handler) computeFeatured(ctx context.Context, entry featuredEntry) featuredResult {
	result := featuredResult{
		AnimeID: entry.AnimeID,
		Title:   entry.Title,
		Items:   []map[string]any{},
	}

	var graphJSON []byte
	err := h.pg.QueryRow(ctx,
		"SELECT graph_data::text FROM anime_graph_cache WHERE anilist_id = $1", entry.AnimeID).Scan(&graphJSON)
	if err != nil {
		logger.Warn("no graph for featured entry", "anime_id", entry.AnimeID, "title", entry.Title, "error", err)
		return result
	}

	decoded, err := graphpayload.Decode(graphJSON)
	if err != nil {
		logger.Warn("bad graph payload", "anime_id", entry.AnimeID, "error", err)
		return result
	}

	gd := graphData{
		Center: decoded.Center,
		Nodes:  make([]graphNode, 0, len(decoded.Nodes)),
		Links:  make([]graphLink, 0, len(decoded.Links)),
	}
	for _, node := range decoded.Nodes {
		var image, format, season string
		if s, ok := node.Image.(string); ok {
			image = s
		}
		if s, ok := node.Format.(string); ok {
			format = s
		}
		if s, ok := node.Season.(string); ok {
			season = s
		}
		var averageScore *int
		if value, ok := toIntPointer(node.AverageScore); ok {
			averageScore = value
		}
		var seasonYear *int
		if value, ok := toIntPointer(node.SeasonYear); ok {
			seasonYear = value
		}
		gd.Nodes = append(gd.Nodes, graphNode{
			ID:           node.ID,
			Type:         node.Type,
			Label:        node.Label,
			Image:        image,
			AverageScore: averageScore,
			Format:       format,
			Season:       season,
			SeasonYear:   seasonYear,
		})
	}
	for _, link := range decoded.Links {
		gd.Links = append(gd.Links, graphLink{
			Source: link.Source,
			Target: link.Target,
		})
	}

	centerStr := gd.Center

	// Build node lookup.
	nodeMap := make(map[string]graphNode, len(gd.Nodes))
	for _, n := range gd.Nodes {
		nodeMap[n.ID] = n
	}

	// Count shared staff per related anime.
	centerStaff := make(map[string]bool)
	staffCounts := make(map[string]*relatedAnime)

	for _, link := range gd.Links {
		srcID := link.Source
		tgtID := link.Target
		src := nodeMap[srcID]
		tgt := nodeMap[tgtID]

		// Center → staff links.
		if src.Type == "anime" && srcID == centerStr && tgt.Type == "staff" {
			centerStaff[tgtID] = true
		}

		// Staff → related anime links.
		if src.Type == "staff" && tgt.Type == "anime" && tgtID != centerStr {
			// Format filter.
			if len(entry.FormatFilter) > 0 && !contains(entry.FormatFilter, tgt.Format) {
				continue
			}

			if existing, ok := staffCounts[tgtID]; ok {
				existing.StaffCount++
			} else {
				numericID := stripGraphPrefix(tgt.ID)
				staffCounts[tgtID] = &relatedAnime{
					ID:           numericID,
					AnilistID:    numericID,
					Title:        tgt.Label,
					CoverImage:   tgt.Image,
					AverageScore: tgt.AverageScore,
					Format:       tgt.Format,
					Season:       tgt.Season,
					SeasonYear:   tgt.SeasonYear,
					StaffCount:   1,
				}
			}
		}
	}

	result.StaffTotal = len(centerStaff)

	// Sort by shared staff count.
	items := make([]*relatedAnime, 0, len(staffCounts))
	for _, v := range staffCounts {
		items = append(items, v)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].StaffCount != items[j].StaffCount {
			return items[i].StaffCount > items[j].StaffCount
		}
		return items[i].ID < items[j].ID
	})

	// Genre filter (if specified).
	if len(entry.GenreFilter) > 0 {
		items = h.filterByGenre(ctx, items, entry.GenreFilter)
	}

	// Take top 12 and enrich with descriptions.
	if len(items) > 12 {
		items = items[:12]
	}

	result.Items = h.enrichItems(ctx, items)
	return result
}

func toIntPointer(value any) (*int, bool) {
	switch v := value.(type) {
	case float64:
		n := int(v)
		return &n, true
	case int:
		n := v
		return &n, true
	case int32:
		n := int(v)
		return &n, true
	case int64:
		n := int(v)
		return &n, true
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return nil, false
		}
		converted := int(n)
		return &converted, true
	default:
		return nil, false
	}
}

// filterByGenre filters related anime to only those matching all specified genres.
func (h *Handler) filterByGenre(ctx context.Context, items []*relatedAnime, genres []string) []*relatedAnime {
	if len(items) == 0 || len(genres) == 0 {
		return items
	}

	ids := make([]int, len(items))
	for i, item := range items {
		ids[i] = item.AnilistID
	}

	// Query which of these anime have all required genres.
	rows, err := h.pg.Query(ctx, `
		SELECT a.anilist_id
		FROM anime a
		JOIN anime_genre ag ON ag.anime_id = a.id
		JOIN genre g ON g.id = ag.genre_id
		WHERE a.anilist_id = ANY($1::int[]) AND g.name = ANY($2::text[])
		GROUP BY a.anilist_id
		HAVING COUNT(DISTINCT g.name) = $3`, ids, genres, len(genres))
	if err != nil {
		logger.Error("genre filter query error", "error", err)
		return items
	}
	defer rows.Close()

	matching := make(map[int]bool)
	for rows.Next() {
		var id int
		_ = rows.Scan(&id)
		matching[id] = true
	}

	filtered := make([]*relatedAnime, 0)
	for _, item := range items {
		if matching[item.AnilistID] {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// enrichItems fetches descriptions and cover image variants, returning the final map slice.
func (h *Handler) enrichItems(ctx context.Context, items []*relatedAnime) []map[string]any {
	if len(items) == 0 {
		return []map[string]any{}
	}

	ids := make([]int, len(items))
	for i, item := range items {
		ids[i] = item.AnilistID
	}

	type enriched struct {
		Description          *string
		CoverImage           *string
		CoverImageLarge      *string
		CoverImageExtraLarge *string
	}
	enrichMap := make(map[int]*enriched)

	rows, err := h.pg.Query(ctx, `
		SELECT anilist_id, description, cover_image, cover_image_large, cover_image_extra_large
		FROM anime WHERE anilist_id = ANY($1::int[])`, ids)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id int
			var e enriched
			_ = rows.Scan(&id, &e.Description, &e.CoverImage, &e.CoverImageLarge, &e.CoverImageExtraLarge)
			enrichMap[id] = &e
		}
	}

	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		m := map[string]any{
			"id":           item.AnilistID,
			"anilistId":    item.AnilistID,
			"title":        item.Title,
			"coverImage":   item.CoverImage,
			"averageScore": item.AverageScore,
			"format":       item.Format,
			"season":       item.Season,
			"seasonYear":   item.SeasonYear,
			"staffCount":   item.StaffCount,
		}
		if e, ok := enrichMap[item.AnilistID]; ok {
			if e.Description != nil {
				m["description"] = *e.Description
			}
			if e.CoverImage != nil {
				m["coverImage"] = *e.CoverImage
			}
			if e.CoverImageLarge != nil {
				m["coverImage_large"] = *e.CoverImageLarge
			}
			if e.CoverImageExtraLarge != nil {
				m["coverImage_extraLarge"] = *e.CoverImageExtraLarge
			}
		}
		result = append(result, m)
	}
	return result
}

// queryMostDocumented returns the top 12 anime by staff count.
func (h *Handler) queryMostDocumented(ctx context.Context) []map[string]any {
	rows, err := h.pg.Query(ctx, `
		SELECT a.anilist_id, a.title, a.cover_image, a.cover_image_extra_large,
			a.cover_image_large, a.cover_image_medium, a.episodes, a.season,
			a.season_year, a.average_score::integer, a.popularity,
			a.format, a.description,
			(SELECT COUNT(DISTINCT staff_id) FROM anime_staff WHERE anime_id = a.id) as staff_count
		FROM anime a
		WHERE a.is_adult = false
			AND NOT (COALESCE(a.genre_names, ARRAY[]::text[]) && ARRAY['Hentai','Ecchi'])
			AND a.average_score IS NOT NULL
			AND (SELECT COUNT(DISTINCT staff_id) FROM anime_staff WHERE anime_id = a.id) >= 10
			AND a.format IN ('TV', 'MOVIE', 'OVA', 'ONA', 'SPECIAL', 'TV_SHORT', 'MUSIC')
		ORDER BY staff_count DESC NULLS LAST, a.average_score DESC NULLS LAST
		LIMIT 12`)
	if err != nil {
		logger.Error("most documented query error", "error", err)
		return []map[string]any{}
	}
	defer rows.Close()

	var list []map[string]any
	for rows.Next() {
		var anilistID int
		var title string
		var coverImage, coverImageXL, coverImageL, coverImageM *string
		var episodes *int
		var season *string
		var seasonYear, averageScore, popularity *int
		var formatVal, description *string
		var staffCount int64

		_ = rows.Scan(&anilistID, &title, &coverImage, &coverImageXL,
			&coverImageL, &coverImageM, &episodes, &season,
			&seasonYear, &averageScore, &popularity, &formatVal, &description,
			&staffCount)

		list = append(list, map[string]any{
			"id": anilistID, "anilistId": anilistID, "title": title,
			"coverImage": coverImage, "coverImage_extraLarge": coverImageXL,
			"coverImage_large": coverImageL, "coverImage_medium": coverImageM,
			"episodes": episodes, "season": season, "seasonYear": seasonYear,
			"averageScore": averageScore, "popularity": popularity,
			"format": formatVal, "description": description,
			"staffCount": staffCount,
		})
	}
	if list == nil {
		list = []map[string]any{}
	}
	return list
}

// queryGenres returns genre names sorted alphabetically, excluding adult genres.
func (h *Handler) queryGenres(ctx context.Context) []string {
	rows, err := h.pg.Query(ctx,
		"SELECT name FROM genre WHERE name IS NOT NULL AND name <> '' ORDER BY name")
	if err != nil {
		logger.Error("genres query error", "error", err)
		return []string{}
	}
	defer rows.Close()

	adultGenres := map[string]bool{"Hentai": true, "Ecchi": true}
	var genres []string
	for rows.Next() {
		var name string
		_ = rows.Scan(&name)
		if !adultGenres[name] {
			genres = append(genres, name)
		}
	}
	if genres == nil {
		genres = []string{}
	}
	return genres
}

func contains(slice []string, val string) bool {
	for _, s := range slice {
		if s == val {
			return true
		}
	}
	return false
}
