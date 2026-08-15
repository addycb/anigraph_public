package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"anigraph/backend/internal/db"
	anilisterr "anigraph/backend/pkg/anilist"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"

	"github.com/PuerkitoBio/goquery"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	anilistAPIURL = "https://graphql.anilist.co"
	jikanAPIURL   = "https://api.jikan.moe/v4"

	proxyPortStart = 10001
	proxyPortEnd   = 10100

	anilistIntervalSecs   = 3.8
	jikanIntervalSecs     = 3.8
	malDirectIntervalSecs = 10.0

	anilistReviewsPerPage = 25
	dbBatchSize           = 500

	malDirectURL  = "https://myanimelist.net"
	proxyTemplate = "dc.decodo.com:10001:REDACTED_USER:REDACTED_PASSWORD"
)

// AnimeTask is a unit of work: fetch reviews for one anime.
type AnimeTask struct {
	AnimeID   int // postgres PK
	AnilistID int
	MalID     int // 0 if unknown
}

// reviewRow holds one parsed review ready for DB insertion.
type reviewRow struct {
	AnimeID        int
	Source         string // "anilist" or "mal"
	SourceReviewID int
	AnilistUserID  *int
	ReviewerName   string
	Summary        string
	ReviewText     string
	Score          int
	ReviewDate     time.Time
	Tags           []string
}

// GraphQL types
type graphQLRequest struct {
	Query     string                 `json:"query"`
	Variables map[string]interface{} `json:"variables,omitempty"`
}

const anilistGlobalReviewsQuery = `
query ($page: Int, $perPage: Int) {
  Page(page: $page, perPage: $perPage) {
    pageInfo { hasNextPage }
    reviews(sort: ID_DESC, mediaType: ANIME) {
      id
      summary
      body
      score
      user { id name }
      createdAt
      media { id }
    }
  }
}
`

type anilistGlobalReviewsResponse struct {
	Data struct {
		Page struct {
			PageInfo struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pageInfo"`
			Reviews []anilistGlobalReview `json:"reviews"`
		} `json:"Page"`
	} `json:"data"`
	Errors []interface{} `json:"errors,omitempty"`
}

