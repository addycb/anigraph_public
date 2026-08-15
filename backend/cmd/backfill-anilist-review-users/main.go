package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"anigraph/backend/internal/db"
	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	anilistAPIURL = "https://graphql.anilist.co"

	defaultBatchSize = 125
	defaultDBBatch   = 500

	proxyTemplate  = proxy.DefaultTemplate
	proxyPortStart = proxy.DefaultPortStart
	proxyPortEnd   = proxy.DefaultPortEnd
	requestTimeout = 45 * time.Second
)

var globalStats *proxy.Stats

type graphQLRequest struct {
	Query string `json:"query"`
}

type reviewBackfillTarget struct {
	ReviewID int
}

type reviewLinkResult struct {
	ReviewID      int
	AnilistUserID *int
	ReviewerName  *string
}

type reviewLinkPayload struct {
	ID   int `json:"id"`
	User *struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"user"`
}

func main() {
	logger := logging.Configure().With("service", "backfill-anilist-review-users")

	batchSize := flag.Int("batch-size", defaultBatchSize, "Number of AniList Review(id) lookups per GraphQL request")
	limit := flag.Int("limit", 0, "Maximum number of missing review links to backfill (0 = all)")
	minIntervalRaw := flag.String("min-interval", "3.8s", "Minimum delay per proxy worker")
	flag.Parse()

	if *batchSize <= 0 {
		logger.Error("batch-size must be > 0")
		os.Exit(1)
	}

	minInterval, err := time.ParseDuration(*minIntervalRaw)
	if err != nil {
		logger.Error("invalid min-interval", "value", *minIntervalRaw, "error", err)
		os.Exit(1)
	}

	ctx := context.Background()
	pool, err := db.NewPostgresPool(ctx)
	if err != nil {
		logger.Error("postgres connect failed", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	targets, err := loadTargets(ctx, pool, *limit)
	if err != nil {
		logger.Error("load targets failed", "error", err)
		os.Exit(1)
	}
	if len(targets) == 0 {
		logger.Info("no AniList review rows need user-link backfill")
		return
	}

	workers := proxy.BuildWorkers(proxyTemplate, proxyPortStart, proxyPortEnd, minInterval, proxy.WithTimeout(requestTimeout))
	logger.Info("proxy pool ready", "workers", len(workers), "interval", minInterval.String())

	globalStats = proxy.NewStats()

	logger.Info("starting backfill", "targets", len(targets), "batch_size", *batchSize, "workers", len(workers))

	// Stats ticker
	stopStats := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				intervalReqs, intervalRate := globalStats.GetIntervalStats()
				total, success, failed, avgRate := globalStats.GetStats()
				logger.Info("stats", "interval_reqs", intervalReqs, "interval_rps", fmt.Sprintf("%.1f", intervalRate),
					"total", total, "success", success, "failed", failed, "avg_rps", fmt.Sprintf("%.1f", avgRate))
			case <-stopStats:
				return
			}
		}
	}()

	// Build batches of review IDs and feed them into a channel.
	type batch struct {
		targets []reviewBackfillTarget
	}
	batchChan := make(chan batch, 1000)
	go func() {
		defer close(batchChan)
		for i := 0; i < len(targets); i += *batchSize {
			end := i + *batchSize
			if end > len(targets) {
				end = len(targets)
			}
			batchChan <- batch{targets: targets[i:end]}
		}
	}()

	// Collect results for DB writes.
	type batchResult struct {
		results []reviewLinkResult
		failed  int
		missing int
	}
	resultChan := make(chan batchResult, 1000)

	// Fan out across workers.
	var wg sync.WaitGroup
	for i, w := range workers {
		wg.Add(1)
		go func(workerIdx int, worker *proxy.Worker) {
			defer wg.Done()
			workerLogger := logger.With("worker", workerIdx)
			for b := range batchChan {
				results, err := fetchReviewLinks(worker, b.targets)
				if err != nil {
					globalStats.RecordFailure()
					workerLogger.Error("batch failed", "review_id_start", b.targets[0].ReviewID, "error", err)
					resultChan <- batchResult{failed: len(b.targets)}
					continue
				}
				globalStats.RecordSuccess()
				var linked []reviewLinkResult
				missingCount := 0
				for _, r := range results {
					if r.AnilistUserID == nil {
						missingCount++
					} else {
						linked = append(linked, r)
					}
				}
				resultChan <- batchResult{results: linked, missing: missingCount}
			}
		}(i, w)
	}

	// Close resultChan when all workers are done.
	go func() {
		wg.Wait()
		close(resultChan)
	}()

	// Consume results and write to DB.
	updated, missing, failed, processed := 0, 0, 0, 0
	updateBuf := make([]reviewLinkResult, 0, defaultDBBatch)
	flush := func() {
		if len(updateBuf) == 0 {
			return
		}
		n, err := applyLinks(ctx, pool, updateBuf)
		if err != nil {
			logger.Error("apply links failed", "error", err)
		} else {
			updated += n
		}
		updateBuf = updateBuf[:0]
	}

	for br := range resultChan {
		failed += br.failed
		missing += br.missing
		processed += len(br.results) + br.missing + br.failed
		updateBuf = append(updateBuf, br.results...)
		if len(updateBuf) >= defaultDBBatch {
			flush()
		}
	}
	flush()
	close(stopStats)

	total, success, failedReqs, avgRate := globalStats.GetStats()
	logger.Info("backfill complete",
		"targets", len(targets), "processed", processed, "updated", updated,
		"missing_user", missing, "failed", failed,
		"total_reqs", total, "success_reqs", success, "failed_reqs", failedReqs,
		"avg_rps", fmt.Sprintf("%.1f", avgRate))
}

func loadTargets(ctx context.Context, pool *pgxpool.Pool, limit int) ([]reviewBackfillTarget, error) {
	query := `
		SELECT source_review_id
		FROM anime_review
		WHERE source = 'anilist'
		  AND anilist_user_id IS NULL
		ORDER BY source_review_id DESC`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT $1`
		args = append(args, limit)
	}

	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var targets []reviewBackfillTarget
	for rows.Next() {
		var t reviewBackfillTarget
		if err := rows.Scan(&t.ReviewID); err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}

