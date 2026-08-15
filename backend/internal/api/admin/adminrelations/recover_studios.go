package adminrelations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"
)

var (
	recoverStudiosMu      sync.Mutex
	recoverStudiosRunning bool
	studioUpsertMu        sync.Mutex
	// animeStudioWriteMu serializes DELETE+INSERT on anime_studio across
	// chunks. Two AFTER triggers on anime_studio (trigger_studio_anime_count,
	// trigger_sync_studio_names) UPDATE shared studio + anime rows per row
	// touched, so concurrent chunks deadlock on those secondary locks. The
	// per-chunk tx is fast (~50ms), so serializing writes is cheap and
	// removes the deadlock vector entirely. Fetching stays fully parallel.
	animeStudioWriteMu sync.Mutex
)

// defaultStudiosBatchSize is larger than RecoverRelations' default because the
// studios query is much lighter per-alias (~4 complexity vs ~25), so 50 aliases
// still sit well under AniList's 500-complexity ceiling.
const defaultStudiosBatchSize = 50

// RecoverStudiosRequest configures a studios recovery run. Mirrors
// RecoverRequest so callers can tune proxy + batching the same way.
type RecoverStudiosRequest struct {
	AnilistIDs     []int32 `json:"anilistIds,omitempty"`
	OnlyMissing    bool    `json:"onlyMissing,omitempty"` // skip anime that already have >=1 anime_studio row
	BatchSize      int     `json:"batchSize,omitempty"`
	ProxyTemplate  string  `json:"proxyTemplate,omitempty"`
	ProxyPortStart int     `json:"proxyPortStart,omitempty"`
	ProxyPortEnd   int     `json:"proxyPortEnd,omitempty"`
	MinIntervalMs  int     `json:"minIntervalMs,omitempty"`
}

type recoverStudiosSummary struct {
	Success        bool   `json:"success"`
	RunID          string `json:"runId"`
	AnimeTargeted  int    `json:"animeTargeted"`
	AnimeProcessed int    `json:"animeProcessed"`
	AnimeSkipped   int    `json:"animeSkipped"` // not returned by AniList or empty studios.edges
	StudiosSynced  int    `json:"studiosSynced"`
	BatchesFailed  int    `json:"batchesFailed"`
	WorkersQuit    int    `json:"workersQuit"` // disabled mid-run due to cloudflare block
	DurationMs     int64  `json:"durationMs"`
	Message        string `json:"message,omitempty"`
}

// isCloudflareBlock returns true when the error string indicates a Cloudflare
// edge block (the "Sorry, you have been blocked" challenge page) rather than
// AniList itself rejecting the request. Detected via the cf-ray header and
// Cloudflare server identifier embedded in the error by graphQLClient.do.
func isCloudflareBlock(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "status 403") &&
		strings.Contains(msg, `server="cloudflare"`) &&
		strings.Contains(msg, "cf-ray=")
}

// RecoverStudios re-fetches studios for every (or a filtered subset of) anime
// from AniList and atomically replaces the corresponding anime_studio rows.
//
// Safety: if AniList does not return an anime, or returns it with empty
// studios.edges, the existing rows for that anime are left untouched. This
// prevents a single-run hiccup from wiping real data — the same guarantee we
// added to the pipeline sync path.
func (h *Handler) RecoverStudios(w http.ResponseWriter, r *http.Request) {
	req := RecoverStudiosRequest{}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("invalid body: %v", err))
			return
		}
	}

	runID := logging.NewRunID()
	opLogger := logger.With("run_id", runID, "operation", "recover_studios")
	if reqID := logging.RequestID(r.Context()); reqID != "" {
		opLogger = opLogger.With("request_id", reqID)
	}

	recoverStudiosMu.Lock()
	if recoverStudiosRunning {
		recoverStudiosMu.Unlock()
		httputil.JSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "Studios recovery is already running. Check server logs for progress.",
		})
		return
	}
	recoverStudiosRunning = true
	recoverStudiosMu.Unlock()

	startedAt := time.Now()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				opLogger.Error("recover studios panicked", "panic", v)
			}
			recoverStudiosMu.Lock()
			recoverStudiosRunning = false
			recoverStudiosMu.Unlock()
		}()
		h.runRecoverStudios(context.Background(), req, runID, startedAt, opLogger)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   "Studios recovery started. Monitor server logs for progress.",
		"runId":     runID,
		"startedAt": startedAt.Format(time.RFC3339),
	})
}

