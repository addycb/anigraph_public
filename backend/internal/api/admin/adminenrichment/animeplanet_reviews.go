package adminenrichment

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"anigraph/backend/pkg/proxy"

	"github.com/PuerkitoBio/goquery"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	apBaseURL       = "https://www.anime-planet.com"
	apProxyTemplate = "dc.decodo.com:10001:REDACTED_USER:REDACTED_PASSWORD"
	apProxyStart    = 10001
	apProxyEnd      = 10100
	apInterval      = 15 * time.Second
	apDBBatchSize   = 50
	apUserAgent     = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type apTask struct {
	animeID         int
	animeplanetSlug string
}

type apReview struct {
	animeID        int
	sourceReviewID int
	reviewerName   string
	reviewText     string
	score          int
	reviewDate     time.Time
}

var apHTMLTagRe = regexp.MustCompile(`<[^>]*>`)
var apScoreRe = regexp.MustCompile(`(\d+(?:\.\d+)?)/10`)

func apSanitize(s string) string {
	s = apHTMLTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\x00", "")
	s = regexp.MustCompile(`\s+`).ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func apParseReviews(doc *goquery.Document, animeID int) []apReview {
	var reviews []apReview
	doc.Find(`section[itemprop="review"]`).Each(func(_ int, s *goquery.Selection) {
		idStr, exists := s.Attr("id")
		if !exists {
			return
		}
		reviewID, err := strconv.Atoi(idStr)
		if err != nil || reviewID == 0 {
			return
		}

		username := strings.TrimSpace(s.Find(`.authorDate span[itemprop="name"]`).Text())
		dateStr := strings.TrimSpace(s.Find(`.authorDate span.time`).Text())
		reviewDate, _ := time.Parse("Jan 2, 2006", dateStr)

		reviewHTML, _ := s.Find(`[itemprop="reviewBody"]`).Html()
		reviewText := apSanitize(reviewHTML)

		score := 0
		if val, ok := s.Find(`meta[itemprop="ratingValue"]`).Attr("content"); ok {
			score, _ = strconv.Atoi(val)
		}
		if score == 0 {
			scoreText := s.Find(`.reviewScores`).First().Text()
			if m := apScoreRe.FindStringSubmatch(scoreText); len(m) == 2 {
				score, _ = strconv.Atoi(m[1])
			}
		}
		score = score * 10

		if reviewText == "" {
			return
		}

		reviews = append(reviews, apReview{
			animeID:        animeID,
			sourceReviewID: reviewID,
			reviewerName:   username,
			reviewText:     reviewText,
			score:          score,
			reviewDate:     reviewDate.UTC(),
		})
	})
	return reviews
}

func apHasNextPage(doc *goquery.Document, currentPage int) bool {
	nextPage := fmt.Sprintf("?page=%d", currentPage+1)
	found := false
	doc.Find("a").Each(func(_ int, s *goquery.Selection) {
		if href, ok := s.Attr("href"); ok && href == nextPage {
			found = true
		}
	})
	return found
}

func apFetch(worker *proxy.Worker, path string) (*goquery.Document, error) {
	// Random jitter 0–3s to avoid synchronized bursts across workers.
	time.Sleep(time.Duration(rand.IntN(3000)) * time.Millisecond)

	req, err := http.NewRequest("GET", apBaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", apUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", apBaseURL+"/")

	resp, err := worker.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == 404 {
		return nil, nil
	}
	if resp.StatusCode == 429 {
		time.Sleep(60 * time.Second)
		return nil, fmt.Errorf("rate limited (429)")
	}
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, string(body))
	}

	return goquery.NewDocumentFromReader(resp.Body)
}