type anilistGlobalReview struct {
	ID      int    `json:"id"`
	Summary string `json:"summary"`
	Body    string `json:"body"`
	Score   int    `json:"score"`
	User    struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"user"`
	CreatedAt int64 `json:"createdAt"`
	Media     struct {
		ID int `json:"id"`
	} `json:"media"`
}

// Jikan response types
type jikanReviewsResponse struct {
	Pagination struct {
		HasNextPage bool `json:"has_next_page"`
	} `json:"pagination"`
	Data []jikanReview `json:"data"`
}

type jikanReview struct {
	MalID  int      `json:"mal_id"`
	Date   string   `json:"date"`
	Review string   `json:"review"`
	Score  int      `json:"score"`
	Tags   []string `json:"tags"`
	User   struct {
		Username string `json:"username"`
	} `json:"user"`
}

var globalStats *proxy.Stats

// Track failed anime for reporting.
var failedMal struct {
	mu    sync.Mutex
	items []int
}

func recordFailedMal(malID int) {
	failedMal.mu.Lock()
	failedMal.items = append(failedMal.items, malID)
	failedMal.mu.Unlock()
}

// graphqlPost sends a GraphQL request through a rate-limited proxy worker.
func graphqlPost(worker *proxy.Worker, payload graphQLRequest) ([]byte, error) {
	jsonData, err := json.Marshal(payload)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	req, err := http.NewRequest("POST", anilistAPIURL, bytes.NewBuffer(jsonData))
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := worker.Do(req)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == 429 {
		wait := retry.RetryAfterDelay(resp, 60*time.Second)
		fmt.Printf("[rate-limit] AniList 429, waiting %v...\n", wait)
		time.Sleep(wait)
		globalStats.RecordFailure()
		return nil, fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode != 200 {
		globalStats.RecordFailure()
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	globalStats.RecordSuccess()
	return body, nil
}

// jikanGet sends a GET request to Jikan through a rate-limited proxy worker.
func jikanGet(worker *proxy.Worker, path string) ([]byte, error) {
	req, err := http.NewRequest("GET", jikanAPIURL+path, nil)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	resp, err := worker.Do(req)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == 429 {
		wait := retry.RetryAfterDelay(resp, 5*time.Second)
		fmt.Printf("[rate-limit] Jikan 429, waiting %v...\n", wait)
		time.Sleep(wait)
		globalStats.RecordFailure()
		return nil, fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode == 404 {
		globalStats.RecordSuccess()
		return nil, nil
	}

	if resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504 {
		_ = resp.Body.Close()
		globalStats.RecordFailure()
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	if resp.StatusCode != 200 {
		globalStats.RecordFailure()
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	globalStats.RecordSuccess()
	return body, nil
}

// sanitizeText cleans review text.
func sanitizeText(s string) string {
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\x00", "")
	return s
}

// malGet fetches a MAL HTML page through a rate-limited proxy worker.
func malGet(worker *proxy.Worker, path string) (*goquery.Document, error) {
	req, err := http.NewRequest("GET", malDirectURL+path, nil)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")

	resp, err := worker.Do(req)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == 429 {
		wait := retry.RetryAfterDelay(resp, 30*time.Second)
		fmt.Printf("[rate-limit] MAL 429, waiting %v...\n", wait)
		time.Sleep(wait)
		globalStats.RecordFailure()
		return nil, fmt.Errorf("rate limited (429)")
	}

	if resp.StatusCode == 404 {
		globalStats.RecordSuccess()
		return nil, nil
	}

	if resp.StatusCode != 200 {
		globalStats.RecordFailure()
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}

	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	globalStats.RecordSuccess()
	return doc, nil
}

// parseMalReviewsPage extracts reviews from a MAL HTML page.
func parseMalReviewsPage(doc *goquery.Document, task AnimeTask) ([]reviewRow, bool) {
	var reviews []reviewRow

	doc.Find(".review-element").Each(func(_ int, s *goquery.Selection) {
		// Review ID from the review link href (?id=...)
		var reviewID int
		s.Find(".bottom-navi .open a").Each(func(_ int, a *goquery.Selection) {
			if href, ok := a.Attr("href"); ok {
				if _, after, ok := strings.Cut(href, "id="); ok {
					if before, _, ok := strings.Cut(after, "&"); ok {
						reviewID, _ = strconv.Atoi(before)
					} else {
						reviewID, _ = strconv.Atoi(after)
					}
				}
			}
		})

		// Username
		username := strings.TrimSpace(s.Find(".username a").First().Text())

		// Score
		scoreStr := strings.TrimSpace(s.Find(".rating span").First().Text())
		score, _ := strconv.Atoi(scoreStr)

		// Date from update_at div
		dateStr := strings.TrimSpace(s.Find(".update_at").First().Text())
		reviewDate, _ := time.Parse("Jan 2, 2006", dateStr)

		// Review text: visible text + hidden expanded text
		textDiv := s.Find(".text").First()
		// Get the hidden/expanded content
		hiddenText := textDiv.Find("span.js-hidden").Text()
		// Remove the hidden span to get visible text
		textDiv.Find("span").Remove()
		visibleText := textDiv.Text()
		fullText := strings.TrimSpace(visibleText) + strings.TrimSpace(hiddenText)

		// Tags
		var tags []string
		s.Find(".tags div").Each(func(_ int, tagDiv *goquery.Selection) {
			tag := strings.TrimSpace(tagDiv.Text())
			if tag != "" {
				tags = append(tags, tag)
			}
		})

		if reviewID > 0 {
			reviews = append(reviews, reviewRow{
				AnimeID:        task.AnimeID,
				Source:         "mal",
				SourceReviewID: reviewID,
				ReviewerName:   username,
				ReviewText:     sanitizeText(fullText),
				Score:          score,
				ReviewDate:     reviewDate.UTC(),
				Tags:           tags,
			})
		}
	})

	hasNextPage := doc.Find("a").FilterFunction(func(_ int, s *goquery.Selection) bool {
		return strings.Contains(s.Text(), "More Reviews")
	}).Length() > 0

	return reviews, hasNextPage
}

// fetchMalReviewsDirect fetches MAL reviews by scraping HTML directly.
func fetchMalReviewsDirect(worker *proxy.Worker, task AnimeTask, maxPages int, rows chan<- reviewRow) error {
	for page := 1; maxPages == 0 || page <= maxPages; page++ {
		var lastErr error
		var success bool

		for attempt := 0; attempt < 6; attempt++ {
			if attempt > 0 {
				backoff := time.Duration(2<<uint(attempt-1)) * time.Second
				time.Sleep(backoff)
			}

			path := fmt.Sprintf("/anime/%d/_/reviews?p=%d", task.MalID, page)
			doc, err := malGet(worker, path)
			if err != nil {
				lastErr = err
				continue
			}
			if doc == nil {
				return nil
			}

			reviews, hasNextPage := parseMalReviewsPage(doc, task)
			for _, r := range reviews {
				rows <- r
			}

			if !hasNextPage || len(reviews) == 0 {
				return nil
			}

			success = true
			break
		}

		if !success {
			return fmt.Errorf("mal direct reviews page %d for mal_id=%d: %w", page, task.MalID, lastErr)
		}
	}
	return nil
}

// malDirectReviewWorker processes anime tasks, fetching MAL reviews by scraping HTML.
func malDirectReviewWorker(id int, worker *proxy.Worker, tasks <-chan AnimeTask, rows chan<- reviewRow, maxPages int, wg *sync.WaitGroup) {
	defer wg.Done()
	count := 0
	for task := range tasks {
		if task.MalID == 0 {
			continue
		}
		if err := fetchMalReviewsDirect(worker, task, maxPages, rows); err != nil {
			fmt.Printf("[mal-direct-worker-%d] ERROR mal_id=%d: %v\n", id, task.MalID, err)
			recordFailedMal(task.MalID)
		}
		count++
	}
	fmt.Printf("[mal-direct-worker-%d] Processed %d anime\n", id, count)
}

// fetchAnilistReviewsGlobal fetches site-wide AniList anime reviews in descending ID order.
// If maxExistingReviewID > 0, it stops once it reaches already-stored review IDs.
func fetchAnilistReviewsGlobal(
	worker *proxy.Worker,
	maxPages int,
	maxExistingReviewID int,
	animeIDByAnilist map[int]int,
	rows chan<- reviewRow,
) error {
	cfg := retry.DefaultConfig(4)
	cfg.Jitter = false

	for page := 1; maxPages == 0 || page <= maxPages; page++ {
		if page > anilisterr.MaxPublicAPIPage {
			return nil
		}
		var (
			lastPage bool
			stopAtID bool
		)

		err := retry.Do(cfg, func(_ int) error {
			body, err := graphqlPost(worker, graphQLRequest{
				Query: anilistGlobalReviewsQuery,
				Variables: map[string]interface{}{
					"page":    page,
					"perPage": anilistReviewsPerPage,
				},
			})
			if err != nil {
				if anilisterr.IsPageCapError(err) {
					lastPage = true
					return nil
				}
				return err
			}

			var resp anilistGlobalReviewsResponse
			if err := json.Unmarshal(body, &resp); err != nil {
				return err
			}

			if len(resp.Errors) > 0 {
				errMsg := fmt.Sprintf("%v", resp.Errors)
				if strings.Contains(strings.ToLower(errMsg), "page exceeds maximum allowed") {
					lastPage = true
					return nil
				}
				return fmt.Errorf("graphql errors: %v", resp.Errors)
			}

			for _, r := range resp.Data.Page.Reviews {
				if maxExistingReviewID > 0 && r.ID <= maxExistingReviewID {
					stopAtID = true
					break
				}

				animeID, ok := animeIDByAnilist[r.Media.ID]
				if !ok || animeID == 0 {
					continue
				}

				rows <- reviewRow{
					AnimeID:        animeID,
					Source:         "anilist",
					SourceReviewID: r.ID,
					AnilistUserID:  intPtrIfPositive(r.User.ID),
					ReviewerName:   r.User.Name,
					Summary:        r.Summary,
					ReviewText:     sanitizeText(r.Body),
					Score:          r.Score,
					ReviewDate:     time.Unix(r.CreatedAt, 0).UTC(),
				}
			}

			lastPage = !resp.Data.Page.PageInfo.HasNextPage || len(resp.Data.Page.Reviews) == 0
			return nil
		})
		if err != nil {
			return fmt.Errorf("global anilist reviews page %d: %w", page, err)
		}
		if stopAtID || lastPage {
			return nil
		}
	}
	return nil
}

// fetchMalReviews fetches all review pages for one anime from Jikan (MAL).
func fetchMalReviews(worker *proxy.Worker, task AnimeTask, maxPages int, rows chan<- reviewRow) error {
	malCfg := retry.DefaultConfig(6)
	malCfg.BaseDelay = 2 * time.Second
	malCfg.Jitter = false

	for page := 1; maxPages == 0 || page <= maxPages; page++ {
		var lastPage bool

		err := retry.Do(malCfg, func(_ int) error {
			path := fmt.Sprintf("/anime/%d/reviews?page=%d", task.MalID, page)
			body, err := jikanGet(worker, path)
			if err != nil {
				return err
			}
			if body == nil {
				lastPage = true
				return nil
			}

			var resp jikanReviewsResponse
			if err := json.Unmarshal(body, &resp); err != nil {
				return err
			}

			for _, r := range resp.Data {
				rd, _ := time.Parse(time.RFC3339, r.Date)
				rows <- reviewRow{
					AnimeID:        task.AnimeID,
					Source:         "mal",
					SourceReviewID: r.MalID,
					ReviewerName:   r.User.Username,
					ReviewText:     sanitizeText(r.Review),
					Score:          r.Score,
					ReviewDate:     rd,
					Tags:           r.Tags,
				}
			}

			lastPage = !resp.Pagination.HasNextPage || len(resp.Data) == 0
			return nil
		})
		if err != nil {
			return fmt.Errorf("mal reviews page %d for mal_id=%d: %w", page, task.MalID, err)
		}
		if lastPage {
			return nil
		}
	}
	return nil
}

// malReviewWorker processes anime tasks, fetching MAL reviews via Jikan.
func malReviewWorker(id int, worker *proxy.Worker, tasks <-chan AnimeTask, rows chan<- reviewRow, maxPages int, wg *sync.WaitGroup) {
	defer wg.Done()
	count := 0
	for task := range tasks {
		if task.MalID == 0 {
			continue
		}
		if err := fetchMalReviews(worker, task, maxPages, rows); err != nil {
			fmt.Printf("[mal-worker-%d] ERROR mal_id=%d: %v\n", id, task.MalID, err)
			recordFailedMal(task.MalID)
		}
		count++
	}
	fmt.Printf("[mal-worker-%d] Processed %d anime\n", id, count)
}

// dbWriter consumes reviewRows and batch-upserts them to postgres.
func dbWriter(ctx context.Context, pool *pgxpool.Pool, rows <-chan reviewRow, wg *sync.WaitGroup) {
	defer wg.Done()

	var (
		animeIDs        []int
		sources         []string
		sourceReviewIDs []int
		anilistUserIDs  []*int
		reviewerNames   []string
		summaries       []string
		reviewTexts     []string
		scores          []int16
		reviewDates     []time.Time
		tagStrs         []string // comma-joined tags; split back via string_to_array in SQL
	)

	flush := func() {
		if len(animeIDs) == 0 {
			return
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO anime_review (anime_id, source, source_review_id, anilist_user_id, reviewer_name, summary, review_text, score, review_date, tags)
			SELECT a, s, sr, au, rn, su, rt, sc, rd,
				CASE WHEN t = '' THEN NULL ELSE string_to_array(t, ',') END
			FROM unnest(
				$1::int[], $2::varchar[], $3::int[], $4::int[], $5::varchar[],
				$6::text[], $7::text[], $8::smallint[], $9::timestamptz[], $10::text[]
			) AS t(a, s, sr, au, rn, su, rt, sc, rd, t)
			ON CONFLICT (source, source_review_id) DO UPDATE SET
				anilist_user_id = COALESCE(EXCLUDED.anilist_user_id, anime_review.anilist_user_id),
				reviewer_name = EXCLUDED.reviewer_name,
				summary = EXCLUDED.summary,
				review_text = EXCLUDED.review_text,
				score = EXCLUDED.score,
				tags = EXCLUDED.tags`,
			animeIDs, sources, sourceReviewIDs, anilistUserIDs, reviewerNames,
			summaries, reviewTexts, scores, reviewDates, tagStrs,
		)
		if err != nil {
			fmt.Printf("[db-writer] ERROR batch insert (%d rows): %v\n", len(animeIDs), err)
		}

		animeIDs = animeIDs[:0]
		sources = sources[:0]
		sourceReviewIDs = sourceReviewIDs[:0]
		anilistUserIDs = anilistUserIDs[:0]
		reviewerNames = reviewerNames[:0]
		summaries = summaries[:0]
		reviewTexts = reviewTexts[:0]
		scores = scores[:0]
		reviewDates = reviewDates[:0]
		tagStrs = tagStrs[:0]
	}

	total := 0
	for r := range rows {
		animeIDs = append(animeIDs, r.AnimeID)
		sources = append(sources, r.Source)
		sourceReviewIDs = append(sourceReviewIDs, r.SourceReviewID)
		anilistUserIDs = append(anilistUserIDs, r.AnilistUserID)
		reviewerNames = append(reviewerNames, r.ReviewerName)
		summaries = append(summaries, r.Summary)
		reviewTexts = append(reviewTexts, r.ReviewText)
		scores = append(scores, int16(r.Score))
		reviewDates = append(reviewDates, r.ReviewDate)
		tagStrs = append(tagStrs, strings.Join(r.Tags, ","))
		total++

		if len(animeIDs) >= dbBatchSize {
			flush()
		}
	}
	flush()

	fmt.Printf("[db-writer] Inserted %d reviews total\n", total)
}

