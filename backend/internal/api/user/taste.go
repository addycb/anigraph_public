package user

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

func possessive(name string) string {
	if strings.HasSuffix(name, "s") {
		return "'"
	}
	return "'s"
}

// TasteProfile struct holds the computed taste profile result.
type TasteProfile struct {
	TasteSummary       string
	TotalFavorites     int
	TopGenres          []string
	TopTags            []string
	PreferredEra       string
	Patterns           []hiddenPattern
	StaffResults       []staffResult
	StudioResults      []studioResult
	PreferredStaffIDs  []int
	PreferredStudioIDs []int
	GenreVector        map[string]float64
	TagVector          map[string]float64
	StaffVector        map[string]float64
}

type staffResult struct {
	StaffID     int
	NameEn      string
	Appearances int
	Roles       []string
}

type studioResult struct {
	StudioID    int
	Name        string
	Appearances int
}

// ComputeTaste computes a taste profile from a user's favorited anime.
// Returns nil if the user has fewer than 3 favorites.
func ComputeTaste(ctx context.Context, pg *pgxpool.Pool, userID string) (*TasteProfile, error) {
	return computeTasteForScope(ctx, pg, userID, nil)
}

func ComputeTasteForList(ctx context.Context, pg *pgxpool.Pool, userID string, listID int) (*TasteProfile, error) {
	return computeTasteForScope(ctx, pg, userID, &listID)
}

