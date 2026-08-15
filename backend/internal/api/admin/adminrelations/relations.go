package adminrelations

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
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

	"github.com/andybalholm/brotli"
	"github.com/jackc/pgx/v5"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"
)

const (
	anilistAPIURL    = "https://graphql.anilist.co"
	defaultMinDelay  = 3800 * time.Millisecond
	defaultTimeout   = 45 * time.Second
	defaultBatchSize = 20 // aliased Media(id:N) lookups per GraphQL call
)

var logger = logging.Component("admin_relations")

var (
	recoverRelationsMu      sync.Mutex
	recoverRelationsRunning bool
)

// Handler holds dependencies for relations recovery endpoints.
type Handler struct {
	*shared.Deps
}

// NewHandler creates a relations admin Handler.
func NewHandler(deps *shared.Deps) *Handler {
	return &Handler{Deps: deps}
}

// RecoverRequest configures a relations recovery run.
type RecoverRequest struct {
	// AnilistIDs limits the run to a specific set of anime. When empty, every
	// anime in the DB is recovered.
	AnilistIDs []int32 `json:"anilistIds,omitempty"`
	// OnlyMissing, when true, skips anime that already have at least one
	// row in anime_relation.
	OnlyMissing bool `json:"onlyMissing,omitempty"`
	// BatchSize overrides the default aliased-IDs-per-GraphQL-call.
	BatchSize int `json:"batchSize,omitempty"`
	// ProxyTemplate/ProxyPortStart/ProxyPortEnd/MinIntervalMs override
	// the proxy pool configuration. All optional.
	ProxyTemplate  string `json:"proxyTemplate,omitempty"`
	ProxyPortStart int    `json:"proxyPortStart,omitempty"`
	ProxyPortEnd   int    `json:"proxyPortEnd,omitempty"`
	MinIntervalMs  int    `json:"minIntervalMs,omitempty"`
}

type recoverSummary struct {
	Success           bool   `json:"success"`
	RunID             string `json:"runId"`
	AnimeTargeted     int    `json:"animeTargeted"`
	AnimeProcessed    int    `json:"animeProcessed"`
	RelationsInserted int    `json:"relationsInserted"`
	BatchesFailed     int    `json:"batchesFailed"`
	DurationMs        int64  `json:"durationMs"`
	Message           string `json:"message,omitempty"`
}

// RecoverRelations re-fetches relations for every (or a filtered subset of)
// anime directly from AniList and atomically replaces the corresponding
// anime_relation rows. Uses the shared proxy pool with browser fingerprint
// rotation. Intended to undo data loss from a failed incremental sync.
func (h *Handler) RecoverRelations(w http.ResponseWriter, r *http.Request) {
	req := RecoverRequest{}
	if r.ContentLength > 0 {
		// Body is optional; tolerate empty POST.
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("invalid body: %v", err))
			return
		}
	}

	runID := logging.NewRunID()
	opLogger := logger.With("run_id", runID, "operation", "recover_relations")
	if reqID := logging.RequestID(r.Context()); reqID != "" {
		opLogger = opLogger.With("request_id", reqID)
	}

	recoverRelationsMu.Lock()
	if recoverRelationsRunning {
		recoverRelationsMu.Unlock()
		httputil.JSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "Relations recovery is already running. Check server logs for progress.",
		})
		return
	}
	recoverRelationsRunning = true
	recoverRelationsMu.Unlock()

	startedAt := time.Now()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				opLogger.Error("recover relations panicked", "panic", v)
			}
			recoverRelationsMu.Lock()
			recoverRelationsRunning = false
			recoverRelationsMu.Unlock()
		}()
		h.runRecoverRelations(context.Background(), req, runID, startedAt, opLogger)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   "Relations recovery started. Monitor server logs for progress.",
		"runId":     runID,
		"startedAt": startedAt.Format(time.RFC3339),
	})
}