// apScrapeAnime returns true on success, false if the anime should be retried.
func apScrapeAnime(jobLogger *slog.Logger, worker *proxy.Worker, task apTask, maxPages int, rows chan<- apReview, stats *proxy.Stats) bool {
	for page := 1; maxPages == 0 || page <= maxPages; page++ {
		path := fmt.Sprintf("/anime/%s/reviews", task.animeplanetSlug)
		if page > 1 {
			path += fmt.Sprintf("?page=%d", page)
		}

		var doc *goquery.Document
		var lastErr error
		for attempt := 0; attempt < 4; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(2<<uint(attempt-1)) * time.Second)
			}
			doc, lastErr = apFetch(worker, path)
			if lastErr == nil {
				break
			}
		}
		if lastErr != nil {
			stats.RecordFailure()
			jobLogger.Error("page fetch failed", "animeplanet_slug", task.animeplanetSlug, "page_index", page, "error", lastErr)
			return false
		}
		if doc == nil {
			stats.RecordSuccess()
			return true // 404
		}

		stats.RecordSuccess()
		reviews := apParseReviews(doc, task.animeID)
		for _, r := range reviews {
			rows <- r
		}

		if len(reviews) == 0 || !apHasNextPage(doc, page) {
			return true
		}
	}
	return true
}

func runAnimeplanetReviewScrape(ctx context.Context, jobLogger *slog.Logger, pg *pgxpool.Pool, maxPages int, missingOnly bool, numWorkers int, slugFilter map[string]bool) {
	startTime := time.Now()

	// Load anime with AP slugs.
	dbRows, err := pg.Query(ctx, `
		SELECT id, animeplanet_slug
		FROM anime
		WHERE type = 'ANIME' AND animeplanet_slug IS NOT NULL AND animeplanet_slug != ''
		ORDER BY popularity DESC NULLS LAST`)
	if err != nil {
		jobLogger.Error("load anime failed", "error", err)
		return
	}
	defer dbRows.Close()

	var tasks []apTask
	for dbRows.Next() {
		var t apTask
		if err := dbRows.Scan(&t.animeID, &t.animeplanetSlug); err != nil {
			jobLogger.Error("scan failed", "error", err)
			return
		}
		tasks = append(tasks, t)
	}
	if err := dbRows.Err(); err != nil {
		jobLogger.Error("rows iteration failed", "error", err)
		return
	}

	if missingOnly {
		existing := make(map[int]bool)
		exRows, err := pg.Query(ctx, `SELECT DISTINCT anime_id FROM anime_review WHERE source = 'animeplanet'`)
		if err != nil {
			jobLogger.Error("query existing reviews failed", "error", err)
			return
		}
		for exRows.Next() {
			var id int
			if err := exRows.Scan(&id); err == nil {
				existing[id] = true
			}
		}
		exRows.Close()

		filtered := tasks[:0]
		for _, t := range tasks {
			if !existing[t.animeID] {
				filtered = append(filtered, t)
			}
		}
		jobLogger.Info("filtered missing only", "anime_count", len(filtered), "skipped_count", len(tasks)-len(filtered))
		tasks = filtered
	}

	if len(slugFilter) > 0 {
		filtered := tasks[:0]
		for _, t := range tasks {
			if slugFilter[t.animeplanetSlug] {
				filtered = append(filtered, t)
			}
		}
		jobLogger.Info("applied slug filter", "matched_count", len(filtered), "anime_count", len(tasks))
		tasks = filtered
	}

	jobLogger.Info("scrape queue ready", "anime_count", len(tasks), "worker_count", numWorkers, "proxy_count", apProxyEnd-apProxyStart+1)
	if len(tasks) == 0 {
		return
	}

	// Build proxy workers.
	workers := proxy.BuildWorkers(apProxyTemplate, apProxyStart, apProxyEnd, apInterval)
	stats := proxy.NewStats()

	// Review channel → DB writer.
	reviewCh := make(chan apReview, 2000)
	var writerWg sync.WaitGroup
	writerWg.Add(1)
	go apDBWriter(ctx, jobLogger, pg, reviewCh, &writerWg)

	// Stats printer.
	stopStats := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				total, success, failed, avgRate := stats.GetStats()
				jobLogger.Info("progress", "request_count", total, "success_count", success, "failure_count", failed, "rate_per_sec", avgRate)
			case <-stopStats:
				return
			}
		}
	}()

	// Fan out tasks to workers, retry failures up to 2 extra passes.
	const maxRetryPasses = 2
	pending := tasks
	for pass := 0; pass <= maxRetryPasses && len(pending) > 0; pass++ {
		if pass > 0 {
			jobLogger.Info("retry pass started", "pass_index", pass, "pending_count", len(pending))
		}

		taskCh := make(chan apTask, 1000)
		var failedMu sync.Mutex
		var failed []apTask
		var wg sync.WaitGroup

		for i := 0; i < numWorkers; i++ {
			wg.Add(1)
			worker := workers[i%len(workers)]
			go func(id int, w *proxy.Worker) {
				defer wg.Done()
				for task := range taskCh {
					if !apScrapeAnime(jobLogger, w, task, maxPages, reviewCh, stats) {
						failedMu.Lock()
						failed = append(failed, task)
						failedMu.Unlock()
					}
				}
			}(i, worker)
		}

		for _, t := range pending {
			taskCh <- t
		}
		close(taskCh)
		wg.Wait()

		if len(failed) == 0 {
			break
		}
		jobLogger.Warn("retry pass completed with failures", "pass_index", pass, "failure_count", len(failed), "success_count", len(pending)-len(failed))
		pending = failed
	}

	close(reviewCh)
	writerWg.Wait()
	close(stopStats)

	total, success, failed, avgRate := stats.GetStats()
	jobLogger.Info("completed", "duration_ms", time.Since(startTime).Milliseconds(), "request_count", total, "success_count", success, "failure_count", failed, "rate_per_sec", avgRate)
}

