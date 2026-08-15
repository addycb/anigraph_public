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
	recoverStaffMu      sync.Mutex
	recoverStaffRunning bool
	// staffUpsertMu serializes the staff ON CONFLICT inserts across
	// concurrent workers. Same justification as studioUpsertMu in
	// recover_studios.go: parallel ON CONFLICT inserts on overlapping
	// rows can deadlock on the unique index, and the same staff member
	// (e.g., a prolific voice actor) shows up across many anime. The
	// per-anime anime_staff tx partitions cleanly by anime_id, so only
	// the shared staff table needs serialization.
	staffUpsertMu sync.Mutex
)

const (
	staffPerPage = 25
	// maxStaffPages is a sanity cap to prevent a runaway loop, not a
	// product limit. Some long-running compilations / variety anime
	// (e.g. anilist_id=97940) have several thousand staff edges, so
	// 400 pages × 25 perPage = 10k edges is enough headroom while still
	// bounding worst-case fetch cost per anime.
	maxStaffPages = 400
)

// RecoverStaffRequest configures a staff recovery run. Mirrors the studios
// recovery body: optional anilistIds for spot fixes; otherwise we run the
// page-aligned heuristic to find anime whose staff count is exactly a
// multiple of 25 (the prior batched-page bug truncated extra-page edges
// when any task in the batch hit a deleted/private anime).
type RecoverStaffRequest struct {
	AnilistIDs     []int32 `json:"anilistIds,omitempty"`
	ProxyTemplate  string  `json:"proxyTemplate,omitempty"`
	ProxyPortStart int     `json:"proxyPortStart,omitempty"`
	ProxyPortEnd   int     `json:"proxyPortEnd,omitempty"`
	MinIntervalMs  int     `json:"minIntervalMs,omitempty"`
}

type recoverStaffSummary struct {
	Success         bool   `json:"success"`
	RunID           string `json:"runId"`
	AnimeTargeted   int    `json:"animeTargeted"`
	AnimeReplaced   int    `json:"animeReplaced"`
	AnimeUnchanged  int    `json:"animeUnchanged"` // safety floor: AniList <= DB
	AnimeNotFound   int    `json:"animeNotFound"`
	AnimeFailed     int    `json:"animeFailed"`
	StaffEdgesAdded int    `json:"staffEdgesAdded"` // total new edges across all replaced anime
	WorkersQuit     int    `json:"workersQuit"`
	DurationMs      int64  `json:"durationMs"`
	Message         string `json:"message,omitempty"`
}

// RecoverStaff re-fetches staff edges for anime whose stored count is
// page-aligned (a multiple of 25 ≥25), or for an explicit anilist id list.
// It paginates AniList directly (one call per page, rate-limited via the
// proxy worker pool) and only replaces anime_staff rows when AniList
// returns strictly more edges than the DB has. Same safety floor as
// recover-studios: never DELETE without a confirmed superset replacement.
func (h *Handler) RecoverStaff(w http.ResponseWriter, r *http.Request) {
	req := RecoverStaffRequest{}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("invalid body: %v", err))
			return
		}
	}

	runID := logging.NewRunID()
	opLogger := logger.With("run_id", runID, "operation", "recover_staff")
	if reqID := logging.RequestID(r.Context()); reqID != "" {
		opLogger = opLogger.With("request_id", reqID)
	}

	recoverStaffMu.Lock()
	if recoverStaffRunning {
		recoverStaffMu.Unlock()
		httputil.JSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "Staff recovery is already running. Check server logs for progress.",
		})
		return
	}
	recoverStaffRunning = true
	recoverStaffMu.Unlock()

	startedAt := time.Now()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				opLogger.Error("recover staff panicked", "panic", v)
			}
			recoverStaffMu.Lock()
			recoverStaffRunning = false
			recoverStaffMu.Unlock()
		}()
		h.runRecoverStaff(context.Background(), req, runID, startedAt, opLogger)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   "Staff recovery started. Monitor server logs for progress.",
		"runId":     runID,
		"startedAt": startedAt.Format(time.RFC3339),
	})
}

type staffTarget struct {
	anilistID  int32
	internalID int32
	dbCount    int
}