func (h *Handler) runRecoverRelations(ctx context.Context, req RecoverRequest, runID string, start time.Time, opLogger *slog.Logger) {
	batchSize := defaultBatchSize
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

	// 1) Resolve target anime: anilist_id → internal id.
	anilistToInternal, err := h.loadTargetAnime(ctx, req)
	if err != nil {
		opLogger.Error("load target anime failed", "error", err)
		return
	}
	if len(anilistToInternal) == 0 {
		summary := recoverSummary{
			Success: true, RunID: runID, Message: "no anime matched filter",
			DurationMs: time.Since(start).Milliseconds(),
		}
		opLogger.Info("recover relations complete",
			"message", summary.Message,
			"duration_ms", summary.DurationMs)
		return
	}
	opLogger.Info("recover relations starting",
		"anime_count", len(anilistToInternal),
		"batch_size", batchSize,
		"only_missing", req.OnlyMissing)

	// 2) Build proxy workers (TLS fingerprint rotation).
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

	// 3) Flatten targets and chunk.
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

	// 4) Process chunks in parallel across the worker pool.
	var (
		animeProcessed    atomic.Int64
		relationsInserted atomic.Int64
		batchesFailed     atomic.Int64
	)

	jobs := make(chan []target, len(chunks))
	for _, c := range chunks {
		jobs <- c
	}
	close(jobs)

	var wg sync.WaitGroup
	for i, client := range clients {
		wg.Add(1)
		go func(idx int, cl *graphQLClient) {
			defer wg.Done()
			for chunk := range jobs {
				if err := ctx.Err(); err != nil {
					return
				}
				inserted, err := h.processChunk(ctx, cl, chunk, opLogger)
				if err != nil {
					batchesFailed.Add(1)
					opLogger.Warn("chunk failed",
						"worker", idx,
						"chunk_size", len(chunk),
						"error", err)
					continue
				}
				animeProcessed.Add(int64(len(chunk)))
				relationsInserted.Add(int64(inserted))
				if n := animeProcessed.Load(); n%500 == 0 {
					opLogger.Info("progress",
						"anime_processed", n,
						"relations_inserted", relationsInserted.Load(),
						"batches_failed", batchesFailed.Load())
				}
			}
		}(i, client)
	}
	wg.Wait()

	summary := recoverSummary{
		Success:           true,
		RunID:             runID,
		AnimeTargeted:     len(anilistToInternal),
		AnimeProcessed:    int(animeProcessed.Load()),
		RelationsInserted: int(relationsInserted.Load()),
		BatchesFailed:     int(batchesFailed.Load()),
		DurationMs:        time.Since(start).Milliseconds(),
	}
	opLogger.Info("recover relations complete",
		"anime_processed", summary.AnimeProcessed,
		"relations_inserted", summary.RelationsInserted,
		"batches_failed", summary.BatchesFailed,
		"duration_ms", summary.DurationMs)
}