func fetchReviewLinks(worker *proxy.Worker, chunk []reviewBackfillTarget) ([]reviewLinkResult, error) {
	query := buildBatchReviewQuery(chunk)
	body, err := graphqlPost(worker, graphQLRequest{Query: query})
	if err != nil {
		return nil, err
	}

	var envelope struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors,omitempty"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Errors) > 0 {
		msgs := make([]string, 0, len(envelope.Errors))
		for _, e := range envelope.Errors {
			if e.Message != "" {
				msgs = append(msgs, e.Message)
			}
		}
		return nil, fmt.Errorf("graphql errors: %s", strings.Join(msgs, "; "))
	}

	results := make([]reviewLinkResult, 0, len(chunk))
	for idx, target := range chunk {
		key := aliasForIndex(idx)
		raw, ok := envelope.Data[key]
		if !ok || string(raw) == "null" {
			results = append(results, reviewLinkResult{ReviewID: target.ReviewID})
			continue
		}
		var payload reviewLinkPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("decode review %d: %w", target.ReviewID, err)
		}
		var userID *int
		var reviewerName *string
		if payload.User != nil && payload.User.ID > 0 {
			userID = &payload.User.ID
			if payload.User.Name != "" {
				name := payload.User.Name
				reviewerName = &name
			}
		}
		results = append(results, reviewLinkResult{
			ReviewID:      target.ReviewID,
			AnilistUserID: userID,
			ReviewerName:  reviewerName,
		})
	}
	return results, nil
}

func buildBatchReviewQuery(chunk []reviewBackfillTarget) string {
	var b strings.Builder
	b.WriteString("query {")
	for i, target := range chunk {
		fmt.Fprintf(&b, "%s: Review(id: %d) { id user { id name } } ", aliasForIndex(i), target.ReviewID)
	}
	b.WriteString("}")
	return b.String()
}

func aliasForIndex(i int) string {
	return "r" + strconv.Itoa(i)
}

func graphqlPost(worker *proxy.Worker, payload graphQLRequest) ([]byte, error) {
	jsonData, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	cfg := retry.DefaultConfig(4)
	cfg.Jitter = false
	var respBody []byte
	err = retry.Do(cfg, func(_ int) error {
		req, err := http.NewRequest(http.MethodPost, anilistAPIURL, bytes.NewBuffer(jsonData))
		if err != nil {
			return retry.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := worker.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode == http.StatusTooManyRequests {
			wait := retry.RetryAfterDelay(resp, 60*time.Second)
			time.Sleep(wait)
			return fmt.Errorf("rate limited (429)")
		}
		if resp.StatusCode == http.StatusNotFound {
			return retry.Permanent(fmt.Errorf("status %d", resp.StatusCode))
		}
		if resp.StatusCode != http.StatusOK {
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
		}

		respBody, err = io.ReadAll(resp.Body)
		return err
	})
	if err != nil {
		return nil, err
	}
	return respBody, nil
}

func applyLinks(ctx context.Context, pool *pgxpool.Pool, rows []reviewLinkResult) (int, error) {
	reviewIDs := make([]int, 0, len(rows))
	userIDs := make([]*int, 0, len(rows))
	names := make([]*string, 0, len(rows))
	for _, row := range rows {
		reviewIDs = append(reviewIDs, row.ReviewID)
		userIDs = append(userIDs, row.AnilistUserID)
		names = append(names, row.ReviewerName)
	}

	tag, err := pool.Exec(ctx, `
		UPDATE anime_review ar
		SET anilist_user_id = src.anilist_user_id,
		    reviewer_name = COALESCE(src.reviewer_name, ar.reviewer_name)
		FROM unnest($1::int[], $2::int[], $3::text[]) AS src(source_review_id, anilist_user_id, reviewer_name)
		WHERE ar.source = 'anilist'
		  AND ar.source_review_id = src.source_review_id
		  AND src.anilist_user_id IS NOT NULL
		  AND ar.anilist_user_id IS NULL`,
		reviewIDs, userIDs, names,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