func apDBWriter(ctx context.Context, jobLogger *slog.Logger, pg *pgxpool.Pool, reviews <-chan apReview, wg *sync.WaitGroup) {
	defer wg.Done()

	var (
		animeIDs        []int
		sourceReviewIDs []int
		reviewerNames   []string
		reviewTexts     []string
		scores          []int16
		reviewDates     []time.Time
	)

	flush := func() {
		if len(animeIDs) == 0 {
			return
		}
		_, err := pg.Exec(ctx, `
			INSERT INTO anime_review (anime_id, source, source_review_id, reviewer_name, review_text, score, review_date)
			SELECT a, 'animeplanet', sr, rn, rt, sc, rd
			FROM unnest($1::int[], $2::int[], $3::varchar[], $4::text[], $5::smallint[], $6::timestamptz[])
				AS t(a, sr, rn, rt, sc, rd)
			WHERE EXISTS (SELECT 1 FROM anime WHERE id = a)
			ON CONFLICT (source, source_review_id) DO UPDATE SET
				review_text = EXCLUDED.review_text,
				score = EXCLUDED.score`,
			animeIDs, sourceReviewIDs, reviewerNames, reviewTexts, scores, reviewDates,
		)
		if err != nil {
			jobLogger.Error("batch insert failed", "row_count", len(animeIDs), "error", err)
		}
		animeIDs = animeIDs[:0]
		sourceReviewIDs = sourceReviewIDs[:0]
		reviewerNames = reviewerNames[:0]
		reviewTexts = reviewTexts[:0]
		scores = scores[:0]
		reviewDates = reviewDates[:0]
	}

	total := 0
	for r := range reviews {
		animeIDs = append(animeIDs, r.animeID)
		sourceReviewIDs = append(sourceReviewIDs, r.sourceReviewID)
		reviewerNames = append(reviewerNames, r.reviewerName)
		reviewTexts = append(reviewTexts, r.reviewText)
		scores = append(scores, int16(r.score))
		reviewDates = append(reviewDates, r.reviewDate)
		total++

		if len(animeIDs) >= apDBBatchSize {
			flush()
		}
	}
	flush()
	jobLogger.Info("reviews inserted", "review_count", total)
}
