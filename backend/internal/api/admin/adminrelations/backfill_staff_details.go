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

	"github.com/jackc/pgx/v5"

	"anigraph/backend/internal/api/admin/shared"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"
)

var (
	backfillStaffMu      sync.Mutex
	backfillStaffRunning bool
)

// staffDetailsBatchSize: aliased Staff(id:N) lookups per GraphQL call.
// Empirically each aliased Staff selection (with name/image/dateOfBirth/
// dateOfDeath/primaryOccupations) costs 25 complexity points — not the
// ~3 we initially assumed — so 50 aliases blew the 500-cap (1250).
// 20 aliases × 25 = 500 exactly, the AniList ceiling.
const staffDetailsBatchSize = 20

// maxStaffDetailsPrunes caps the iterative Not-Found prune loop, mirroring
// the relations/studios path. AniList nulls every alias when any 404s, so
// we identify failures by error.location.line and retry pruned.
const maxStaffDetailsPrunes = 6

// BackfillStaffDetailsRequest configures a staff detail backfill.
//
// Default behavior (no body) selects every staff row whose detail fields
// are NULL — those whose `description IS NULL` after the bulk Neo4j
// import + the (formerly thin) incremental upsert. With explicit
// StaffIDs (anilist ids) we backfill exactly that set.
type BackfillStaffDetailsRequest struct {
	StaffIDs []int32 `json:"staffIds,omitempty"`
	// RefreshAll, when true and StaffIDs is empty, refreshes every staff
	// row in the table — even ones already populated. Off by default; the
	// default targets only rows missing detail data.
	RefreshAll     bool   `json:"refreshAll,omitempty"`
	BatchSize      int    `json:"batchSize,omitempty"`
	ProxyTemplate  string `json:"proxyTemplate,omitempty"`
	ProxyPortStart int    `json:"proxyPortStart,omitempty"`
	ProxyPortEnd   int    `json:"proxyPortEnd,omitempty"`
	MinIntervalMs  int    `json:"minIntervalMs,omitempty"`
}

type backfillStaffSummary struct {
	Success       bool   `json:"success"`
	RunID         string `json:"runId"`
	StaffTargeted int    `json:"staffTargeted"`
	StaffUpdated  int    `json:"staffUpdated"`
	StaffNotFound int    `json:"staffNotFound"`
	BatchesFailed int    `json:"batchesFailed"`
	WorkersQuit   int    `json:"workersQuit"`
	DurationMs    int64  `json:"durationMs"`
	Message       string `json:"message,omitempty"`
}

// BackfillStaffDetails re-fetches the full Staff record from AniList for
// staff whose detail fields are NULL (or for an explicit set), and merges
// the results into the staff table using shared.StaffUpsertSQL — the same
// COALESCE-preserving upsert the incremental pipeline uses. Existing
// populated columns are never overwritten with empty AniList values.
func (h *Handler) BackfillStaffDetails(w http.ResponseWriter, r *http.Request) {
	req := BackfillStaffDetailsRequest{}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("invalid body: %v", err))
			return
		}
	}

	runID := logging.NewRunID()
	opLogger := logger.With("run_id", runID, "operation", "backfill_staff_details")
	if reqID := logging.RequestID(r.Context()); reqID != "" {
		opLogger = opLogger.With("request_id", reqID)
	}

	backfillStaffMu.Lock()
	if backfillStaffRunning {
		backfillStaffMu.Unlock()
		httputil.JSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "Staff details backfill is already running. Check server logs for progress.",
		})
		return
	}
	backfillStaffRunning = true
	backfillStaffMu.Unlock()

	startedAt := time.Now()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				opLogger.Error("backfill staff panicked", "panic", v)
			}
			backfillStaffMu.Lock()
			backfillStaffRunning = false
			backfillStaffMu.Unlock()
		}()
		h.runBackfillStaffDetails(context.Background(), req, runID, startedAt, opLogger)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   "Staff details backfill started. Monitor server logs for progress.",
		"runId":     runID,
		"startedAt": startedAt.Format(time.RFC3339),
	})
}