func intPtrIfPositive(v int) *int {
	if v <= 0 {
		return nil
	}
	return &v
}

// loadAnimeFromDB loads anime tasks from postgres.
func loadAnimeFromDB(ctx context.Context, pool *pgxpool.Pool) ([]AnimeTask, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, anilist_id, COALESCE(mal_id, 0)
		FROM anime
		WHERE type = 'ANIME'
		ORDER BY popularity DESC NULLS LAST`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []AnimeTask
	for rows.Next() {
		var t AnimeTask
		if err := rows.Scan(&t.AnimeID, &t.AnilistID, &t.MalID); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func loadAnimeIDByAnilist(ctx context.Context, pool *pgxpool.Pool) (map[int]int, error) {
	rows, err := pool.Query(ctx, `
		SELECT anilist_id, id
		FROM anime
		WHERE type = 'ANIME' AND anilist_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	m := make(map[int]int)
	for rows.Next() {
		var anilistID, animeID int
		if err := rows.Scan(&anilistID, &animeID); err != nil {
			return nil, err
		}
		m[anilistID] = animeID
	}
	return m, rows.Err()
}

func maxExistingAnilistReviewID(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var maxID int
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(source_review_id), 0)
		FROM anime_review
		WHERE source = 'anilist'`).Scan(&maxID)
	return maxID, err
}

func main() {
	maxPages := flag.Int("max-pages", 0, "Max review pages per anime per source (0 = all)")
	skipAnilist := flag.Bool("skip-anilist", false, "Skip AniList review scraping")
	skipMal := flag.Bool("skip-mal", false, "Skip MAL review scraping")
	missingOnly := flag.Bool("missing-only", false, "Only scrape anime that have no reviews yet")
	useJikan := flag.Bool("use-jikan", false, "Use Jikan API for MAL reviews instead of direct HTML scraping")
	flag.Parse()

	ctx := context.Background()

	fmt.Println("[init] Starting review scraper")
	fmt.Printf("[init] Max pages per anime: %d\n", *maxPages)

	// Connect to postgres.
	pool, err := db.NewPostgresPool(ctx)
	if err != nil {
		fmt.Printf("[FATAL] postgres: %v\n", err)
		return
	}
	defer pool.Close()

	// Load anime list from DB.
	anime, err := loadAnimeFromDB(ctx, pool)
	if err != nil {
		fmt.Printf("[FATAL] load anime: %v\n", err)
		return
	}
	animeIDByAnilist, err := loadAnimeIDByAnilist(ctx, pool)
	if err != nil {
		fmt.Printf("[FATAL] load AniList anime map: %v\n", err)
		return
	}

	// Filter to anime missing reviews if requested.
	// When combined with --skip-anilist or --skip-mal, only checks the source(s) being scraped.
	if *missingOnly {
		hasAnilist := make(map[int]bool)
		hasMal := make(map[int]bool)

		if !*skipAnilist {
			rows, err := pool.Query(ctx, `SELECT DISTINCT anime_id FROM anime_review WHERE source = 'anilist'`)
			if err != nil {
				fmt.Printf("[FATAL] query existing anilist reviews: %v\n", err)
				return
			}
			for rows.Next() {
				var id int
				if err := rows.Scan(&id); err == nil {
					hasAnilist[id] = true
				}
			}
			rows.Close()
		}

		if !*skipMal {
			rows, err := pool.Query(ctx, `SELECT DISTINCT anime_id FROM anime_review WHERE source = 'mal'`)
			if err != nil {
				fmt.Printf("[FATAL] query existing mal reviews: %v\n", err)
				return
			}
			for rows.Next() {
				var id int
				if err := rows.Scan(&id); err == nil {
					hasMal[id] = true
				}
			}
			rows.Close()
		}

		var filtered []AnimeTask
		for _, a := range anime {
			needsAnilist := !*skipAnilist && !hasAnilist[a.AnimeID]
			needsMal := !*skipMal && a.MalID > 0 && !hasMal[a.AnimeID]
			if needsAnilist || needsMal {
				filtered = append(filtered, a)
			}
		}
		fmt.Printf("[init] Filtered to %d anime missing reviews (skipping %d with existing reviews)\n",
			len(filtered), len(anime)-len(filtered))
		anime = filtered
	}

	malCount := 0
	for _, a := range anime {
		if a.MalID > 0 {
			malCount++
		}
	}
	fmt.Printf("[init] Loaded %d anime (%d with MAL IDs)\n", len(anime), malCount)

	globalStats = proxy.NewStats()

	// DB writer — shared across both phases.
	reviewChan := make(chan reviewRow, 2000)
	var writerWg sync.WaitGroup
	writerWg.Add(1)
	go dbWriter(ctx, pool, reviewChan, &writerWg)

	// Stats reporter.
	stopStats := make(chan bool)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				intervalReqs, intervalRate := globalStats.GetIntervalStats()
				total, success, failed, avgRate := globalStats.GetStats()
				fmt.Printf("\n[STATS] Interval: %d reqs (%.1f req/s) | Total: %d (%.1f avg) | Success: %d | Failed: %d\n\n",
					intervalReqs, intervalRate, total, avgRate, success, failed)
			case <-stopStats:
				return
			}
		}
	}()

	startTime := time.Now()

	// ── Phase 1: AniList Reviews ──
	if !*skipAnilist {
		maxReviewID, err := maxExistingAnilistReviewID(ctx, pool)
		if err != nil {
			fmt.Printf("[FATAL] query max existing AniList review id: %v\n", err)
			return
		}

		mode := "incremental"
		if maxReviewID <= 0 {
			mode = "full"
		}
		fmt.Printf("[phase-1] Fetching AniList reviews (site-wide, %s mode, max_existing_id=%d)...\n", mode, maxReviewID)
		anilistInterval := time.Duration(anilistIntervalSecs * float64(time.Second))
		anilistWorkers := proxy.BuildWorkers(proxyTemplate, proxyPortStart, proxyPortEnd, anilistInterval)
		fmt.Printf("[phase-1] Using %d proxies (%.1fs interval)\n", len(anilistWorkers), anilistIntervalSecs)

		if len(anilistWorkers) == 0 {
			fmt.Println("[FATAL] no AniList workers available")
			return
		}
		if err := fetchAnilistReviewsGlobal(anilistWorkers[0], *maxPages, maxReviewID, animeIDByAnilist, reviewChan); err != nil {
			fmt.Printf("[FATAL] global AniList review scrape: %v\n", err)
			return
		}

		fmt.Printf("[phase-1] AniList reviews complete in %.1fs\n", time.Since(startTime).Seconds())
	}

	// ── Phase 2: MAL Reviews ──
	if !*skipMal {
		phase2Start := time.Now()

		if *useJikan {
			fmt.Println("[phase-2] Fetching MAL reviews via Jikan API...")
			jikanInterval := time.Duration(jikanIntervalSecs * float64(time.Second))
			jikanWorkers := proxy.BuildWorkers(proxyTemplate, proxyPortStart, proxyPortEnd, jikanInterval)
			fmt.Printf("[phase-2] Using %d proxies (%.1fs interval)\n", len(jikanWorkers), jikanIntervalSecs)

			malTasks := make(chan AnimeTask, 1000)
			var malWg sync.WaitGroup
			for i, w := range jikanWorkers {
				malWg.Add(1)
				go malReviewWorker(i, w, malTasks, reviewChan, *maxPages, &malWg)
			}

			for _, a := range anime {
				if a.MalID > 0 {
					malTasks <- a
				}
			}
			close(malTasks)
			malWg.Wait()
		} else {
			fmt.Println("[phase-2] Fetching MAL reviews via direct HTML scraping...")
			malDirectInterval := time.Duration(malDirectIntervalSecs * float64(time.Second))
			malWorkers := proxy.BuildWorkers(proxyTemplate, proxyPortStart, proxyPortEnd, malDirectInterval)
			fmt.Printf("[phase-2] Using %d proxies (%.1fs interval)\n", len(malWorkers), malDirectIntervalSecs)

			malTasks := make(chan AnimeTask, 1000)
			var malWg sync.WaitGroup
			for i, w := range malWorkers {
				malWg.Add(1)
				go malDirectReviewWorker(i, w, malTasks, reviewChan, *maxPages, &malWg)
			}

			for _, a := range anime {
				if a.MalID > 0 {
					malTasks <- a
				}
			}
			close(malTasks)
			malWg.Wait()
		}

		fmt.Printf("[phase-2] MAL reviews complete in %.1fs\n", time.Since(phase2Start).Seconds())
	}

	// Close review channel and wait for DB writer to flush.
	close(reviewChan)
	writerWg.Wait()

	stopStats <- true

	totalElapsed := time.Since(startTime)

	failedMal.mu.Lock()
	numFailedMal := len(failedMal.items)
	failedMal.mu.Unlock()

	total, success, failed, avgRate := globalStats.GetStats()
	fmt.Print("\n" + strings.Repeat("=", 70) + "\n")
	fmt.Printf("[FINAL STATS]\n")
	fmt.Printf("  Total runtime:       %.1fs\n", totalElapsed.Seconds())
	fmt.Printf("  Total requests:      %d\n", total)
	fmt.Printf("  Successful:          %d\n", success)
	fmt.Printf("  Failed:              %d\n", failed)
	fmt.Printf("  Average rate:        %.2f req/s\n", avgRate)
	if numFailedMal > 0 {
		fmt.Printf("  FAILED MAL IDS:      %d\n", numFailedMal)
	}
	fmt.Print(strings.Repeat("=", 70) + "\n")
}
