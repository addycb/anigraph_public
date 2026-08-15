package main

import (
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

	"regexp"

	"anigraph/backend/internal/db"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	kitsuAPIURL = "https://kitsu.app/api/edge"

	proxyPortStart = 10001
	proxyPortEnd   = 10100
	proxyTemplate  = "dc.decodo.com:10001:REDACTED_USER:REDACTED_PASSWORD"

	kitsuIntervalSecs = 2.0
	kitsuPageSize     = 20 // max page[limit] for Kitsu
	dbBatchSize       = 500
)

// AnimeTask is a unit of work: fetch reviews for one anime.
type AnimeTask struct {
	AnimeID int // postgres PK
	KitsuID int
}

// reviewRow holds one parsed review ready for DB insertion.
type reviewRow struct {
	AnimeID        int
	Source         string // "kitsu"
	SourceReviewID int
	ReviewerName   string
	Summary        string
	ReviewText     string
	Score          int
	ReviewDate     time.Time
	Tags           []string
}

// Kitsu JSON:API response types.
type kitsuReviewsResponse struct {
	Data     []kitsuReviewResource `json:"data"`
	Included []kitsuIncluded       `json:"included"`
	Links    struct {
		Next string `json:"next"`
	} `json:"links"`
}

type kitsuReviewResource struct {
	ID         string `json:"id"`
	Attributes struct {
		Content          string  `json:"content"`
		ContentFormatted string  `json:"contentFormatted"`
		Rating           float64 `json:"rating"` // 1-20 scale (half-star increments)
		CreatedAt        string  `json:"createdAt"`
	} `json:"attributes"`
	Relationships struct {
		User struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		} `json:"user"`
	} `json:"relationships"`
}

type kitsuIncluded struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name string `json:"name"`
	} `json:"attributes"`
}

var globalStats *proxy.Stats

// Track failed anime for reporting.
var failedKitsu struct {
	mu    sync.Mutex
	items []int
}

func recordFailedKitsu(kitsuID int) {
	failedKitsu.mu.Lock()
	failedKitsu.items = append(failedKitsu.items, kitsuID)
	failedKitsu.mu.Unlock()
}

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

// sanitizeText cleans review text: strips HTML tags, unescapes entities, removes null bytes.
func sanitizeText(s string) string {
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.TrimSpace(s)
}