func (h *Handler) runBackfillStaffDetails(ctx context.Context, req BackfillStaffDetailsRequest, runID string, start time.Time, opLogger *slog.Logger) {
	batchSize := staffDetailsBatchSize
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

	staffIDs, err := h.loadBackfillStaffTargets(ctx, req)
	if err != nil {
		opLogger.Error("load staff targets failed", "error", err)
		return
	}
	if len(staffIDs) == 0 {
		opLogger.Info("backfill staff complete", "message", "no staff matched filter",
			"duration_ms", time.Since(start).Milliseconds())
		return
	}
	opLogger.Info("backfill staff starting",
		"staff_count", len(staffIDs), "batch_size", batchSize)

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

	chunks := make([][]int32, 0, (len(staffIDs)+batchSize-1)/batchSize)
	for i := 0; i < len(staffIDs); i += batchSize {
		end := i + batchSize
		if end > len(staffIDs) {
			end = len(staffIDs)
		}
		chunks = append(chunks, staffIDs[i:end])
	}

	var (
		staffUpdated  atomic.Int64
		staffNotFound atomic.Int64
		batchesFailed atomic.Int64
		workersQuit   atomic.Int64
	)

	const maxChunkAttempts = 3
	type job struct {
		chunk    []int32
		attempts int
	}
	jobs := make(chan job, len(chunks)*maxChunkAttempts)
	var pending atomic.Int64
	pending.Store(int64(len(chunks)))
	for _, c := range chunks {
		jobs <- job{chunk: c}
	}
	finishJob := func() {
		if pending.Add(-1) == 0 {
			close(jobs)
		}
	}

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
				updated, notFound, err := h.processStaffDetailsChunk(ctx, cl, j.chunk, opLogger)
				if err != nil {
					if isCloudflareBlock(err) {
						j.attempts++
						if j.attempts < maxChunkAttempts {
							jobs <- j
							workersQuit.Add(1)
							opLogger.Warn("worker disabled (cloudflare block) — chunk requeued",
								"worker", idx, "chunk_attempts", j.attempts)
							return
						}
						batchesFailed.Add(1)
						workersQuit.Add(1)
						opLogger.Warn("worker disabled (cloudflare) — chunk exhausted retries",
							"worker", idx, "attempts", j.attempts, "error", err)
						finishJob()
						return
					}
					batchesFailed.Add(1)
					opLogger.Warn("chunk failed",
						"worker", idx, "chunk_size", len(j.chunk), "error", err)
					finishJob()
					continue
				}
				staffUpdated.Add(int64(updated))
				staffNotFound.Add(int64(notFound))
				finishJob()
				if n := staffUpdated.Load() + staffNotFound.Load(); n > 0 && n%500 == 0 {
					opLogger.Info("progress",
						"staff_updated", staffUpdated.Load(),
						"staff_not_found", staffNotFound.Load(),
						"batches_failed", batchesFailed.Load(),
						"workers_quit", workersQuit.Load())
				}
			}
		}(i, client)
	}
	wg.Wait()

	summary := backfillStaffSummary{
		Success:       true,
		RunID:         runID,
		StaffTargeted: len(staffIDs),
		StaffUpdated:  int(staffUpdated.Load()),
		StaffNotFound: int(staffNotFound.Load()),
		BatchesFailed: int(batchesFailed.Load()),
		WorkersQuit:   int(workersQuit.Load()),
		DurationMs:    time.Since(start).Milliseconds(),
	}
	opLogger.Info("backfill staff complete",
		"staff_updated", summary.StaffUpdated,
		"staff_not_found", summary.StaffNotFound,
		"batches_failed", summary.BatchesFailed,
		"workers_quit", summary.WorkersQuit,
		"duration_ms", summary.DurationMs)
}