func (h *Handler) runRecoverStudios(ctx context.Context, req RecoverStudiosRequest, runID string, start time.Time, opLogger *slog.Logger) {
	batchSize := defaultStudiosBatchSize
	if req.BatchSize > 0 {
		batchSize = req.BatchSize
	}
	minInterval := defaultMinDelay
	if req.MinIntervalMs > 0 {
		minInterval = time.Duration(req.MinIntervalMs) * time.Millisecond
	}
	proxyTemplate := proxy.DefaultTemplate
	if req.ProxyTemplate != "" {
		proxyTemplate = req.ProxyTemplate
	}
	proxyPortStart := proxy.DefaultPortStart
	if req.ProxyPortStart > 0 {
		proxyPortStart = req.ProxyPortStart
	}
	proxyPortEnd := proxy.DefaultPortEnd
	if req.ProxyPortEnd > 0 {
		proxyPortEnd = req.ProxyPortEnd
	}

	anilistToInternal, err := h.loadStudioTargets(ctx, req)
	if err != nil {
		opLogger.Error("load target anime failed", "error", err)
		return
	}
	if len(anilistToInternal) == 0 {
		opLogger.Info("recover studios complete", "message", "no anime matched filter",
			"duration_ms", time.Since(start).Milliseconds())
		return
	}
	opLogger.Info("recover studios starting",
		"anime_count", len(anilistToInternal),
		"batch_size", batchSize,
		"only_missing", req.OnlyMissing)

	workers := proxy.BuildWorkers(
		proxyTemplate,
		proxyPortStart,
		proxyPortEnd,
		minInterval,
		proxy.WithTimeout(defaultTimeout),
		proxy.WithBrowserPreset(proxy.BrowserRotating),
		proxy.WithJitter(2*time.Second),
	)
	if len(workers) == 0 {
		opLogger.Error("no proxy workers available")
		return
	}
	clients := make([]*graphQLClient, len(workers))
	for i, w := range workers {
		clients[i] = &graphQLClient{worker: w, logger: opLogger}
	}

	targets := make([]target, 0, len(anilistToInternal))
	for anilistID, internalID := range anilistToInternal {
		targets = append(targets, target{anilistID, internalID})
	}
	chunks := make([][]target, 0, (len(targets)+batchSize-1)/batchSize)
	for i := 0; i < len(targets); i += batchSize {
		end := i + batchSize
		if end > len(targets) {
			end = len(targets)
		}
		chunks = append(chunks, targets[i:end])
	}

	var (
		animeProcessed atomic.Int64
		animeSkipped   atomic.Int64
		studiosSynced  atomic.Int64
		batchesFailed  atomic.Int64
		workersQuit    atomic.Int64
	)

	// Per-chunk attempt limit. With ~10% of workers flagged at a time, the
	// odds of a chunk hitting 3 flagged workers in sequence are <0.1%, so 3
	// retries is comfortable headroom.
	const maxChunkAttempts = 3
	type job struct {
		chunk    []target
		attempts int
	}

	// Pre-size the channel so requeues never block. Workers re-enqueue on
	// Cloudflare 403; the cap below covers the worst case where every chunk
	// is requeued the maximum number of times.
	jobs := make(chan job, len(chunks)*maxChunkAttempts)
	var pending atomic.Int64
	pending.Store(int64(len(chunks)))
	for _, c := range chunks {
		jobs <- job{chunk: c}
	}
	// `jobs` is closed by whichever goroutine drives `pending` to zero.

	finishJob := func() {
		if pending.Add(-1) == 0 {
			close(jobs)
		}
	}

	// Stagger worker startup over one full minInterval so the initial
	// 100-request burst flattens into the steady-state rather than firing all
	// at once. Subsequent requests self-pace via the per-worker interval
	// already enforced by the proxy pool.
	startupStagger := minInterval / time.Duration(len(clients))

	var wg sync.WaitGroup
	for i, client := range clients {
		wg.Add(1)
		go func(idx int, cl *graphQLClient) {
			defer wg.Done()
			if delay := startupStagger * time.Duration(idx); delay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
			for j := range jobs {
				if err := ctx.Err(); err != nil {
					return
				}
				processed, skipped, synced, err := h.processStudioChunk(ctx, cl, j.chunk, opLogger)
				if err != nil {
					if isCloudflareBlock(err) {
						// The proxy IP behind this worker is flagged.
						// Take it out of rotation for the rest of the run
						// and re-enqueue the chunk for another worker.
						j.attempts++
						if j.attempts < maxChunkAttempts {
							jobs <- j
							workersQuit.Add(1)
							opLogger.Warn("worker disabled (cloudflare block) — chunk requeued",
								"worker", idx,
								"chunk_attempts", j.attempts)
							return
						}
						// Out of attempts — give up on this chunk.
						batchesFailed.Add(1)
						workersQuit.Add(1)
						opLogger.Warn("worker disabled (cloudflare block) — chunk exhausted retries",
							"worker", idx, "attempts", j.attempts, "error", err)
						finishJob()
						return
					}
					batchesFailed.Add(1)
					opLogger.Warn("chunk failed",
						"worker", idx,
						"chunk_size", len(j.chunk),
						"error", err)
					finishJob()
					continue
				}
				animeProcessed.Add(int64(processed))
				animeSkipped.Add(int64(skipped))
				studiosSynced.Add(int64(synced))
				finishJob()
				if n := animeProcessed.Load() + animeSkipped.Load(); n > 0 && n%500 == 0 {
					opLogger.Info("progress",
						"anime_processed", animeProcessed.Load(),
						"anime_skipped", animeSkipped.Load(),
						"studios_synced", studiosSynced.Load(),
						"batches_failed", batchesFailed.Load(),
						"workers_quit", workersQuit.Load())
				}
			}
		}(i, client)
	}
	wg.Wait()

	summary := recoverStudiosSummary{
		Success:        true,
		RunID:          runID,
		AnimeTargeted:  len(anilistToInternal),
		AnimeProcessed: int(animeProcessed.Load()),
		AnimeSkipped:   int(animeSkipped.Load()),
		StudiosSynced:  int(studiosSynced.Load()),
		BatchesFailed:  int(batchesFailed.Load()),
		WorkersQuit:    int(workersQuit.Load()),
		DurationMs:     time.Since(start).Milliseconds(),
	}
	opLogger.Info("recover studios complete",
		"anime_processed", summary.AnimeProcessed,
		"anime_skipped", summary.AnimeSkipped,
		"studios_synced", summary.StudiosSynced,
		"batches_failed", summary.BatchesFailed,
		"workers_quit", summary.WorkersQuit,
		"duration_ms", summary.DurationMs)
}