func computeTasteForScope(ctx context.Context, pg *pgxpool.Pool, userID string, listID *int) (*TasteProfile, error) {
	// Fetch favorites.
	query := `SELECT a.id, a.anilist_id, a.season_year, a.format, a.genre_names, a.tag_names, a.studio_names, a.average_score, uli.added_at
		 FROM user_list_items uli
		 JOIN user_lists ul ON uli.list_id = ul.id
		 JOIN anime a ON uli.anime_id = a.id
		 WHERE ul.user_id = $1`
	args := []any{userID}
	if listID == nil {
		query += ` AND ul.list_type = 'favorites'`
	} else {
		query += ` AND ul.id = $2`
		args = append(args, *listID)
	}
	query += ` ORDER BY uli.added_at DESC`

	rows, err := pg.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("fetch favorites: %w", err)
	}
	defer rows.Close()

	type favorite struct {
		animeID    int
		seasonYear *int
		genres     []string
		tags       []string
	}

	var favorites []favorite
	var animeIDs []int

	for rows.Next() {
		var f favorite
		var anilistID int
		var format *string
		var studioNames []string
		var avgScore *float64
		var addedAt any
		if err := rows.Scan(&f.animeID, &anilistID, &f.seasonYear, &format,
			&f.genres, &f.tags, &studioNames, &avgScore, &addedAt); err != nil {
			continue
		}
		favorites = append(favorites, f)
		animeIDs = append(animeIDs, f.animeID)
	}

	if len(favorites) < 3 {
		return nil, nil // not enough favorites
	}

	totalFavorites := len(favorites)

	// Count genres, tags, eras.
	genreCount := map[string]int{}
	tagCount := map[string]int{}
	eraCount := map[string]int{}

	for _, f := range favorites {
		for _, g := range f.genres {
			genreCount[g]++
		}
		for _, t := range f.tags {
			tagCount[t]++
		}
		if f.seasonYear != nil {
			decade := (*f.seasonYear / 10) * 10
			era := fmt.Sprintf("%ds", decade)
			eraCount[era]++
		}
	}

	topGenres := topN(genreCount, 5)
	topTags := topN(tagCount, 10)

	preferredEra := "2010s"
	if e := topN(eraCount, 1); len(e) > 0 {
		preferredEra = e[0]
	}

	// Fetch staff from favorited anime.
	staffRows, err := pg.Query(ctx,
		`SELECT s.id, s.name_en, COUNT(DISTINCT ast.anime_id)::int, array_agg(DISTINCT r)
		 FROM anime_staff ast
		 CROSS JOIN LATERAL unnest(ast.role) as r
		 JOIN staff s ON ast.staff_id = s.id
		 WHERE ast.anime_id = ANY($1)
		 GROUP BY s.id, s.name_en
		 HAVING COUNT(DISTINCT ast.anime_id) >= 2
		 ORDER BY COUNT(DISTINCT ast.anime_id) DESC
		 LIMIT 20`,
		animeIDs)
	if err != nil {
		return nil, fmt.Errorf("fetch staff: %w", err)
	}
	defer staffRows.Close()

	var staffResults []staffResult
	var preferredStaffIDs []int
	for staffRows.Next() {
		var s staffResult
		if err := staffRows.Scan(&s.StaffID, &s.NameEn, &s.Appearances, &s.Roles); err != nil {
			continue
		}
		staffResults = append(staffResults, s)
		preferredStaffIDs = append(preferredStaffIDs, s.StaffID)
	}

	// Fetch studios.
	studioDBRows, err := pg.Query(ctx,
		`SELECT st.id, st.name, COUNT(*)::int
		 FROM anime_studio ast
		 JOIN studio st ON ast.studio_id = st.id
		 WHERE ast.anime_id = ANY($1)
		 GROUP BY st.id, st.name
		 HAVING COUNT(*) >= 2
		 ORDER BY COUNT(*) DESC
		 LIMIT 10`,
		animeIDs)
	if err != nil {
		return nil, fmt.Errorf("fetch studios: %w", err)
	}
	defer studioDBRows.Close()

	var studioResults []studioResult
	var preferredStudioIDs []int
	for studioDBRows.Next() {
		var s studioResult
		if err := studioDBRows.Scan(&s.StudioID, &s.Name, &s.Appearances); err != nil {
			continue
		}
		studioResults = append(studioResults, s)
		preferredStudioIDs = append(preferredStudioIDs, s.StudioID)
	}

	// Build normalized vectors.
	genreVector := normalizeMap(genreCount)
	tagVector := normalizeMap(tagCount)

	staffVector := map[string]float64{}
	for _, s := range staffResults {
		staffVector[strconv.Itoa(s.StaffID)] = float64(s.Appearances) / float64(totalFavorites)
	}

	// Detect hidden patterns.
	// NOTE: As of 2026-04-27, the frontend no longer renders hiddenPatterns —
	// the current count-based templates (staff affinity, genre clustering,
	// studio loyalty) just restate data already shown as chips elsewhere on
	// the taste profile page. Output is still computed and persisted so the
	// API contract is unchanged; revisit once detectPatterns produces
	// genuinely non-obvious cross-axis insights worth surfacing.
	patterns := detectPatterns(staffResults, studioResults, genreCount, totalFavorites)

	// Taste summary.
	topGenre := "Varied"
	if len(topGenres) > 0 {
		topGenre = topGenres[0]
	}
	tasteSummary := topGenre + " Enthusiast"
	if len(topGenres) > 1 {
		tasteSummary = topGenre + " & " + topGenres[1] + " Enthusiast"
	}

	return &TasteProfile{
		TasteSummary:       tasteSummary,
		TotalFavorites:     totalFavorites,
		TopGenres:          topGenres,
		TopTags:            topTags,
		PreferredEra:       preferredEra,
		Patterns:           patterns,
		StaffResults:       staffResults,
		StudioResults:      studioResults,
		PreferredStaffIDs:  preferredStaffIDs,
		PreferredStudioIDs: preferredStudioIDs,
		GenreVector:        genreVector,
		TagVector:          tagVector,
		StaffVector:        staffVector,
	}, nil
}

// SaveTasteProfile persists the computed profile and invalidates cached recommendations.
func SaveTasteProfile(ctx context.Context, pg *pgxpool.Pool, userID string, p *TasteProfile) error {
	return saveTasteProfileForScope(ctx, pg, userID, nil, p)
}

func SaveTasteProfileForList(ctx context.Context, pg *pgxpool.Pool, userID string, listID int, p *TasteProfile) error {
	return saveTasteProfileForScope(ctx, pg, userID, &listID, p)
}