// loadBackfillStaffTargets returns the anilist staff_ids to refresh.
//
// Selection rules:
//   - explicit StaffIDs: trust the caller, return exactly that set
//   - RefreshAll=true (and no StaffIDs): every row in the staff table
//   - default: rows whose detail fields are NULL — these are staff that
//     went through the thin pre-fix pipeline path and never received the
//     rich fields, plus any new staff added by recover-staff.
func (h *Handler) loadBackfillStaffTargets(ctx context.Context, req BackfillStaffDetailsRequest) ([]int32, error) {
	var (
		rows pgx.Rows
		err  error
	)
	switch {
	case len(req.StaffIDs) > 0:
		rows, err = h.PG.Query(ctx,
			`SELECT staff_id FROM staff WHERE staff_id = ANY($1) ORDER BY staff_id`,
			req.StaffIDs)
	case req.RefreshAll:
		rows, err = h.PG.Query(ctx,
			`SELECT staff_id FROM staff ORDER BY staff_id`)
	default:
		rows, err = h.PG.Query(ctx, `
			SELECT staff_id FROM staff
			WHERE description IS NULL
			   OR primary_occupations IS NULL
			ORDER BY staff_id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// processStaffDetailsChunk fetches one batch from AniList, parses each
// alias into a StaffUpsertRow, and applies them via pgx.Batch. Returns
// (updated, notFound) counts.
func (h *Handler) processStaffDetailsChunk(ctx context.Context, client *graphQLClient, chunk []int32, log *slog.Logger) (int, int, error) {
	parsed, notFound, err := client.fetchStaffDetails(ctx, chunk)
	if err != nil {
		return 0, 0, err
	}
	if len(parsed) == 0 {
		return 0, len(notFound), nil
	}

	batch := &pgx.Batch{}
	for _, row := range parsed {
		batch.Queue(shared.StaffUpsertSQL, shared.StaffUpsertArgs(row)...)
	}
	br := h.PG.SendBatch(ctx, batch)
	updated := 0
	for range parsed {
		if _, err := br.Exec(); err != nil {
			log.Warn("staff upsert row error", "error", err)
			continue
		}
		updated++
	}
	if cerr := br.Close(); cerr != nil {
		log.Warn("staff upsert batch close error", "error", cerr)
	}
	return updated, len(notFound), nil
}

// -----------------------------------------------------------------------------
// AniList staff details query (full-record alias batch)
// -----------------------------------------------------------------------------

// buildStaffDetailsQuery emits one aliased Staff(id:N) lookup per id.
// Mirrors scrape-incremental's buildStaffBatchQuery so the field set is
// guaranteed identical to whatever the regular scrape would write — that
// way StaffUpsertRow consumers stay consistent across both code paths.
func buildStaffDetailsQuery(ids []int32) string {
	const fields = `id name { full native alternative } languageV2 image { large medium } description primaryOccupations gender dateOfBirth { year month day } dateOfDeath { year month day } age yearsActive homeTown bloodType`
	var b strings.Builder
	b.WriteString("{\n")
	for _, id := range ids {
		fmt.Fprintf(&b, "  s%d: Staff(id: %d) { %s }\n", id, id, fields)
	}
	b.WriteString("}")
	return b.String()
}

// fetchStaffDetails runs the aliased Staff query and prunes Not Found
// aliases iteratively (same pattern as fetchRelations / fetchStudios).
// Returns (parsed_rows, not_found_ids, err). parsed_rows is empty until
// a full clean response comes back; partial-null responses are unsafe.
func (c *graphQLClient) fetchStaffDetails(ctx context.Context, ids []int32) ([]shared.StaffUpsertRow, []int32, error) {
	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.MaxDelay = 30 * time.Second
	cfg.Jitter = false

	var notFound []int32
	remaining := append([]int32(nil), ids...)

	for prune := 0; prune <= maxStaffDetailsPrunes; prune++ {
		if len(remaining) == 0 {
			return nil, notFound, nil
		}
		batch := append([]int32(nil), remaining...)
		query := buildStaffDetailsQuery(batch)

		var (
			notFoundLines  map[int]struct{}
			batchHadErrors bool
			parsed         []shared.StaffUpsertRow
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

			if !batchHadErrors {
				parsed = make([]shared.StaffUpsertRow, 0, len(batch))
				for _, id := range batch {
					key := fmt.Sprintf("s%d", id)
					raw, ok := env.Data[key]
					if !ok || len(raw) == 0 || string(raw) == "null" {
						continue
					}
					row, perr := parseAniListStaffJSON(raw)
					if perr != nil {
						continue
					}
					if row.StaffID == 0 {
						row.StaffID = id
					}
					parsed = append(parsed, row)
				}
			}
			return nil
		})
		if err != nil {
			return nil, notFound, err
		}

		if !batchHadErrors {
			return parsed, notFound, nil
		}

		// buildStaffDetailsQuery emits one alias per line starting at line 2.
		next := remaining[:0]
		pruned := 0
		for i, id := range batch {
			if _, bad := notFoundLines[i+2]; bad {
				notFound = append(notFound, id)
				pruned++
				continue
			}
			next = append(next, id)
		}
		remaining = next
		if pruned == 0 {
			return nil, notFound, fmt.Errorf("graphql errors with no resolvable alias locations: %d error(s)", len(notFoundLines))
		}
	}

	if len(remaining) > 0 {
		return nil, notFound, fmt.Errorf("staff details batch did not converge after %d prunes (%d ids unresolved)", maxStaffDetailsPrunes, len(remaining))
	}
	return nil, notFound, nil
}

// parseAniListStaffJSON converts AniList's Staff JSON into a StaffUpsertRow.
// Empty / missing fields stay empty/nil — the upsert SQL preserves
// existing DB values for blank inputs.
func parseAniListStaffJSON(raw json.RawMessage) (shared.StaffUpsertRow, error) {
	var s struct {
		ID   int32 `json:"id"`
		Name struct {
			Full        string   `json:"full"`
			Native      string   `json:"native"`
			Alternative []string `json:"alternative"`
		} `json:"name"`
		LanguageV2 string `json:"languageV2"`
		Image      struct {
			Large  string `json:"large"`
			Medium string `json:"medium"`
		} `json:"image"`
		Description        string   `json:"description"`
		PrimaryOccupations []string `json:"primaryOccupations"`
		Gender             string   `json:"gender"`
		DateOfBirth        struct {
			Year  *int32 `json:"year"`
			Month *int32 `json:"month"`
			Day   *int32 `json:"day"`
		} `json:"dateOfBirth"`
		DateOfDeath struct {
			Year  *int32 `json:"year"`
			Month *int32 `json:"month"`
			Day   *int32 `json:"day"`
		} `json:"dateOfDeath"`
		Age         *int32  `json:"age"`
		YearsActive []int32 `json:"yearsActive"`
		HomeTown    string  `json:"homeTown"`
		BloodType   string  `json:"bloodType"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return shared.StaffUpsertRow{}, err
	}
	row := shared.StaffUpsertRow{
		StaffID:            s.ID,
		NameEn:             s.Name.Full,
		NameJa:             s.Name.Native,
		Language:           s.LanguageV2,
		ImageLarge:         s.Image.Large,
		ImageMedium:        s.Image.Medium,
		Description:        s.Description,
		PrimaryOccupations: nilIfEmpty(s.PrimaryOccupations),
		Gender:             s.Gender,
		DOBYear:            s.DateOfBirth.Year,
		DOBMonth:           s.DateOfBirth.Month,
		DOBDay:             s.DateOfBirth.Day,
		DODYear:            s.DateOfDeath.Year,
		DODMonth:           s.DateOfDeath.Month,
		DODDay:             s.DateOfDeath.Day,
		Age:                s.Age,
		YearsActive:        nilIfEmptyInts(s.YearsActive),
		HomeTown:           s.HomeTown,
		BloodType:          s.BloodType,
		AlternativeNames:   nilIfEmpty(s.Name.Alternative),
	}
	return row, nil
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func nilIfEmptyInts(s []int32) []int32 {
	if len(s) == 0 {
		return nil
	}
	return s
}