func (h *Handler) runRecoverStaff(ctx context.Context, req RecoverStaffRequest, runID string, start time.Time, opLogger *slog.Logger) {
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

	targets, err := h.loadStaffTargets(ctx, req)
	if err != nil {
		opLogger.Error("load staff targets failed", "error", err)
		return
	}
	if len(targets) == 0 {
		opLogger.Info("recover staff complete",
			"message", "no anime matched filter",
			"duration_ms", time.Since(start).Milliseconds())
		return
	}
	opLogger.Info("recover staff starting", "anime_count", len(targets))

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

	var (
		animeReplaced   atomic.Int64
		animeUnchanged  atomic.Int64
		animeNotFound   atomic.Int64
		animeFailed     atomic.Int64
		staffEdgesAdded atomic.Int64
		workersQuit     atomic.Int64
	)

	const maxAttempts = 3
	type job struct {
		t        staffTarget
		attempts int
	}
	jobs := make(chan job, len(targets)*maxAttempts)
	var pending atomic.Int64
	pending.Store(int64(len(targets)))
	for _, t := range targets {
		jobs <- job{t: t}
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
				outcome, added, err := h.processStaffTarget(ctx, cl, j.t, opLogger)
				if err != nil {
					if isCloudflareBlock(err) {
						j.attempts++
						if j.attempts < maxAttempts {
							jobs <- j
							workersQuit.Add(1)
							opLogger.Warn("worker disabled (cloudflare block) — anime requeued",
								"worker", idx, "anilist_id", j.t.anilistID,
								"attempts", j.attempts)
							return
						}
						animeFailed.Add(1)
						workersQuit.Add(1)
						opLogger.Warn("anime exhausted retries (cloudflare)",
							"worker", idx, "anilist_id", j.t.anilistID, "error", err)
						finishJob()
						return
					}
					animeFailed.Add(1)
					opLogger.Warn("anime fetch failed",
						"worker", idx, "anilist_id", j.t.anilistID, "error", err)
					finishJob()
					continue
				}
				switch outcome {
				case staffOutcomeReplaced:
					animeReplaced.Add(1)
					staffEdgesAdded.Add(int64(added))
				case staffOutcomeUnchanged:
					animeUnchanged.Add(1)
				case staffOutcomeNotFound:
					animeNotFound.Add(1)
				}
				finishJob()
				if n := animeReplaced.Load() + animeUnchanged.Load() + animeNotFound.Load(); n > 0 && n%50 == 0 {
					opLogger.Info("progress",
						"anime_replaced", animeReplaced.Load(),
						"anime_unchanged", animeUnchanged.Load(),
						"anime_not_found", animeNotFound.Load(),
						"anime_failed", animeFailed.Load(),
						"staff_edges_added", staffEdgesAdded.Load(),
						"workers_quit", workersQuit.Load())
				}
			}
		}(i, client)
	}
	wg.Wait()

	summary := recoverStaffSummary{
		Success:         true,
		RunID:           runID,
		AnimeTargeted:   len(targets),
		AnimeReplaced:   int(animeReplaced.Load()),
		AnimeUnchanged:  int(animeUnchanged.Load()),
		AnimeNotFound:   int(animeNotFound.Load()),
		AnimeFailed:     int(animeFailed.Load()),
		StaffEdgesAdded: int(staffEdgesAdded.Load()),
		WorkersQuit:     int(workersQuit.Load()),
		DurationMs:      time.Since(start).Milliseconds(),
	}
	opLogger.Info("recover staff complete",
		"anime_replaced", summary.AnimeReplaced,
		"anime_unchanged", summary.AnimeUnchanged,
		"anime_not_found", summary.AnimeNotFound,
		"anime_failed", summary.AnimeFailed,
		"staff_edges_added", summary.StaffEdgesAdded,
		"workers_quit", summary.WorkersQuit,
		"duration_ms", summary.DurationMs)
}