func (h *Handler) loadStudioTargets(ctx context.Context, req RecoverStudiosRequest) (map[int32]int32, error) {
	var query string
	var args []any
	// Anime AniList confirmed (empty edges or 404) within this window are
	// excluded from the missing-main filter — otherwise the run never
	// converges because ~half of "missing main" anime are missing because
	// AniList itself has no studio data for them. Re-check after the window
	// in case AniList backfills.
	const recheckWindow = "30 days"
	switch {
	case req.OnlyMissing && len(req.AnilistIDs) > 0:
		// Match anime with no main studio rather than no rows at all —
		// catches the half-repaired case where stale rows exist but
		// none are flagged as the main studio.
		query = `SELECT a.anilist_id, a.id FROM anime a
		         LEFT JOIN anime_studio ast ON ast.anime_id = a.id
		         WHERE a.anilist_id = ANY($1) AND a.type = 'ANIME'
		           AND (a.studios_checked_at IS NULL OR a.studios_checked_at < NOW() - INTERVAL '` + recheckWindow + `')
		         GROUP BY a.id
		         HAVING COUNT(*) FILTER (WHERE ast.is_main) = 0`
		args = []any{req.AnilistIDs}
	case req.OnlyMissing:
		query = `SELECT a.anilist_id, a.id FROM anime a
		         LEFT JOIN anime_studio ast ON ast.anime_id = a.id
		         WHERE a.type = 'ANIME'
		           AND (a.studios_checked_at IS NULL OR a.studios_checked_at < NOW() - INTERVAL '` + recheckWindow + `')
		         GROUP BY a.id
		         HAVING COUNT(*) FILTER (WHERE ast.is_main) = 0`
	case len(req.AnilistIDs) > 0:
		query = `SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`
		args = []any{req.AnilistIDs}
	default:
		query = `SELECT anilist_id, id FROM anime WHERE type = 'ANIME'`
	}

	rows, err := h.PG.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int32]int32)
	for rows.Next() {
		var anilistID, internalID int32
		if err := rows.Scan(&anilistID, &internalID); err != nil {
			return nil, err
		}
		out[anilistID] = internalID
	}
	return out, rows.Err()
}