// kitsuGet sends a GET request to the Kitsu API through a rate-limited proxy worker.
func kitsuGet(worker *proxy.Worker, url string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.api+json")
	req.Header.Set("Content-Type", "application/vnd.api+json")

	resp, err := worker.Do(req)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == 429 {
		wait := retry.RetryAfterDelay(resp, 60*time.Second)
		fmt.Printf("[rate-limit] Kitsu 429, waiting %v...\n", wait)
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

// fetchKitsuReviews fetches all review pages for one anime from Kitsu.
func fetchKitsuReviews(worker *proxy.Worker, task AnimeTask, maxPages int, rows chan<- reviewRow) error {
	cfg := retry.DefaultConfig(4)
	cfg.Jitter = false

	url := fmt.Sprintf("%s/anime/%d/reviews?page[limit]=%d&include=user", kitsuAPIURL, task.KitsuID, kitsuPageSize)

	for page := 1; maxPages == 0 || page <= maxPages; page++ {
		if url == "" {
			break
		}

		var nextURL string
		var done bool

		currentURL := url
		err := retry.Do(cfg, func(_ int) error {
			body, err := kitsuGet(worker, currentURL)
			if err != nil {
				return err
			}
			if body == nil {
				done = true
				return nil // 404 — no reviews
			}

			var resp kitsuReviewsResponse
			if err := json.Unmarshal(body, &resp); err != nil {
				return err
			}

			// Build user ID → name map from included resources.
			userNames := make(map[string]string)
			for _, inc := range resp.Included {
				if inc.Type == "users" {
					userNames[inc.ID] = inc.Attributes.Name
				}
			}

			for _, r := range resp.Data {
				reviewID, _ := strconv.Atoi(r.ID)
				if reviewID == 0 {
					continue
				}

				// Use plain content; fall back to formatted if empty.
				text := r.Attributes.Content
				if text == "" {
					text = r.Attributes.ContentFormatted
				}
				if sanitizeText(text) == "" {
					continue // skip empty reviews
				}

				// Kitsu rating is 1-20 (half-star). Convert to 0-100 to match AniList scale.
				score := int(r.Attributes.Rating * 5)

				reviewDate, _ := time.Parse(time.RFC3339, r.Attributes.CreatedAt)

				userName := userNames[r.Relationships.User.Data.ID]

				rows <- reviewRow{
					AnimeID:        task.AnimeID,
					Source:         "kitsu",
					SourceReviewID: reviewID,
					ReviewerName:   userName,
					ReviewText:     sanitizeText(text),
					Score:          score,
					ReviewDate:     reviewDate.UTC(),
				}
			}

			if len(resp.Data) == 0 || resp.Links.Next == "" {
				done = true
			} else {
				nextURL = resp.Links.Next
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("kitsu reviews page %d for kitsu_id=%d: %w", page, task.KitsuID, err)
		}
		if done {
			return nil
		}

		url = nextURL
	}
	return nil
}

// kitsuReviewWorker processes anime tasks, fetching Kitsu reviews.
func kitsuReviewWorker(id int, worker *proxy.Worker, tasks <-chan AnimeTask, rows chan<- reviewRow, maxPages int, wg *sync.WaitGroup) {
	defer wg.Done()
	count := 0
	for task := range tasks {
		if err := fetchKitsuReviews(worker, task, maxPages, rows); err != nil {
			fmt.Printf("[kitsu-worker-%d] ERROR kitsu_id=%d: %v\n", id, task.KitsuID, err)
			recordFailedKitsu(task.KitsuID)
		}
		count++
	}
	fmt.Printf("[kitsu-worker-%d] Processed %d anime\n", id, count)
}

// dbWriter consumes reviewRows and batch-upserts them to postgres.
func dbWriter(ctx context.Context, pool *pgxpool.Pool, rows <-chan reviewRow, wg *sync.WaitGroup) {
	defer wg.Done()

	var (
		animeIDs        []int
		sources         []string
		sourceReviewIDs []int
		reviewerNames   []string
		summaries       []string
		reviewTexts     []string
		scores          []int16
		reviewDates     []time.Time
		tagStrs         []string
	)

	flush := func() {
		if len(animeIDs) == 0 {
			return
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO anime_review (anime_id, source, source_review_id, reviewer_name, summary, review_text, score, review_date, tags)
			SELECT a, s, sr, rn, su, rt, sc, rd,
				CASE WHEN t = '' THEN NULL ELSE string_to_array(t, ',') END
			FROM unnest(
				$1::int[], $2::varchar[], $3::int[], $4::varchar[],
				$5::text[], $6::text[], $7::smallint[], $8::timestamptz[], $9::text[]
			) AS t(a, s, sr, rn, su, rt, sc, rd, t)
			ON CONFLICT (source, source_review_id) DO UPDATE SET
				summary = EXCLUDED.summary,
				review_text = EXCLUDED.review_text,
				score = EXCLUDED.score,
				tags = EXCLUDED.tags`,
			animeIDs, sources, sourceReviewIDs, reviewerNames,
			summaries, reviewTexts, scores, reviewDates, tagStrs,
		)
		if err != nil {
			fmt.Printf("[db-writer] ERROR batch insert (%d rows): %v\n", len(animeIDs), err)
		}

		animeIDs = animeIDs[:0]
		sources = sources[:0]
		sourceReviewIDs = sourceReviewIDs[:0]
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

// loadAnimeFromDB loads anime tasks with kitsu_id from postgres.
func loadAnimeFromDB(ctx context.Context, pool *pgxpool.Pool) ([]AnimeTask, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, kitsu_id
		FROM anime
		WHERE type = 'ANIME' AND kitsu_id IS NOT NULL
		ORDER BY popularity DESC NULLS LAST`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []AnimeTask
	for rows.Next() {
		var t AnimeTask
		if err := rows.Scan(&t.AnimeID, &t.KitsuID); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func main() {
	maxPages := flag.Int("max-pages", 0, "Max review pages per anime (0 = all)")
	missingOnly := flag.Bool("missing-only", false, "Only scrape anime that have no Kitsu reviews yet")
	flag.Parse()

	ctx := context.Background()

	fmt.Println("[init] Starting Kitsu review scraper")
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

	// Filter to anime missing Kitsu reviews if requested.
	if *missingOnly {
		hasKitsu := make(map[int]bool)
		dbRows, err := pool.Query(ctx, `SELECT DISTINCT anime_id FROM anime_review WHERE source = 'kitsu'`)
		if err != nil {
			fmt.Printf("[FATAL] query existing kitsu reviews: %v\n", err)
			return
		}
		for dbRows.Next() {
			var id int
			if err := dbRows.Scan(&id); err == nil {
				hasKitsu[id] = true
			}
		}
		dbRows.Close()

		var filtered []AnimeTask
		for _, a := range anime {
			if !hasKitsu[a.AnimeID] {
				filtered = append(filtered, a)
			}
		}
		fmt.Printf("[init] Filtered to %d anime missing Kitsu reviews (skipping %d with existing)\n",
			len(filtered), len(anime)-len(filtered))
		anime = filtered
	}

	fmt.Printf("[init] Loaded %d anime with Kitsu IDs\n", len(anime))

	if len(anime) == 0 {
		fmt.Println("[init] No anime to process, exiting")
		return
	}

	globalStats = proxy.NewStats()

	// DB writer.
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

	// Build proxy-rotated workers.
	kitsuInterval := time.Duration(kitsuIntervalSecs * float64(time.Second))
	kitsuWorkers := proxy.BuildWorkers(proxyTemplate, proxyPortStart, proxyPortEnd, kitsuInterval)
	fmt.Printf("[scrape] Using %d proxies (%.1fs interval)\n", len(kitsuWorkers), kitsuIntervalSecs)

	// Distribute tasks across workers.
	taskChan := make(chan AnimeTask, 1000)
	var wg sync.WaitGroup
	for i, w := range kitsuWorkers {
		wg.Add(1)
		go kitsuReviewWorker(i, w, taskChan, reviewChan, *maxPages, &wg)
	}

	for _, a := range anime {
		taskChan <- a
	}
	close(taskChan)
	wg.Wait()

	// Close review channel and wait for DB writer to flush.
	close(reviewChan)
	writerWg.Wait()

	stopStats <- true

	totalElapsed := time.Since(startTime)

	failedKitsu.mu.Lock()
	numFailed := len(failedKitsu.items)
	failedKitsu.mu.Unlock()

	total, success, failed, avgRate := globalStats.GetStats()
	fmt.Print("\n" + strings.Repeat("=", 70) + "\n")
	fmt.Printf("[FINAL STATS]\n")
	fmt.Printf("  Total runtime:       %.1fs\n", totalElapsed.Seconds())
	fmt.Printf("  Total requests:      %d\n", total)
	fmt.Printf("  Successful:          %d\n", success)
	fmt.Printf("  Failed:              %d\n", failed)
	fmt.Printf("  Average rate:        %.2f req/s\n", avgRate)
	if numFailed > 0 {
		fmt.Printf("  FAILED KITSU IDS:    %d\n", numFailed)
	}
	fmt.Println(strings.Repeat("=", 70))
}