// loadStaffTargets returns (anilist_id, internal_id, current_db_count) for
// every anime to recover. With an explicit AnilistIDs list, that exact set
// is returned (no page-aligned filter). Without it, the heuristic that
// originally identified suspects is applied.
func (h *Handler) loadStaffTargets(ctx context.Context, req RecoverStaffRequest) ([]staffTarget, error) {
	var (
		query string
		args  []any
	)
	if len(req.AnilistIDs) > 0 {
		query = `
			SELECT a.anilist_id, a.id, COUNT(ast.staff_id) AS staff_n
			FROM anime a
			LEFT JOIN anime_staff ast ON ast.anime_id = a.id
			WHERE a.anilist_id = ANY($1)
			GROUP BY a.id, a.anilist_id`
		args = []any{req.AnilistIDs}
	} else {
		query = `
			SELECT a.anilist_id, a.id, COUNT(*) AS staff_n
			FROM anime a
			JOIN anime_staff ast ON ast.anime_id = a.id
			WHERE a.type = 'ANIME'
			GROUP BY a.id, a.anilist_id
			HAVING COUNT(*) >= 25 AND COUNT(*) % 25 = 0
			ORDER BY COUNT(*) DESC`
	}
	rows, err := h.PG.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []staffTarget
	for rows.Next() {
		var t staffTarget
		var n int64
		if err := rows.Scan(&t.anilistID, &t.internalID, &n); err != nil {
			return nil, err
		}
		t.dbCount = int(n)
		out = append(out, t)
	}
	return out, rows.Err()
}

type staffOutcome int

const (
	staffOutcomeReplaced staffOutcome = iota
	staffOutcomeUnchanged
	staffOutcomeNotFound
)

type fetchedStaffEdge struct {
	anilistStaffID int32
	nameEn         string
	nameJa         string
	imageLarge     string
	imageMedium    string
	role           string
}