// processStudioChunk fetches studios for the chunk, upserts into `studio`, and
// transactionally replaces anime_studio rows — but only for anime whose
// response included at least one studio edge. Anime missing from the response
// or returned with empty edges are skipped entirely, preserving existing data.
//
// Returns (processed, skipped, studios_synced, err).
func (h *Handler) processStudioChunk(ctx context.Context, client *graphQLClient, chunk []target, log *slog.Logger) (int, int, int, error) {
	ids := make([]int32, len(chunk))
	for i, t := range chunk {
		ids[i] = t.anilistID
	}
	res, err := client.fetchStudios(ctx, ids)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("fetch studios: %w", err)
	}
	fetched := res.edges

	// Partition chunk:
	//  - anime with >=1 returned edge get their anime_studio rows replaced
	//  - anime AniList confirmed (empty edges or 404) get marked as checked
	//    so they stop being targeted by future runs
	//  - anime that didn't get a definitive answer (true flake) are left
	//    untouched — we'll see them again next run
	toReplace := make(map[int32]int32) // internal id → anilist id
	checkedInternal := make([]int32, 0, len(chunk))
	skipped := 0
	for _, t := range chunk {
		edges, hasEdges := fetched[t.anilistID]
		_, wasChecked := res.checked[t.anilistID]
		if hasEdges && len(edges) > 0 {
			toReplace[t.internalID] = t.anilistID
			checkedInternal = append(checkedInternal, t.internalID)
			continue
		}
		if wasChecked {
			// Definitive empty / 404 — record so loadStudioTargets stops
			// pulling this anime forever.
			checkedInternal = append(checkedInternal, t.internalID)
		}
		skipped++
	}

	if len(toReplace) == 0 {
		return 0, skipped, 0, nil
	}

	// Collect unique studios across the chunk for upsert.
	seenStudio := make(map[int32]string) // anilist studio id → name
	for _, edges := range fetched {
		for _, e := range edges {
			if e.AnilistID == 0 || strings.TrimSpace(e.Name) == "" {
				continue
			}
			seenStudio[e.AnilistID] = e.Name
		}
	}

	studioNames := make([]string, 0, len(seenStudio))
	anilistStudioIDs := make([]int32, 0, len(seenStudio))
	for id, name := range seenStudio {
		anilistStudioIDs = append(anilistStudioIDs, id)
		studioNames = append(studioNames, name)
	}

	// Upsert studios OUTSIDE the per-chunk transaction and under a process
	// mutex. Concurrent chunks touching overlapping studio names caused
	// deadlocks on the studio unique-index when the upsert lived inside the
	// same tx as the anime_studio DELETE+INSERT. The anime_studio writes
	// partition cleanly by anime_id, so only the shared studio table needs
	// serialization.
	nameToID := map[string]int32{}
	if len(studioNames) > 0 {
		studioUpsertMu.Lock()
		if _, err := h.PG.Exec(ctx,
			`INSERT INTO studio (name) SELECT unnest($1::text[]) ON CONFLICT (name) DO NOTHING`,
			studioNames); err != nil {
			studioUpsertMu.Unlock()
			return 0, skipped, 0, fmt.Errorf("upsert studios: %w", err)
		}
		studioUpsertMu.Unlock()

		rows, err := h.PG.Query(ctx, `SELECT name, id FROM studio WHERE name = ANY($1)`, studioNames)
		if err != nil {
			return 0, skipped, 0, fmt.Errorf("lookup studios: %w", err)
		}
		for rows.Next() {
			var name string
			var id int32
			if err := rows.Scan(&name, &id); err != nil {
				rows.Close()
				return 0, skipped, 0, err
			}
			nameToID[name] = id
		}
		rows.Close()
	}

	studioALIDToID := make(map[int32]int32, len(seenStudio))
	unresolvedSample := int32(0)
	for i, aid := range anilistStudioIDs {
		if internalID, ok := nameToID[studioNames[i]]; ok {
			studioALIDToID[aid] = internalID
		} else if unresolvedSample == 0 {
			unresolvedSample = aid
		}
	}
	if len(studioALIDToID) < len(seenStudio) {
		log.Warn("recover studios: some studio IDs did not resolve",
			"unresolved", len(seenStudio)-len(studioALIDToID),
			"sample_anilist_studio_id", unresolvedSample)
	}

	// Build junction rows for anime we're replacing.
	var (
		animeIDs  []int32
		studioIDs []int32
		isMains   []bool
	)
	for internalID, anilistID := range toReplace {
		for _, e := range fetched[anilistID] {
			sid, ok := studioALIDToID[e.AnilistID]
			if !ok {
				continue
			}
			animeIDs = append(animeIDs, internalID)
			studioIDs = append(studioIDs, sid)
			isMains = append(isMains, e.IsMain)
		}
	}

	// Only DELETE for anime with a replacement set. Same safety as the
	// pipeline fix: never DELETE without a confirmed replacement.
	replaceSet := make(map[int32]struct{}, len(animeIDs))
	for _, id := range animeIDs {
		replaceSet[id] = struct{}{}
	}
	replaceIDs := make([]int32, 0, len(replaceSet))
	for id := range replaceSet {
		replaceIDs = append(replaceIDs, id)
	}
	// Anime that had edges but none of their studios resolved: skip, don't delete.
	noResolveSkipped := len(toReplace) - len(replaceIDs)
	if noResolveSkipped > 0 {
		skipped += noResolveSkipped
		log.Warn("recover studios: anime had edges but zero resolved studios",
			"count", noResolveSkipped)
	}

	// Serialize anime_studio writes — see animeStudioWriteMu comment.
	animeStudioWriteMu.Lock()
	defer animeStudioWriteMu.Unlock()

	tx, err := h.PG.Begin(ctx)
	if err != nil {
		return 0, skipped, 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(replaceIDs) > 0 {
		if _, err := tx.Exec(ctx,
			`DELETE FROM anime_studio WHERE anime_id = ANY($1)`,
			replaceIDs); err != nil {
			return 0, skipped, 0, fmt.Errorf("delete anime_studio: %w", err)
		}
	}

	if len(animeIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO anime_studio (anime_id, studio_id, is_main)
			SELECT DISTINCT ON (a, s) a, s, m FROM unnest($1::int[], $2::int[], $3::bool[]) AS t(a, s, m)
			ON CONFLICT (anime_id, studio_id) DO UPDATE SET is_main = EXCLUDED.is_main`,
			animeIDs, studioIDs, isMains); err != nil {
			return 0, skipped, 0, fmt.Errorf("insert anime_studio: %w", err)
		}
	}

	// Stamp studios_checked_at for every anime AniList gave us a definitive
	// answer for — including ones that came back with empty edges or 404.
	// loadStudioTargets uses this to stop re-targeting anime AniList simply
	// has no studio data for, which is the only way the run converges.
	if len(checkedInternal) > 0 {
		if _, err := tx.Exec(ctx,
			`UPDATE anime SET studios_checked_at = NOW() WHERE id = ANY($1)`,
			checkedInternal); err != nil {
			return 0, skipped, 0, fmt.Errorf("update studios_checked_at: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, skipped, 0, fmt.Errorf("commit: %w", err)
	}
	return len(replaceIDs), skipped, len(animeIDs), nil
}

// -----------------------------------------------------------------------------
// AniList studios query
// -----------------------------------------------------------------------------

type studioEdge struct {
	AnilistID int32
	Name      string
	IsMain    bool
}

func buildStudiosQuery(ids []int32) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, id := range ids {
		fmt.Fprintf(&b,
			"  m%d: Media(id: %d) { id studios { edges { isMain node { id name } } } }\n",
			id, id)
	}
	b.WriteString("}")
	return b.String()
}

// studiosFetchResult is the structured outcome of one fetchStudios call.
//
// AniList's GraphQL endpoint has a nasty quirk: if ANY alias in a batched
// query returns a 404 ("Not Found"), the entire `data` object comes back
// with every alias set to null — even the ones that would have succeeded.
// The previous implementation interpreted that as "every anime flaked" and
// fell into a per-ID singleton retry loop, blowing each chunk up into 50+
// extra requests. We now parse error `locations` to identify the failing
// aliases by line number, drop them from the query, and retry the batch as
// a whole. Confirmed-not-found IDs are reported back so the caller can
// persist that fact and stop targeting them.
type studiosFetchResult struct {
	edges    map[int32][]studioEdge // anime anilist id → studio edges (only for non-null responses)
	checked  map[int32]struct{}     // anime ids AniList gave a definitive answer for (incl. empty edges + 404)
	notFound map[int32]struct{}     // subset of `checked`: anime AniList returned 404 for
}

// maxStudiosBatchPrunes caps how many times we'll re-run a batch with
// failing aliases removed before giving up. Each Not Found error costs one
// retry; in practice batches see <5 NotFound IDs, so 6 is comfortable.
const maxStudiosBatchPrunes = 6

func (c *graphQLClient) fetchStudios(ctx context.Context, ids []int32) (studiosFetchResult, error) {
	result := studiosFetchResult{
		edges:    map[int32][]studioEdge{},
		checked:  map[int32]struct{}{},
		notFound: map[int32]struct{}{},
	}

	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.MaxDelay = 30 * time.Second
	cfg.Jitter = false

	// remaining tracks the IDs still queued for AniList. Each iteration
	// either parses a clean response (done) or trims confirmed-not-found
	// IDs and loops.
	remaining := append([]int32(nil), ids...)

	for prune := 0; prune <= maxStudiosBatchPrunes; prune++ {
		if len(remaining) == 0 {
			break
		}
		// Snapshot the IDs going into this attempt; needed to map error
		// locations (which reference the query string we just sent) back
		// to anilist IDs.
		batch := append([]int32(nil), remaining...)
		query := buildStudiosQuery(batch)

		var (
			notFoundLines  map[int]struct{} // 1-based line numbers AniList flagged Not Found
			batchHadErrors bool
		)
		err := retry.Do(cfg, func(_ int) error {
			body, err := c.do(ctx, graphQLRequest{Query: query})
			if err != nil {
				return err
			}

			var env graphQLEnvelope
			if err := json.Unmarshal(body, &env); err != nil {
				return retry.Permanent(fmt.Errorf("decode envelope: %w", err))
			}

			notFoundLines = map[int]struct{}{}
			batchHadErrors = false
			for _, e := range env.Errors {
				lower := strings.ToLower(e.Message)
				switch {
				case strings.Contains(lower, "not found") || strings.Contains(lower, "private"):
					batchHadErrors = true
					for _, loc := range e.Locations {
						notFoundLines[loc.Line] = struct{}{}
					}
				case strings.Contains(lower, "complexity"):
					return retry.Permanent(fmt.Errorf("complexity: %s", e.Message))
				default:
					return fmt.Errorf("graphql: %s", e.Message)
				}
			}
			if env.Data == nil {
				return retry.Permanent(fmt.Errorf("nil data with no actionable errors"))
			}

			// Even when AniList nulls every alias because of one 404, the
			// non-erroring aliases will still come back in subsequent
			// pruned attempts. We only commit data from the SUCCESSFUL
			// response (no errors) — partial-null responses are unsafe to
			// trust because we can't tell "AniList has no studios for X"
			// apart from "X was nulled as collateral damage from a 404".
			if !batchHadErrors {
				for _, id := range batch {
					key := fmt.Sprintf("m%d", id)
					raw, ok := env.Data[key]
					if !ok || len(raw) == 0 || string(raw) == "null" {
						continue
					}
					var media struct {
						ID      int32 `json:"id"`
						Studios struct {
							Edges []struct {
								IsMain bool `json:"isMain"`
								Node   struct {
									ID   int32  `json:"id"`
									Name string `json:"name"`
								} `json:"node"`
							} `json:"edges"`
						} `json:"studios"`
					}
					if err := json.Unmarshal(raw, &media); err != nil {
						continue
					}
					if media.ID == 0 {
						continue
					}
					edges := make([]studioEdge, 0, len(media.Studios.Edges))
					for _, e := range media.Studios.Edges {
						if e.Node.ID == 0 {
							continue
						}
						edges = append(edges, studioEdge{
							AnilistID: e.Node.ID,
							Name:      e.Node.Name,
							IsMain:    e.IsMain,
						})
					}
					// Either populated or empty — both are a definitive
					// answer from AniList for this anime.
					result.edges[media.ID] = edges
					result.checked[media.ID] = struct{}{}
				}
			}
			return nil
		})
		if err != nil {
			return result, err
		}

		if !batchHadErrors {
			// Clean response — every ID in `batch` got a definitive
			// answer (present or null-via-no-data). Mark unanswered ones
			// as checked too: AniList responded without errors and just
			// omitted them, so they don't exist.
			for _, id := range batch {
				result.checked[id] = struct{}{}
			}
			return result, nil
		}

		// Prune confirmed Not Found IDs from `remaining` and retry the
		// batch. buildStudiosQuery emits one alias per line starting at
		// line 2 (line 1 is the opening `{`), so line N corresponds to
		// batch[N-2].
		next := remaining[:0]
		pruned := 0
		for i, id := range batch {
			if _, bad := notFoundLines[i+2]; bad {
				result.checked[id] = struct{}{}
				result.notFound[id] = struct{}{}
				pruned++
				continue
			}
			next = append(next, id)
		}
		remaining = next
		if pruned == 0 {
			// Errors but no usable locations — bail with what we have so
			// the caller can handle it as a soft failure rather than
			// looping forever.
			return result, fmt.Errorf("graphql errors with no resolvable alias locations: %d error(s)", len(notFoundLines))
		}
	}

	if len(remaining) > 0 {
		return result, fmt.Errorf("studios batch did not converge after %d prunes (%d ids unresolved)", maxStudiosBatchPrunes, len(remaining))
	}
	return result, nil
}