func saveTasteProfileForScope(ctx context.Context, pg *pgxpool.Pool, userID string, listID *int, p *TasteProfile) error {
	tx, err := pg.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	genreVectorJSON, _ := json.Marshal(p.GenreVector)
	tagVectorJSON, _ := json.Marshal(p.TagVector)
	staffVectorJSON, _ := json.Marshal(p.StaffVector)
	patternsJSON, _ := json.Marshal(p.Patterns)

	_, err = tx.Exec(ctx,
		`INSERT INTO user_taste_profiles (
			user_id, list_id, preferred_staff_ids, preferred_studio_ids,
			preferred_genre_names, preferred_tag_names, preferred_era,
			genre_vector, tag_vector, staff_vector,
			total_favorites, taste_summary, hidden_patterns,
			last_computed
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, CURRENT_TIMESTAMP)
		ON CONFLICT (user_id, COALESCE(list_id, 0)) DO UPDATE SET
			preferred_staff_ids = $3,
			preferred_studio_ids = $4,
			preferred_genre_names = $5,
			preferred_tag_names = $6,
			preferred_era = $7,
			genre_vector = $8,
			tag_vector = $9,
			staff_vector = $10,
			total_favorites = $11,
			taste_summary = $12,
			hidden_patterns = $13,
			last_computed = CURRENT_TIMESTAMP`,
		userID,
		listID,
		p.PreferredStaffIDs, p.PreferredStudioIDs,
		p.TopGenres, p.TopTags, p.PreferredEra,
		string(genreVectorJSON), string(tagVectorJSON), string(staffVectorJSON),
		p.TotalFavorites, p.TasteSummary, string(patternsJSON),
	)
	if err != nil {
		return fmt.Errorf("upsert profile: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func detectPatterns(staff []staffResult, studios []studioResult, genreCount map[string]int, totalFavorites int) []hiddenPattern {
	var patterns []hiddenPattern

	// Staff affinity.
	for _, s := range staff {
		if s.Appearances < 3 {
			continue
		}
		confidence := int(math.Min(float64(s.Appearances)/float64(totalFavorites)*100, 100))
		if confidence >= 40 {
			roles := strings.Join(s.Roles, ", ")
			surprise := "low"
			if confidence >= 70 {
				surprise = "high"
			} else if confidence >= 50 {
				surprise = "medium"
			}
			patterns = append(patterns, hiddenPattern{
				Pattern:    fmt.Sprintf("You frequently enjoy %s"+possessive(s.NameEn)+" work", s.NameEn),
				Confidence: confidence,
				Evidence: []string{
					fmt.Sprintf("%d of your %d favorites feature their work", s.Appearances, totalFavorites),
					fmt.Sprintf("Primary roles: %s", roles),
				},
				Insight:  fmt.Sprintf("%d of your favorites feature %s. Their work appears frequently in your favorites.", s.Appearances, s.NameEn),
				Surprise: surprise,
			})
		}
	}

	// Genre clustering.
	if len(genreCount) > 0 {
		domGenre, domCount := topEntry(genreCount)
		if domCount >= totalFavorites*4/10 {
			pct := domCount * 100 / totalFavorites
			patterns = append(patterns, hiddenPattern{
				Pattern:    fmt.Sprintf("Strong %s preference", domGenre),
				Confidence: pct,
				Evidence: []string{
					fmt.Sprintf("%d of %d favorites are %s", domCount, totalFavorites, domGenre),
					fmt.Sprintf("%d%% of your favorites share this genre", pct),
				},
				Insight:  fmt.Sprintf("%s appears most frequently in your favorites.", domGenre),
				Surprise: "low",
			})
		}
	}

	// Studio loyalty.
	if len(studios) > 0 && studios[0].Appearances >= 3 {
		s := studios[0]
		pct := s.Appearances * 100 / totalFavorites
		patterns = append(patterns, hiddenPattern{
			Pattern:    fmt.Sprintf("%s loyalty", s.Name),
			Confidence: pct,
			Evidence: []string{
				fmt.Sprintf("%d of your favorites are from this studio", s.Appearances),
			},
			Insight:  fmt.Sprintf("You've favorited %d %s productions.", s.Appearances, s.Name),
			Surprise: "medium",
		})
	}

	sort.Slice(patterns, func(i, j int) bool {
		if patterns[i].Confidence != patterns[j].Confidence {
			return patterns[i].Confidence > patterns[j].Confidence
		}
		return patterns[i].Pattern < patterns[j].Pattern
	})

	return patterns
}