// processStaffTarget paginates AniList for a single anime, applies the
// safety floor, and (if the floor passes) replaces the anime_staff rows.
// Returns (outcome, edges_added). edges_added is len(new_set) - dbCount
// when replaced, else 0.
func (h *Handler) processStaffTarget(ctx context.Context, client *graphQLClient, t staffTarget, log *slog.Logger) (staffOutcome, int, error) {
	edges, notFound, err := client.fetchAllStaffPages(ctx, t.anilistID)
	if err != nil {
		return 0, 0, err
	}
	if notFound {
		return staffOutcomeNotFound, 0, nil
	}

	// Safety floor: only replace if AniList strictly exceeds the DB count.
	// Equal counts are page-aligned coincidences (not bugs); fewer is a
	// suspicious flake we refuse to act on.
	if len(edges) <= t.dbCount {
		return staffOutcomeUnchanged, 0, nil
	}

	// Aggregate roles per (anilist staff id) so we don't insert multiple
	// rows for the same staff member appearing twice in the edges list.
	type aggKey = int32
	type aggVal struct {
		nameEn, nameJa, imageLarge, imageMedium string
		roles                                   []string
	}
	agg := map[aggKey]*aggVal{}
	for _, e := range edges {
		if e.anilistStaffID == 0 {
			continue
		}
		v, ok := agg[e.anilistStaffID]
		if !ok {
			v = &aggVal{
				nameEn:      e.nameEn,
				nameJa:      e.nameJa,
				imageLarge:  e.imageLarge,
				imageMedium: e.imageMedium,
			}
			agg[e.anilistStaffID] = v
		}
		if v.nameEn == "" {
			v.nameEn = e.nameEn
		}
		if v.nameJa == "" {
			v.nameJa = e.nameJa
		}
		if v.imageLarge == "" {
			v.imageLarge = e.imageLarge
		}
		if v.imageMedium == "" {
			v.imageMedium = e.imageMedium
		}
		if e.role != "" {
			v.roles = append(v.roles, e.role)
		}
	}

	// Upsert staff rows so any newly-seen staff exist before we insert
	// junction rows. ON CONFLICT (staff_id) preserves existing internal IDs.
	staffAnilistIDs := make([]int32, 0, len(agg))
	staffNamesEn := make([]string, 0, len(agg))
	staffNamesJa := make([]string, 0, len(agg))
	staffImagesLarge := make([]string, 0, len(agg))
	staffImagesMedium := make([]string, 0, len(agg))
	for sid, v := range agg {
		staffAnilistIDs = append(staffAnilistIDs, sid)
		staffNamesEn = append(staffNamesEn, v.nameEn)
		staffNamesJa = append(staffNamesJa, v.nameJa)
		staffImagesLarge = append(staffImagesLarge, v.imageLarge)
		staffImagesMedium = append(staffImagesMedium, v.imageMedium)
	}
	// Mirror the regular pipeline's staff upsert (pipeline.go ~L1444):
	// fill empty fields on existing rows, never overwrite a populated value
	// with an empty AniList response. Keeps recovered staff and pipeline-
	// inserted staff schema-equivalent.
	staffUpsertMu.Lock()
	_, upsertErr := h.PG.Exec(ctx, `
		INSERT INTO staff (staff_id, name_en, name_ja, image_large, image_medium)
		SELECT * FROM unnest($1::int[], $2::text[], $3::text[], $4::text[], $5::text[])
		ON CONFLICT (staff_id) DO UPDATE SET
			name_en = COALESCE(NULLIF(EXCLUDED.name_en, ''), staff.name_en),
			name_ja = COALESCE(NULLIF(EXCLUDED.name_ja, ''), staff.name_ja),
			image_large = COALESCE(NULLIF(EXCLUDED.image_large, ''), staff.image_large),
			image_medium = COALESCE(NULLIF(EXCLUDED.image_medium, ''), staff.image_medium)`,
		staffAnilistIDs, staffNamesEn, staffNamesJa, staffImagesLarge, staffImagesMedium)
	staffUpsertMu.Unlock()
	if upsertErr != nil {
		return 0, 0, fmt.Errorf("upsert staff: %w", upsertErr)
	}

	// Resolve anilist staff_id → internal staff.id.
	staffExtToInt := make(map[int32]int32, len(agg))
	rows, err := h.PG.Query(ctx,
		`SELECT staff_id, id FROM staff WHERE staff_id = ANY($1)`,
		staffAnilistIDs)
	if err != nil {
		return 0, 0, fmt.Errorf("lookup staff: %w", err)
	}
	for rows.Next() {
		var ext, intID int32
		if err := rows.Scan(&ext, &intID); err != nil {
			rows.Close()
			return 0, 0, err
		}
		staffExtToInt[ext] = intID
	}
	rows.Close()

	// Build junction rows. Skip any staff whose internal id we couldn't
	// resolve (shouldn't happen after the upsert, but stay defensive).
	var (
		animeIDsCol []int32
		staffIDsCol []int32
		rolesCol    []string
	)
	for sid, v := range agg {
		intID, ok := staffExtToInt[sid]
		if !ok {
			continue
		}
		animeIDsCol = append(animeIDsCol, t.internalID)
		staffIDsCol = append(staffIDsCol, intID)
		rolesCol = append(rolesCol, pgTextArrayLiteral(v.roles))
	}

	// Re-check the safety floor after resolution: if too many staff rows
	// failed to resolve, the replacement set could end up smaller than DB.
	if len(animeIDsCol) <= t.dbCount {
		log.Warn("recover staff: replacement set shrank during resolve, skipping",
			"anilist_id", t.anilistID,
			"db_count", t.dbCount,
			"resolved", len(animeIDsCol),
			"fetched", len(edges))
		return staffOutcomeUnchanged, 0, nil
	}

	tx, err := h.PG.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`DELETE FROM anime_staff WHERE anime_id = $1`, t.internalID); err != nil {
		return 0, 0, fmt.Errorf("delete anime_staff: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO anime_staff (anime_id, staff_id, role)
		SELECT a, s, r::text[]
		FROM unnest($1::int[], $2::int[], $3::text[]) AS u(a, s, r)
		ON CONFLICT (anime_id, staff_id) DO UPDATE SET role = EXCLUDED.role`,
		animeIDsCol, staffIDsCol, rolesCol); err != nil {
		return 0, 0, fmt.Errorf("insert anime_staff: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit: %w", err)
	}

	added := len(animeIDsCol) - t.dbCount
	if added < 0 {
		added = 0
	}
	return staffOutcomeReplaced, added, nil
}

// pgTextArrayLiteral renders a Go []string as a Postgres text[] literal.
// We serialize via this format (rather than passing the slice directly)
// because the bulk-insert uses unnest($3::text[]) of the *literal*, then
// casts each element to text[]. This matches the pipeline's pattern for
// anime_staff (see pipeline.go ~L1543), keeping us consistent.
func pgTextArrayLiteral(items []string) string {
	if len(items) == 0 {
		return "{}"
	}
	parts := make([]string, len(items))
	for i, s := range items {
		// Postgres text[] literal: wrap each in double quotes, escape \ and ".
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		parts[i] = `"` + s + `"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// -----------------------------------------------------------------------------
// AniList staff pagination
// -----------------------------------------------------------------------------

// buildStaffPageQuery emits a GraphQL document with the id/page/perPage
// inlined as literals. graphQLRequest only carries Query (no variables),
// so inlining keeps the AniList client signature unchanged.
func buildStaffPageQuery(anilistID int32, page int) string {
	return fmt.Sprintf(`{
  Media(id: %d) {
    id
    staff(page: %d, perPage: %d) {
      pageInfo { hasNextPage }
      edges {
        role
        node {
          id
          name { full native }
          image { large medium }
        }
      }
    }
  }
}`, anilistID, page, staffPerPage)
}

// fetchAllStaffPages walks AniList staff pages for a single anime until
// hasNextPage is false or maxStaffPages is hit. Returns:
//   - all edges across all pages
//   - notFound=true if AniList responded with a Not Found / private error
//     for the Media id (anime was deleted) — caller should leave DB alone
//   - error for transient failures (network, GraphQL non-Not-Found, etc.)
func (c *graphQLClient) fetchAllStaffPages(ctx context.Context, anilistID int32) ([]fetchedStaffEdge, bool, error) {
	var all []fetchedStaffEdge

	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.MaxDelay = 30 * time.Second
	cfg.Jitter = false

	for page := 1; page <= maxStaffPages; page++ {
		query := buildStaffPageQuery(anilistID, page)

		var (
			notFound    bool
			hasNextPage bool
			pageEdges   []fetchedStaffEdge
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
			for _, e := range env.Errors {
				lower := strings.ToLower(e.Message)
				switch {
				case strings.Contains(lower, "not found") || strings.Contains(lower, "private"):
					notFound = true
				case strings.Contains(lower, "complexity"):
					return retry.Permanent(fmt.Errorf("complexity: %s", e.Message))
				default:
					return fmt.Errorf("graphql: %s", e.Message)
				}
			}
			if notFound {
				return nil
			}
			if env.Data == nil {
				return retry.Permanent(fmt.Errorf("nil data with no actionable errors"))
			}
			raw, ok := env.Data["Media"]
			if !ok || len(raw) == 0 || string(raw) == "null" {
				notFound = true
				return nil
			}
			var media struct {
				ID    int32 `json:"id"`
				Staff struct {
					PageInfo struct {
						HasNextPage bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Edges []struct {
						Role string `json:"role"`
						Node struct {
							ID   int32 `json:"id"`
							Name struct {
								Full   string `json:"full"`
								Native string `json:"native"`
							} `json:"name"`
							Image struct {
								Large  string `json:"large"`
								Medium string `json:"medium"`
							} `json:"image"`
						} `json:"node"`
					} `json:"edges"`
				} `json:"staff"`
			}
			if err := json.Unmarshal(raw, &media); err != nil {
				return retry.Permanent(fmt.Errorf("decode media: %w", err))
			}
			hasNextPage = media.Staff.PageInfo.HasNextPage
			for _, e := range media.Staff.Edges {
				if e.Node.ID == 0 {
					continue
				}
				pageEdges = append(pageEdges, fetchedStaffEdge{
					anilistStaffID: e.Node.ID,
					nameEn:         e.Node.Name.Full,
					nameJa:         e.Node.Name.Native,
					imageLarge:     e.Node.Image.Large,
					imageMedium:    e.Node.Image.Medium,
					role:           e.Role,
				})
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		if notFound {
			return nil, true, nil
		}
		all = append(all, pageEdges...)
		if !hasNextPage {
			return all, false, nil
		}
	}
	return all, false, fmt.Errorf("staff pagination exceeded maxStaffPages=%d for anilist_id=%d", maxStaffPages, anilistID)
}