// loadTargetAnime resolves the set of (anilist_id → internal id) anime to
// recover, honoring the filters in the request.
func (h *Handler) loadTargetAnime(ctx context.Context, req RecoverRequest) (map[int32]int32, error) {
	var (
		rows pgx.Rows
		err  error
	)

	switch {
	case req.OnlyMissing && len(req.AnilistIDs) > 0:
		rows, err = h.PG.Query(ctx, `
			SELECT a.anilist_id, a.id FROM anime a
			LEFT JOIN anime_relation ar ON ar.anime_id = a.id
			WHERE a.anilist_id = ANY($1)
			GROUP BY a.id
			HAVING COUNT(ar.anime_id) = 0`, req.AnilistIDs)
	case req.OnlyMissing:
		rows, err = h.PG.Query(ctx, `
			SELECT a.anilist_id, a.id FROM anime a
			LEFT JOIN anime_relation ar ON ar.anime_id = a.id
			GROUP BY a.id
			HAVING COUNT(ar.anime_id) = 0`)
	case len(req.AnilistIDs) > 0:
		rows, err = h.PG.Query(ctx, `
			SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`,
			req.AnilistIDs)
	default:
		rows, err = h.PG.Query(ctx, `SELECT anilist_id, id FROM anime`)
	}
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

// relType → rank. Must match pipeline.relationTypeRank; duplicated here so
// the two packages do not import each other.
func relationTypeRank(relationType string) int32 {
	switch relationType {
	case "PREQUEL":
		return 1
	case "SEQUEL":
		return 2
	case "PARENT":
		return 3
	case "SIDE_STORY":
		return 4
	case "SPIN_OFF":
		return 5
	case "ALTERNATIVE":
		return 6
	case "SUMMARY":
		return 7
	case "COMPILATION":
		return 8
	case "ADAPTATION":
		return 9
	case "SOURCE":
		return 10
	case "CHARACTER":
		return 11
	case "OTHER":
		return 12
	default:
		return 99
	}
}

// processChunk fetches relations for the given chunk from AniList and
// transactionally replaces anime_relation rows for the chunk's anime_ids.
// Returns the number of relation rows inserted.
func (h *Handler) processChunk(ctx context.Context, client *graphQLClient, chunk []target, log *slog.Logger) (int, error) {
	ids := make([]int32, len(chunk))
	for i, t := range chunk {
		ids[i] = t.anilistID
	}
	relations, err := client.fetchRelations(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("fetch relations: %w", err)
	}

	// Resolve related IDs (can include anime outside the chunk).
	anilistIDSet := map[int32]bool{}
	for _, r := range relations {
		anilistIDSet[r.sourceAnilistID] = true
		anilistIDSet[r.relatedAnilistID] = true
	}
	anilistIDs := make([]int32, 0, len(anilistIDSet))
	for id := range anilistIDSet {
		anilistIDs = append(anilistIDs, id)
	}

	anilistToInternal := map[int32]int32{}
	if len(anilistIDs) > 0 {
		rows, err := h.PG.Query(ctx, `SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`, anilistIDs)
		if err != nil {
			return 0, fmt.Errorf("lookup related anime: %w", err)
		}
		for rows.Next() {
			var anilistID, internalID int32
			if err := rows.Scan(&anilistID, &internalID); err != nil {
				rows.Close()
				return 0, err
			}
			anilistToInternal[anilistID] = internalID
		}
		rows.Close()
	}

	// Dedup by (anime_id, related_anime_id); keep lowest rank.
	type entry struct {
		aID, rID, rank int32
		relType        string
	}
	dedup := map[[2]int32]entry{}
	for _, rel := range relations {
		aID, ok1 := anilistToInternal[rel.sourceAnilistID]
		rID, ok2 := anilistToInternal[rel.relatedAnilistID]
		if !ok1 || !ok2 {
			continue
		}
		rank := relationTypeRank(rel.relationType)
		key := [2]int32{aID, rID}
		if prev, ok := dedup[key]; ok && prev.rank <= rank {
			continue
		}
		dedup[key] = entry{aID, rID, rank, rel.relationType}
	}

	animeIDs := make([]int32, 0, len(dedup))
	relatedIDs := make([]int32, 0, len(dedup))
	relTypes := make([]string, 0, len(dedup))
	typeRanks := make([]int32, 0, len(dedup))
	for _, e := range dedup {
		animeIDs = append(animeIDs, e.aID)
		relatedIDs = append(relatedIDs, e.rID)
		relTypes = append(relTypes, e.relType)
		typeRanks = append(typeRanks, e.rank)
	}

	// Collect the internal anime_ids the chunk covers — these are the scopes
	// we DELETE from. We only replace rows anchored at one of the chunk's
	// anime, leaving "inbound" relations from out-of-chunk anime untouched.
	chunkInternalIDs := make([]int32, len(chunk))
	for i, t := range chunk {
		chunkInternalIDs[i] = t.internalID
	}

	tx, err := h.PG.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`DELETE FROM anime_relation WHERE anime_id = ANY($1)`,
		chunkInternalIDs); err != nil {
		return 0, fmt.Errorf("delete chunk relations: %w", err)
	}

	if len(animeIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO anime_relation (anime_id, related_anime_id, relation_type, relation_type_rank)
			SELECT * FROM unnest($1::int[], $2::int[], $3::text[], $4::int[])
			ON CONFLICT (anime_id, related_anime_id) DO UPDATE SET
				relation_type = EXCLUDED.relation_type,
				relation_type_rank = EXCLUDED.relation_type_rank`,
			animeIDs, relatedIDs, relTypes, typeRanks); err != nil {
			return 0, fmt.Errorf("insert relations: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	_ = log // logger is passed for future per-chunk debug output
	return len(animeIDs), nil
}

// -----------------------------------------------------------------------------
// AniList GraphQL client
// -----------------------------------------------------------------------------

type target struct {
	anilistID, internalID int32
}

type graphQLClient struct {
	worker *proxy.Worker
	logger *slog.Logger
}

type graphQLRequest struct {
	Query string `json:"query"`
}

type graphQLError struct {
	Message   string            `json:"message"`
	Status    int               `json:"status,omitempty"`
	Locations []graphQLErrorLoc `json:"locations,omitempty"`
}

type graphQLErrorLoc struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type graphQLEnvelope struct {
	Data   map[string]json.RawMessage `json:"data"`
	Errors []graphQLError             `json:"errors,omitempty"`
}

type anilistRelation struct {
	sourceAnilistID, relatedAnilistID int32
	relationType                      string
}

// fetchRelations fires one aliased GraphQL query that looks up relations for
// each id in `ids` via Media(id: N) aliases. Retries on transient errors.
//
// AniList nulls every alias's `data` if any single alias 404s. We can't trust
// a partial response — we don't know which nulls are real and which are
// collateral. So when we see Not Found errors, we use error.location.line to
// identify the failing alias positions, drop those ids, and retry the batch.
// This avoids the prior per-ID fallback that issued one request per id in
// the chunk on every Not-Found-tainted batch.
func (c *graphQLClient) fetchRelations(ctx context.Context, ids []int32) ([]anilistRelation, error) {
	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.MaxDelay = 30 * time.Second
	cfg.Jitter = false

	var out []anilistRelation
	remaining := append([]int32(nil), ids...)

	const maxPrunes = 6
	for prune := 0; prune <= maxPrunes; prune++ {
		if len(remaining) == 0 {
			break
		}
		batch := append([]int32(nil), remaining...)
		query := buildRelationsQuery(batch)

		var (
			notFoundLines  map[int]struct{}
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

			// Only commit data from a clean (no-errors) response — partial
			// responses are corrupted by the alias-null-out behavior.
			if !batchHadErrors {
				for _, id := range batch {
					key := fmt.Sprintf("m%d", id)
					raw, ok := env.Data[key]
					if !ok || len(raw) == 0 || string(raw) == "null" {
						continue
					}
					var media struct {
						ID        int32 `json:"id"`
						Relations struct {
							Edges []struct {
								RelationType string `json:"relationType"`
								Node         struct {
									ID int32 `json:"id"`
								} `json:"node"`
							} `json:"edges"`
						} `json:"relations"`
					}
					if err := json.Unmarshal(raw, &media); err != nil {
						continue
					}
					if media.ID == 0 {
						continue
					}
					for _, edge := range media.Relations.Edges {
						if edge.Node.ID == 0 || edge.RelationType == "" {
							continue
						}
						out = append(out, anilistRelation{
							sourceAnilistID:  media.ID,
							relatedAnilistID: edge.Node.ID,
							relationType:     edge.RelationType,
						})
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}

		if !batchHadErrors {
			return out, nil
		}

		// buildRelationsQuery emits one alias per line starting at line 2.
		next := remaining[:0]
		pruned := 0
		for i, id := range batch {
			if _, bad := notFoundLines[i+2]; bad {
				pruned++
				continue
			}
			next = append(next, id)
		}
		remaining = next
		if pruned == 0 {
			return nil, fmt.Errorf("graphql errors with no resolvable alias locations: %d error(s)", len(notFoundLines))
		}
	}

	if len(remaining) > 0 {
		return nil, fmt.Errorf("relations batch did not converge after %d prunes (%d ids unresolved)", maxPrunes, len(remaining))
	}
	return out, nil
}

// buildRelationsQuery writes one GraphQL document with an aliased Media(id:N)
// lookup per id — avoids OFFSET pagination entirely.
func buildRelationsQuery(ids []int32) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, id := range ids {
		fmt.Fprintf(&b,
			"  m%d: Media(id: %d) { id relations { edges { relationType node { id } } } }\n",
			id, id)
	}
	b.WriteString("}")
	return b.String()
}

// do sends a POST to AniList GraphQL via the rate-limited proxy worker,
// honoring browser header spoofing.
func (c *graphQLClient) do(ctx context.Context, payload graphQLRequest) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, retry.Permanent(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, anilistAPIURL, bytes.NewBuffer(body))
	if err != nil {
		return nil, retry.Permanent(err)
	}
	ua, secChUa, secChUaPlatform := c.worker.BrowserHeaders()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	req.Header.Set("Origin", "https://anilist.co")
	req.Header.Set("Referer", "https://anilist.co/")
	req.Header.Set("User-Agent", ua)
	if secChUa != "" {
		req.Header.Set("Sec-Ch-Ua", secChUa)
		req.Header.Set("Sec-Ch-Ua-Mobile", "?0")
		req.Header.Set("Sec-Ch-Ua-Platform", secChUaPlatform)
	}
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "same-site")

	resp, err := c.worker.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		wait := retry.RetryAfterDelay(resp, 60*time.Second)
		c.logger.Warn("AniList rate limited", "wait", wait.String())
		time.Sleep(wait)
		return nil, fmt.Errorf("rate limited (429)")
	}
	if retry.IsRetryableHTTPStatus(resp.StatusCode) || resp.StatusCode == http.StatusForbidden {
		bodyReader, _ := decompressedReader(resp)
		var snippet string
		if bodyReader != nil {
			defer func() { _ = bodyReader.Close() }()
			data, _ := io.ReadAll(io.LimitReader(bodyReader, 512))
			snippet = strings.TrimSpace(strings.ReplaceAll(string(data), "\n", " "))
		}
		ct := resp.Header.Get("Content-Type")
		cfRay := resp.Header.Get("Cf-Ray")
		server := resp.Header.Get("Server")
		return nil, fmt.Errorf("status %d (server=%q cf-ray=%q content-type=%q body=%q)",
			resp.StatusCode, server, cfRay, ct, snippet)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, retry.Permanent(fmt.Errorf("status %d", resp.StatusCode))
	}
	// AniList returns HTTP 404 when any alias targets a deleted anime; body
	// still contains valid data for the other aliases.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, retry.Permanent(fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data))))
	}

	reader, derr := decompressedReader(resp)
	if derr != nil {
		return nil, retry.Permanent(derr)
	}
	defer func() { _ = reader.Close() }()
	return io.ReadAll(reader)
}

func decompressedReader(resp *http.Response) (io.ReadCloser, error) {
	switch resp.Header.Get("Content-Encoding") {
	case "gzip":
		return gzip.NewReader(resp.Body)
	case "br":
		return io.NopCloser(brotli.NewReader(resp.Body)), nil
	case "deflate":
		return flate.NewReader(resp.Body), nil
	default:
		return resp.Body, nil
	}
}
