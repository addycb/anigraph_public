package pipeline

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	pb "anigraph/backend/gen/anigraph/v1"
	"anigraph/backend/internal/api/admin/adminenrichment"
	"anigraph/backend/internal/api/admin/admingraph"
	"anigraph/backend/internal/api/admin/shared"
	adminSync "anigraph/backend/internal/api/admin/sync"
	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/enrichment"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/textembed"
)

var logger = logging.Component("admin_pipeline")

// Handler holds dependencies for pipeline endpoints.
type Handler struct {
	*shared.Deps

	// Sub-handlers called during pipeline execution.
	Graph           *admingraph.Handler
	Sync            *adminSync.Handler
	AdminEnrichment *adminenrichment.Handler
}

// NewHandler creates a pipeline Handler.
func NewHandler(deps *shared.Deps, graph *admingraph.Handler, syncH *adminSync.Handler, enrich *adminenrichment.Handler) *Handler {
	return &Handler{
		Deps:            deps,
		Graph:           graph,
		Sync:            syncH,
		AdminEnrichment: enrich,
	}
}

var (
	pipelineRunning bool
	pipelineMu      sync.Mutex
)

// StepPriority defines how critical a pipeline step is.
type StepPriority string

const (
	PriorityCritical  StepPriority = "critical"
	PriorityImportant StepPriority = "important"
	PriorityOptional  StepPriority = "optional"
)

// StepResult holds the result of a single pipeline step.
type StepResult struct {
	Status     string         `json:"status"` // pending, success, failed, skipped
	Priority   StepPriority   `json:"priority"`
	DurationMs int64          `json:"durationMs,omitempty"`
	Error      string         `json:"error,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

func newStep(p StepPriority) *StepResult {
	return &StepResult{Status: "pending", Priority: p}
}

func newPipelineLogger(ctx context.Context, trigger string) (*slog.Logger, string) {
	runID := logging.NewRunID()
	attrs := []any{
		"job", "incremental_update_pipeline",
		"run_id", runID,
		"trigger", trigger,
	}
	if requestID := logging.RequestID(ctx); requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	return logger.With(attrs...), runID
}

// IncrementalUpdate runs the full incremental update pipeline.
func (h *Handler) IncrementalUpdate(w http.ResponseWriter, r *http.Request) {
	pipelineMu.Lock()
	if pipelineRunning {
		pipelineMu.Unlock()
		httputil.JSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "Incremental update already in progress.",
		})
		return
	}
	pipelineRunning = true
	pipelineMu.Unlock()

	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "full"
	}
	graphConcurrency := httputil.QueryInt(r, "graphConcurrency", 16)
	jobLogger, runID := newPipelineLogger(r.Context(), "admin_request")

	jobLogger.Info("started", "mode", mode, "graph_concurrency", graphConcurrency)

	// Run pipeline in background.
	go func() {
		runStartedAt := time.Now()
		defer func() {
			pipelineMu.Lock()
			pipelineRunning = false
			pipelineMu.Unlock()
		}()

		results := h.runPipelineWithLogger(jobLogger, mode, graphConcurrency)
		summaryAttrs := pipelineSummaryAttrs(results)
		jobLogger.Info("completed", append([]any{
			"mode", mode,
			"duration_ms", time.Since(runStartedAt).Milliseconds(),
		}, summaryAttrs...)...)
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":   true,
		"message":   fmt.Sprintf("Incremental update pipeline started (mode: %s). Monitor server logs.", mode),
		"mode":      mode,
		"runId":     runID,
		"startedAt": time.Now().Format(time.RFC3339),
	})
}

// RecomputeRecommendations runs only the recommendation compute + Postgres
// import, reusing the tag CSVs already present in the pipeline data dir. It is
// the surgical path for when the recommendation logic or tag inputs changed but
// the rest of the catalog has not — it skips the Neo4j export, ingest,
// enrichment, and graph-recompute steps that a full incremental-update runs.
//
// It shares the pipelineRunning guard with IncrementalUpdate so the two can
// never run concurrently (both rewrite recommendations.csv and the
// anime_recommendation table).
//
// Query params:
//
//	dataDir     — directory holding the tag CSVs, and where recommendations.csv
//	              is written and re-read for import (default /app/data/neo4j_import).
//	incremental — "true" to only process new anime from media_delta.csv against
//	              the existing recommendations.bin; default is a full recompute.
func (h *Handler) RecomputeRecommendations(w http.ResponseWriter, r *http.Request) {
	pipelineMu.Lock()
	if pipelineRunning {
		pipelineMu.Unlock()
		httputil.JSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "A pipeline or recommendation run is already in progress.",
		})
		return
	}
	pipelineRunning = true
	pipelineMu.Unlock()

	dataDir := r.URL.Query().Get("dataDir")
	if dataDir == "" {
		dataDir = "/app/data/neo4j_import"
	}
	incremental := r.URL.Query().Get("incremental") == "true"
	jobLogger, runID := newPipelineLogger(r.Context(), "admin_request")
	jobLogger.Info("recompute recommendations started", "data_dir", dataDir, "incremental", incremental)

	// Run in the background: the compute plus the per-source import of millions
	// of rows takes minutes. Use a detached context so the job outlives the
	// HTTP response, mirroring runPipelineWithLogger.
	go func() {
		runStartedAt := time.Now()
		defer func() {
			pipelineMu.Lock()
			pipelineRunning = false
			pipelineMu.Unlock()
		}()

		ctx := context.Background()

		if err := h.RecommendationsSvc.RunComputeRecommendations(ctx, dataDir, "", incremental, 0, func(line string) {
			jobLogger.Info("recommendations progress", "line", line)
		}); err != nil {
			jobLogger.Error("recommendation compute failed", "error", err)
			return
		}

		recsFile := filepath.Join(dataDir, "recommendations.csv")
		if _, err := os.Stat(recsFile); err != nil {
			jobLogger.Error("recommendations.csv missing after compute", "path", recsFile, "error", err)
			return
		}

		if err := h.syncRecommendationsToPostgres(ctx, recsFile); err != nil {
			jobLogger.Error("recommendation import to postgres failed", "error", err)
			return
		}

		jobLogger.Info("recompute recommendations completed",
			"duration_ms", time.Since(runStartedAt).Milliseconds())
	}()

	httputil.JSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"message":     "Recommendation recompute started (compute + Postgres import). Monitor server logs.",
		"dataDir":     dataDir,
		"incremental": incremental,
		"runId":       runID,
		"startedAt":   time.Now().Format(time.RFC3339),
	})
}

// pipelineStep defines a single step in the pipeline DAG.
type pipelineStep struct {
	name     string
	deps     []string
	priority StepPriority
	run      func(ctx context.Context) error
}

// pipelineState holds shared data between pipeline steps.
// Writers hold the mutex; readers are safe because deps guarantee ordering.
type pipelineState struct {
	mu               sync.Mutex
	maxID            int32
	lastUpdatedAt    int64
	newAnilistIDs    []int32
	changedStaffIDs  []int32
	outputDir        string
	graphConcurrency int
}

// executePipelineDAG runs pipeline steps concurrently, respecting dependency edges.
// If a critical step fails, remaining steps are cancelled.
func (h *Handler) executePipelineDAG(ctx context.Context, jobLogger *slog.Logger, steps []pipelineStep, results map[string]*StepResult) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Create a done channel per step, closed when the step finishes (success or failure).
	done := make(map[string]chan struct{}, len(steps))
	for _, s := range steps {
		done[s.name] = make(chan struct{})
	}

	var wg sync.WaitGroup
	for _, s := range steps {
		wg.Add(1)
		go func(step pipelineStep) {
			defer wg.Done()
			defer close(done[step.name])

			// Wait for all dependencies.
			for _, dep := range step.deps {
				select {
				case <-done[dep]:
					// Check if the dep failed critically — if so, skip this step.
					depResult := results[dep]
					if depResult.Status == "failed" && depResult.Priority == PriorityCritical {
						results[step.name].Status = "skipped"
						results[step.name].Error = fmt.Sprintf("dependency %q failed", dep)
						return
					}
					if depResult.Status == "skipped" {
						// If dep was skipped due to a critical failure upstream, propagate.
						if strings.Contains(depResult.Error, "failed") || strings.Contains(depResult.Error, "cancelled") {
							results[step.name].Status = "skipped"
							results[step.name].Error = fmt.Sprintf("dependency %q was skipped", dep)
							return
						}
					}
				case <-ctx.Done():
					results[step.name].Status = "skipped"
					results[step.name].Error = "cancelled"
					return
				}
			}

			// Check if context was cancelled while waiting.
			if ctx.Err() != nil {
				results[step.name].Status = "skipped"
				results[step.name].Error = "cancelled"
				return
			}

			// Run the step.
			stepResult := results[step.name]
			stepStart := time.Now()
			stepLogger := jobLogger.With("step", step.name)
			stepLogger.Info("step started")
			err := step.run(ctx)
			stepResult.DurationMs = time.Since(stepStart).Milliseconds()

			if err != nil {
				stepResult.Status = "failed"
				stepResult.Error = err.Error()
				stepLogger.Error("step failed", "duration_ms", stepResult.DurationMs, "error", err)
				if step.priority == PriorityCritical {
					cancel() // Propagate cancellation for critical failures.
				}
				return
			}

			stepResult.Status = "success"
			stepLogger.Info("step completed", "duration_ms", stepResult.DurationMs)
		}(s)
	}

	wg.Wait()
}

func (h *Handler) runPipelineWithLogger(jobLogger *slog.Logger, mode string, graphConcurrency int) map[string]any {
	ctx := context.Background()
	start := time.Now()

	results := map[string]*StepResult{
		"neo4j":             newStep(PriorityCritical),
		"postgres":          newStep(PriorityCritical),
		"getMaxId":          newStep(PriorityCritical),
		"runScraper":        newStep(PriorityCritical),
		"preprocessCsv":     newStep(PriorityImportant),
		"ingestNeo4j":       newStep(PriorityCritical),
		"syncPostgres":      newStep(PriorityImportant),
		"studioImages":      newStep(PriorityOptional),
		"malIds":            newStep(PriorityOptional),
		"wikidataEnrich":    newStep(PriorityOptional),
		"franchises":        newStep(PriorityImportant),
		"adrRemoval":        newStep(PriorityOptional),
		"recommendations":   newStep(PriorityImportant),
		"recsSync":          newStep(PriorityImportant),
		"graphRecompute":    newStep(PriorityImportant),
		"precomputeCounts":  newStep(PriorityOptional),
		"elasticsearchSync": newStep(PriorityImportant),
		"textEmbedIndexES":  newStep(PriorityOptional),
	}

	state := &pipelineState{
		outputDir:        "/app/data/neo4j_import",
		graphConcurrency: graphConcurrency,
	}
	_ = os.MkdirAll(state.outputDir, 0o755)

	// --- NEO4J LIFECYCLE (setup, outside DAG) ---
	if err := h.EnsureNeo4j(ctx); err != nil {
		jobLogger.Error("neo4j startup failed", "error", err)
		results["neo4j"].Status = "failed"
		results["neo4j"].Error = err.Error()
		return convertResults(results, start)
	}

	// Build the step DAG.
	noop := func(ctx context.Context) error { return nil }

	steps := []pipelineStep{
		// --- Infrastructure checks (no deps, run first) ---
		{name: "neo4j", priority: PriorityCritical, run: func(ctx context.Context) error {
			if h.Neo4j == nil {
				return fmt.Errorf("Neo4j driver not initialized")
			}
			return h.Neo4j.VerifyConnectivity(ctx)
		}},
		{name: "postgres", priority: PriorityCritical, run: func(ctx context.Context) error {
			return h.PG.Ping(ctx)
		}},

		// --- Sequential scrape chain: getMaxId -> runScraper -> preprocessCsv ---
		{name: "getMaxId", deps: []string{"neo4j", "postgres"}, priority: PriorityCritical, run: func(ctx context.Context) error {
			session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
			defer func() { _ = session.Close(ctx) }()
			result, err := session.Run(ctx, "MATCH (a:Anime) RETURN MAX(a.anilistId) as maxId", nil)
			if err != nil {
				return err
			}
			if result.Next(ctx) {
				record := result.Record()
				if v, ok := record.Get("maxId"); ok {
					state.mu.Lock()
					state.maxID = int32(shared.NeoInt(v))
					state.mu.Unlock()
				}
			}
			jobLogger.Info("loaded max anilist_id", "anilist_id", state.maxID)

			// Query last known AniList updatedAt for the update scrape pass.
			var lastUpdated int64
			_ = h.PG.QueryRow(ctx, `SELECT COALESCE(MAX(anilist_updated_at), 0) FROM anime`).Scan(&lastUpdated)
			state.mu.Lock()
			state.lastUpdatedAt = lastUpdated
			state.mu.Unlock()
			jobLogger.Info("loaded last anilist_updated_at", "timestamp", lastUpdated)
			return nil
		}},
		{name: "runScraper", deps: []string{"getMaxId"}, priority: PriorityCritical, run: func(ctx context.Context) error {
			return h.ScraperSvc.RunScrapeIncremental(ctx, state.maxID, state.lastUpdatedAt, state.outputDir, func(line string) {
				jobLogger.Info("scraper progress", "line", line)
			})
		}},
		{name: "preprocessCsv", deps: []string{"runScraper"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			return h.PreprocessorSvc.RunPreprocessData(ctx, state.outputDir, func(line string) {
				jobLogger.Info("preprocess progress", "line", line)
			})
		}},

		// --- After preprocessCsv: 3 parallel branches ---
		{name: "ingestNeo4j", deps: []string{"preprocessCsv"}, priority: PriorityCritical, run: func(ctx context.Context) error {
			session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
			defer func() { _ = session.Close(ctx) }()

			_, err := session.Run(ctx, `CALL apoc.periodic.iterate(
				"LOAD CSV WITH HEADERS FROM 'file:///media_delta.csv' AS row RETURN row",
				"MERGE (a:Anime {anilistId: toInteger(row.id)})
				 SET a += {title: row.title_romaji, title_english: row.title_english,
					title_romaji: row.title_romaji, coverImage: row.coverImage_extraLarge,
					format: row.format, type: row.type,
					seasonYear: toInteger(row.seasonYear), season: row.season,
					averageScore: toFloat(row.averageScore), popularity: toInteger(row.popularity)}",
				{batchSize: 5000, parallel: false})`, nil)
			if err != nil {
				return fmt.Errorf("anime ingest: %w", err)
			}

			_, err = session.Run(ctx, `CALL apoc.periodic.iterate(
				"LOAD CSV WITH HEADERS FROM 'file:///staff_delta.csv' AS row RETURN row",
				"MERGE (s:Staff {staff_id: toInteger(row.id)})
				 SET s += {name_en: row.name_full, name_ja: row.name_native, image: row.image_large}",
				{batchSize: 5000, parallel: false})`, nil)
			if err != nil {
				return fmt.Errorf("staff ingest: %w", err)
			}

			_, err = session.Run(ctx, `CALL apoc.periodic.iterate(
				"LOAD CSV WITH HEADERS FROM 'file:///media_staff_edges_delta.csv' AS row RETURN row",
				"MATCH (a:Anime {anilistId: toInteger(row.mediaId)})
				 MATCH (s:Staff {staff_id: toInteger(row.staffId)})
				 MERGE (s)-[r:WORKED_ON]->(a) SET r.role = row.role",
				{batchSize: 5000, parallel: false})`, nil)
			if err != nil {
				return fmt.Errorf("edges ingest: %w", err)
			}
			return nil
		}},
		{name: "syncPostgres", deps: []string{"preprocessCsv"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			newIDs, staffIDs, err := h.syncCSVToPostgres(ctx, jobLogger, state.outputDir, state.maxID)
			if err != nil {
				return err
			}
			state.mu.Lock()
			state.newAnilistIDs = newIDs
			state.changedStaffIDs = staffIDs
			state.mu.Unlock()
			jobLogger.Info("synced PostgreSQL incremental state", "anime_count", len(newIDs), "staff_count", len(staffIDs))
			return nil
		}},
		{name: "recommendations", deps: []string{"preprocessCsv"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			return h.RecommendationsSvc.RunComputeRecommendations(ctx, state.outputDir, "", state.maxID > 0, 0, func(line string) {
				jobLogger.Info("recommendations progress", "line", line)
			})
		}},

		// --- After ingestNeo4j ---
		{name: "adrRemoval", deps: []string{"ingestNeo4j"}, priority: PriorityOptional, run: func(ctx context.Context) error {
			session := h.Neo4j.NewSession(ctx, shared.NeoSessionConfig())
			defer func() { _ = session.Close(ctx) }()
			if _, err := session.Run(ctx, `
				MATCH (s:Staff)-[r:WORKED_ON]->(a:Anime)
				WHERE r.role CONTAINS 'ADR' OR r.role CONTAINS 'Adr'
				DELETE r`, nil); err != nil {
				return fmt.Errorf("ADR edge removal: %w", err)
			}
			if _, err := session.Run(ctx, `
				MATCH (s:Staff) WHERE NOT (s)-[:WORKED_ON]->() DELETE s`, nil); err != nil {
				return fmt.Errorf("orphan staff removal: %w", err)
			}
			return nil
		}},

		// --- After syncPostgres: 6 parallel enrichment steps ---
		{name: "malIds", deps: []string{"syncPostgres"}, priority: PriorityOptional, run: func(ctx context.Context) error {
			armData, err := shared.FetchARMData()
			if err != nil {
				return err
			}
			var anilistArr, malArr []int32
			for _, id := range state.newAnilistIDs {
				if malID, ok := armData[id]; ok {
					anilistArr = append(anilistArr, id)
					malArr = append(malArr, malID)
				}
			}
			if len(anilistArr) > 0 {
				_, _ = h.PG.Exec(ctx,
					`UPDATE anime SET mal_id = data.mal_id
					 FROM (SELECT unnest($1::int[]) AS anilist_id, unnest($2::int[]) AS mal_id) AS data
					 WHERE anime.anilist_id = data.anilist_id AND anime.mal_id IS NULL`,
					anilistArr, malArr)
				jobLogger.Info("populated MAL IDs", "anime_count", len(anilistArr))
			}
			return nil
		}},
		{name: "wikidataEnrich", deps: []string{"syncPostgres"}, priority: PriorityOptional, run: func(ctx context.Context) error {
			// TODO: enable once enrichment service is deployed and tested
			enableWikidata := false
			if !enableWikidata {
				jobLogger.Info("wikidata enrichment disabled; run endpoint manually")
				return nil
			}

			if len(state.newAnilistIDs) == 0 {
				jobLogger.Info("wikidata enrichment skipped; no new anime")
				return nil
			}
			jobLogger.Info("starting wikidata enrichment for new anime", "anime_count", len(state.newAnilistIDs))

			rows, err := h.PG.Query(ctx, `
				SELECT anilist_id,
					COALESCE(mal_id::text, '') AS mal_id,
					COALESCE(title_english, '') AS title_english,
					COALESCE(title_romaji, '') AS title_romaji,
					COALESCE(season_year::text, '') AS season_year,
					COALESCE(type, '') AS type,
					COALESCE(format, '') AS format
				FROM anime
				WHERE anilist_id = ANY($1)
				  AND wikidata_qid IS NULL`, state.newAnilistIDs)
			if err != nil {
				return fmt.Errorf("query anime: %w", err)
			}
			defer rows.Close()

			var entries []*pb.AnimeWikidataInput
			for rows.Next() {
				var anilistID int32
				var malID, titleEng, titleRom, seasonYear, typ, format string
				if err := rows.Scan(&anilistID, &malID, &titleEng, &titleRom, &seasonYear, &typ, &format); err != nil {
					continue
				}
				mid, _ := strconv.ParseInt(malID, 10, 32)
				sy, _ := strconv.ParseInt(seasonYear, 10, 32)
				entries = append(entries, &pb.AnimeWikidataInput{
					AnilistId:    anilistID,
					MalId:        int32(mid),
					TitleEnglish: titleEng,
					TitleRomaji:  titleRom,
					SeasonYear:   int32(sy),
					Type:         typ,
					Format:       format,
				})
			}

			if len(entries) == 0 {
				jobLogger.Info("wikidata enrichment skipped; all new anime already have QIDs")
				return nil
			}

			directEntries := make([]enrichment.WikidataEntry, len(entries))
			for i, e := range entries {
				directEntries[i] = enrichment.WikidataEntry{
					AnilistID:    e.AnilistId,
					MalID:        e.MalId,
					TitleEnglish: e.TitleEnglish,
					TitleRomaji:  e.TitleRomaji,
					SeasonYear:   e.SeasonYear,
					Type:         e.Type,
					Format:       e.Format,
				}
			}

			var resolved []shared.WikidataResult
			if err := h.EnrichmentSvc.RunEnrichWikidata(ctx, directEntries, func(r enrichment.WikidataResultDirect) {
				resolved = append(resolved, shared.WikidataResult{
					AnilistID:           r.AnilistID,
					WikidataQID:         r.WikidataQID,
					Method:              r.Method,
					WikipediaEn:         r.WikipediaEn,
					WikipediaJa:         r.WikipediaJa,
					LivechartID:         r.LivechartID,
					NotifyID:            r.NotifyID,
					TvdbID:              r.TvdbID,
					TmdbMovieID:         r.TmdbMovieID,
					TmdbTvID:            r.TmdbTvID,
					TvmazeID:            r.TvmazeID,
					MywaifulistID:       r.MywaifulistID,
					UnconsentingMediaID: r.UnconsentingMediaID,
					MalID:               r.MalID,
				})
			}); err != nil {
				return fmt.Errorf("enrich wikidata: %w", err)
			}

			if len(resolved) > 0 {
				h.AdminEnrichment.ApplyWikidataResults(ctx, jobLogger.With("step", "wikidata"), resolved, false)
			}
			jobLogger.Info("wikidata enrichment complete", "updated_count", len(resolved), "anime_count", len(entries))
			return nil
		}},
		{name: "franchises", deps: []string{"syncPostgres"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			jobLogger.Info("updating franchises for new anime")

			// Pass 1: assign to existing franchises.
			for _, id := range state.newAnilistIDs {
				var franchiseID *int32
				_ = h.PG.QueryRow(ctx, `
					SELECT DISTINCT a2.franchise_id
					FROM anime a1
					JOIN anime_relation ar ON ar.anime_id = a1.id OR ar.related_anime_id = a1.id
					JOIN anime a2 ON a2.id = CASE WHEN ar.anime_id = a1.id THEN ar.related_anime_id ELSE ar.anime_id END
					WHERE a1.anilist_id = $1 AND a2.franchise_id IS NOT NULL
					AND ar.relation_type NOT IN ('CHARACTER', 'OTHER')
					LIMIT 1`, id).Scan(&franchiseID)

				if franchiseID != nil {
					_, _ = h.PG.Exec(ctx, "UPDATE anime SET franchise_id = $1 WHERE anilist_id = $2 AND franchise_id IS NULL",
						*franchiseID, id)
				}
			}

			// Pass 2: create new franchises for unfranchised groups.
			// Find new anime that still have no franchise after pass 1.
			var unfranchised []int32
			for _, id := range state.newAnilistIDs {
				var hasFranchise bool
				err := h.PG.QueryRow(ctx, "SELECT franchise_id IS NOT NULL FROM anime WHERE anilist_id = $1", id).Scan(&hasFranchise)
				if err == nil && !hasFranchise {
					unfranchised = append(unfranchised, id)
				}
			}

			if len(unfranchised) > 0 {
				// Query all relations involving unfranchised anime.
				rows, err := h.PG.Query(ctx, `
					SELECT a1.anilist_id, a2.anilist_id
					FROM anime a1
					JOIN anime_relation ar ON ar.anime_id = a1.id OR ar.related_anime_id = a1.id
					JOIN anime a2 ON a2.id = CASE WHEN ar.anime_id = a1.id THEN ar.related_anime_id ELSE ar.anime_id END
					WHERE a1.anilist_id = ANY($1)
					AND a2.franchise_id IS NULL
					AND ar.relation_type NOT IN ('CHARACTER', 'OTHER')`, unfranchised)
				if err == nil {
					defer rows.Close()

					// Union-Find to group connected anime.
					parent := map[int32]int32{}
					var find func(int32) int32
					find = func(x int32) int32 {
						if _, ok := parent[x]; !ok {
							parent[x] = x
						}
						if parent[x] != x {
							parent[x] = find(parent[x])
						}
						return parent[x]
					}
					union := func(x, y int32) {
						rx, ry := find(x), find(y)
						if rx != ry {
							parent[rx] = ry
						}
					}

					for rows.Next() {
						var a, b int32
						if err := rows.Scan(&a, &b); err == nil {
							union(a, b)
						}
					}
					rows.Close()

					// Build groups from union-find.
					groups := map[int32][]int32{}
					for id := range parent {
						root := find(id)
						groups[root] = append(groups[root], id)
					}

					created := 0
					for _, members := range groups {
						if len(members) < 2 {
							continue
						}

						// Get titles for franchise naming.
						titleRows, err := h.PG.Query(ctx, `
							SELECT COALESCE(title_english, title_romaji, title, '')
							FROM anime WHERE anilist_id = ANY($1)`, members)
						if err != nil {
							continue
						}
						var titles []string
						for titleRows.Next() {
							var t string
							if err := titleRows.Scan(&t); err == nil && t != "" {
								titles = append(titles, t)
							}
						}
						titleRows.Close()

						if len(titles) == 0 {
							continue
						}

						// Use the shortest title as the franchise name (simple heuristic).
						name := titles[0]
						for _, t := range titles[1:] {
							if len(t) < len(name) {
								name = t
							}
						}

						var franchiseID int32
						err = h.PG.QueryRow(ctx, `
							INSERT INTO franchise (title) VALUES ($1)
							ON CONFLICT (title) DO UPDATE SET title = EXCLUDED.title
							RETURNING id`, name).Scan(&franchiseID)
						if err != nil {
							jobLogger.Warn("franchise insert failed", "title", name, "error", err)
							continue
						}

						_, _ = h.PG.Exec(ctx,
							"UPDATE anime SET franchise_id = $1 WHERE anilist_id = ANY($2) AND franchise_id IS NULL",
							franchiseID, members)
						created++
					}

					if created > 0 {
						jobLogger.Info("created new franchises", "count", created)
					}
				}
			}

			return nil
		}},
		{name: "studioImages", deps: []string{"syncPostgres"}, priority: PriorityOptional, run: func(ctx context.Context) error {
			jobLogger.Info("skipping studio images; run manually if needed")
			return nil
		}},
		{name: "precomputeCounts", deps: []string{"syncPostgres"}, priority: PriorityOptional, run: func(ctx context.Context) error {
			for _, q := range []struct{ array, table string }{
				{"studio_names", "studio"}, {"genre_names", "genre"}, {"tag_names", "tag"},
			} {
				_, _ = h.PG.Exec(ctx, fmt.Sprintf(`
					WITH counts AS (
						SELECT unnest(%s) as name, count(*) as cnt FROM anime WHERE %s IS NOT NULL GROUP BY 1
					) UPDATE %s s SET anime_count = counts.cnt FROM counts WHERE s.name = counts.name`,
					q.array, q.array, q.table))
			}
			return nil
		}},
		// globalRankings removed — column does not exist and is unused.

		// --- After recommendations ---
		{name: "recsSync", deps: []string{"recommendations"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			recsFile := filepath.Join(state.outputDir, "recommendations.csv")
			if _, err := os.Stat(recsFile); os.IsNotExist(err) {
				return nil
			}
			return h.syncRecommendationsToPostgres(ctx, recsFile)
		}},

		// --- After adrRemoval + all syncPostgres dependents + recsSync ---
		{name: "graphRecompute", deps: []string{"adrRemoval", "syncPostgres", "malIds", "wikidataEnrich", "franchises", "studioImages", "precomputeCounts", "recsSync"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			if len(state.changedStaffIDs) == 0 && len(state.newAnilistIDs) == 0 {
				return nil
			}

			var graphAnimeIDs []int32
			if len(state.changedStaffIDs) > 0 {
				rows, err := h.PG.Query(ctx, `
					SELECT DISTINCT a.anilist_id FROM anime a
					JOIN anime_staff ast ON a.id = ast.anime_id
					JOIN staff s ON s.id = ast.staff_id
					WHERE s.staff_id = ANY($1)`, state.changedStaffIDs)
				if err == nil {
					for rows.Next() {
						var id int32
						_ = rows.Scan(&id)
						graphAnimeIDs = append(graphAnimeIDs, id)
					}
					rows.Close()
				}
			}
			graphAnimeIDs = append(graphAnimeIDs, state.newAnilistIDs...)

			if len(graphAnimeIDs) > 0 {
				computed, errors := h.Graph.ComputeGraphsBatch(ctx, jobLogger.With("step", "graphRecompute"), graphAnimeIDs, state.graphConcurrency)
				jobLogger.Info("graph recompute complete", "anime_count", computed, "error_count", errors)
			}
			return nil
		}},

		// --- Final step: after everything ---
		{name: "elasticsearchSync", deps: []string{"graphRecompute"}, priority: PriorityImportant, run: func(ctx context.Context) error {
			_, err := h.Sync.SyncES(ctx, jobLogger.With("step", "elasticsearchSync"), true, state.newAnilistIDs, state.maxID == 0)
			return err
		}},
		// elasticsearchSync recreates the anime index, which drops the
		// text_embedding vectors; restore them from Postgres (source of
		// truth). PG→ES copy only — no OpenAI calls.
		{name: "textEmbedIndexES", deps: []string{"elasticsearchSync"}, priority: PriorityOptional, run: func(ctx context.Context) error {
			res, err := textembed.IndexToES(ctx, h.PG, h.ES, 0)
			if err != nil {
				return err
			}
			jobLogger.Info("text embedding vectors re-indexed", "step", "textEmbedIndexES", "ok", res.OK, "failed", res.Failed)
			return nil
		}},
	}

	// For data-only mode, replace scrape steps with lightweight alternatives.
	if mode == "data-only" {
		for i, s := range steps {
			switch s.name {
			case "getMaxId":
				steps[i].run = func(ctx context.Context) error {
					_ = h.PG.QueryRow(ctx, "SELECT COALESCE(MAX(anilist_id), 0) FROM anime").Scan(&state.maxID)
					jobLogger.Info("loaded max anilist_id from postgres", "anilist_id", state.maxID)
					return nil
				}
			case "runScraper":
				steps[i].run = noop
			}
		}
	}

	// Execute the DAG.
	h.executePipelineDAG(ctx, jobLogger, steps, results)

	// --- STOP NEO4J (teardown, outside DAG) ---
	if err := h.StopNeo4j(ctx); err != nil {
		jobLogger.Warn("neo4j container stop failed", "error", err)
	}

	return convertResults(results, start)
}

func convertResults(results map[string]*StepResult, start time.Time) map[string]any {
	out := map[string]any{}
	completed, failed, skipped := 0, 0, 0
	for name, step := range results {
		out[name] = step
		switch step.Status {
		case "success":
			completed++
		case "failed":
			failed++
		case "skipped":
			skipped++
		}
	}
	out["summary"] = map[string]any{
		"totalSteps": len(results),
		"completed":  completed,
		"failed":     failed,
		"skipped":    skipped,
		"durationMs": time.Since(start).Milliseconds(),
		"overallStatus": func() string {
			if failed > 0 {
				for _, s := range results {
					if s.Status == "failed" && s.Priority == PriorityCritical {
						return "failed"
					}
				}
				return "partial_success"
			}
			return "success"
		}(),
	}
	return out
}

func pipelineSummaryAttrs(results map[string]any) []any {
	summary, ok := results["summary"].(map[string]any)
	if !ok {
		return nil
	}

	attrs := make([]any, 0, 10)
	for _, key := range []string{"overallStatus", "totalSteps", "completed", "failed", "skipped", "durationMs"} {
		if value, ok := summary[key]; ok {
			switch key {
			case "overallStatus":
				attrs = append(attrs, "overall_status", value)
			case "totalSteps":
				attrs = append(attrs, "step_count", value)
			case "completed":
				attrs = append(attrs, "completed_count", value)
			case "failed":
				attrs = append(attrs, "failed_count", value)
			case "skipped":
				attrs = append(attrs, "skipped_count", value)
			case "durationMs":
				attrs = append(attrs, "pipeline_duration_ms", value)
			}
		}
	}
	return attrs
}

// syncCSVToPostgres reads delta CSVs and syncs them to PostgreSQL.
func (h *Handler) syncCSVToPostgres(ctx context.Context, jobLogger *slog.Logger, outputDir string, maxID int32) ([]int32, []int32, error) {
	var newAnilistIDs []int32
	var changedStaffIDs []int32

	// Read media_delta.csv.
	mediaFile := filepath.Join(outputDir, "media_delta.csv")
	if _, err := os.Stat(mediaFile); err == nil {
		f, err := os.Open(mediaFile)
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = f.Close() }()

		reader := csv.NewReader(f)
		header, _ := reader.Read()
		colIdx := make(map[string]int)
		for i, h := range header {
			colIdx[h] = i
		}

		// Collect all rows, then batch-upsert.
		type animeUpsertRow struct {
			anilistID                                         int32
			title, titleEnglish, titleRomaji, titleNative     string
			coverImage, coverImageLarge, coverImageExtraLarge string
			format, mediaType, season, description            string
			seasonYear, popularity, malId                     *int32
			averageScore                                      *float64
			isAdult                                           bool
			updatedAt                                         *int32
		}
		var upsertRows []animeUpsertRow

		for {
			record, err := reader.Read()
			if err != nil {
				break
			}

			getStr := func(col string) string {
				if i, ok := colIdx[col]; ok && i < len(record) {
					return record[i]
				}
				return ""
			}
			getInt := func(col string) *int32 {
				s := getStr(col)
				if s == "" {
					return nil
				}
				v, err := strconv.ParseInt(s, 10, 32)
				if err != nil {
					return nil
				}
				i := int32(v)
				return &i
			}
			getFloat := func(col string) *float64 {
				s := getStr(col)
				if s == "" {
					return nil
				}
				v, err := strconv.ParseFloat(s, 64)
				if err != nil {
					return nil
				}
				return &v
			}

			anilistID := getInt("id")
			if anilistID == nil {
				continue
			}
			newAnilistIDs = append(newAnilistIDs, *anilistID)

			coverImage := getStr("coverImage_extraLarge")
			if coverImage == "" {
				coverImage = getStr("coverImage_large")
			}

			upsertRows = append(upsertRows, animeUpsertRow{
				anilistID:            *anilistID,
				title:                getStr("title_romaji"),
				titleEnglish:         getStr("title_english"),
				titleRomaji:          getStr("title_romaji"),
				titleNative:          getStr("title_native"),
				coverImage:           coverImage,
				coverImageLarge:      getStr("coverImage_large"),
				coverImageExtraLarge: getStr("coverImage_extraLarge"),
				format:               getStr("format"),
				mediaType:            getStr("type"),
				seasonYear:           getInt("seasonYear"),
				season:               getStr("season"),
				averageScore:         getFloat("averageScore"),
				popularity:           getInt("popularity"),
				malId:                getInt("malId"),
				isAdult:              getStr("isAdult") == "true",
				description:          getStr("description"),
				updatedAt:            getInt("updatedAt"),
			})
		}

		// Batch upsert in chunks of 500.
		const animeBatchSize = 500
		for batchStart := 0; batchStart < len(upsertRows); batchStart += animeBatchSize {
			batchEnd := batchStart + animeBatchSize
			if batchEnd > len(upsertRows) {
				batchEnd = len(upsertRows)
			}
			batch := upsertRows[batchStart:batchEnd]

			pAnilistIDs := make([]int32, len(batch))
			pTitles := make([]string, len(batch))
			pTitleEnglish := make([]string, len(batch))
			pTitleRomaji := make([]string, len(batch))
			pTitleNative := make([]string, len(batch))
			pCoverImage := make([]string, len(batch))
			pCoverImageLarge := make([]string, len(batch))
			pCoverImageXL := make([]string, len(batch))
			pFormat := make([]string, len(batch))
			pType := make([]string, len(batch))
			pSeasonYear := make([]*int32, len(batch))
			pSeason := make([]string, len(batch))
			pAvgScore := make([]*float64, len(batch))
			pPopularity := make([]*int32, len(batch))
			pMalId := make([]*int32, len(batch))
			pIsAdult := make([]bool, len(batch))
			pDescription := make([]string, len(batch))
			pUpdatedAt := make([]*int32, len(batch))

			for i, r := range batch {
				pAnilistIDs[i] = r.anilistID
				pTitles[i] = r.title
				pTitleEnglish[i] = r.titleEnglish
				pTitleRomaji[i] = r.titleRomaji
				pTitleNative[i] = r.titleNative
				pCoverImage[i] = r.coverImage
				pCoverImageLarge[i] = r.coverImageLarge
				pCoverImageXL[i] = r.coverImageExtraLarge
				pFormat[i] = r.format
				pType[i] = r.mediaType
				pSeasonYear[i] = r.seasonYear
				pSeason[i] = r.season
				pAvgScore[i] = r.averageScore
				pPopularity[i] = r.popularity
				pMalId[i] = r.malId
				pIsAdult[i] = r.isAdult
				pDescription[i] = r.description
				pUpdatedAt[i] = r.updatedAt
			}

			if _, err := h.PG.Exec(ctx, `
				INSERT INTO anime (anilist_id, title, title_english, title_romaji, title_native,
					cover_image, cover_image_large, cover_image_extra_large,
					format, type, season_year, season, average_score, popularity, mal_id, is_adult,
					description, anilist_updated_at)
				SELECT * FROM unnest(
					$1::int[], $2::text[], $3::text[], $4::text[], $5::text[],
					$6::text[], $7::text[], $8::text[],
					$9::text[], $10::text[], $11::int[], $12::text[], $13::float8[], $14::int[], $15::int[], $16::bool[],
					$17::text[], $18::int[])
				ON CONFLICT (anilist_id) DO UPDATE SET
					title = EXCLUDED.title, title_english = EXCLUDED.title_english,
					title_romaji = EXCLUDED.title_romaji, title_native = EXCLUDED.title_native,
					cover_image = EXCLUDED.cover_image,
					cover_image_large = EXCLUDED.cover_image_large,
					cover_image_extra_large = EXCLUDED.cover_image_extra_large,
					format = EXCLUDED.format,
					type = EXCLUDED.type, season_year = EXCLUDED.season_year,
					season = EXCLUDED.season, average_score = EXCLUDED.average_score,
					popularity = EXCLUDED.popularity, mal_id = COALESCE(EXCLUDED.mal_id, anime.mal_id),
					is_adult = EXCLUDED.is_adult OR anime.is_adult,
					description = COALESCE(EXCLUDED.description, anime.description),
					anilist_updated_at = COALESCE(EXCLUDED.anilist_updated_at, anime.anilist_updated_at)`,
				pAnilistIDs, pTitles, pTitleEnglish, pTitleRomaji, pTitleNative,
				pCoverImage, pCoverImageLarge, pCoverImageXL,
				pFormat, pType, pSeasonYear, pSeason, pAvgScore, pPopularity, pMalId, pIsAdult,
				pDescription, pUpdatedAt); err != nil {
				jobLogger.Warn("syncPostgres anime batch upsert failed", "batch_start", batchStart, "batch_size", len(batch), "error", err)
				// Fall back to row-by-row for this batch so one bad row doesn't lose the rest.
				for _, r := range batch {
					if _, err := h.PG.Exec(ctx, `
						INSERT INTO anime (anilist_id, title, title_english, title_romaji, title_native,
							cover_image, cover_image_large, cover_image_extra_large,
							format, type, season_year, season, average_score, popularity, mal_id, is_adult,
							description, anilist_updated_at)
						VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
						ON CONFLICT (anilist_id) DO UPDATE SET
							title = EXCLUDED.title, title_english = EXCLUDED.title_english,
							title_romaji = EXCLUDED.title_romaji, title_native = EXCLUDED.title_native,
							cover_image = EXCLUDED.cover_image,
							cover_image_large = EXCLUDED.cover_image_large,
							cover_image_extra_large = EXCLUDED.cover_image_extra_large,
							format = EXCLUDED.format,
							type = EXCLUDED.type, season_year = EXCLUDED.season_year,
							season = EXCLUDED.season, average_score = EXCLUDED.average_score,
							popularity = EXCLUDED.popularity, mal_id = COALESCE(EXCLUDED.mal_id, anime.mal_id),
							is_adult = EXCLUDED.is_adult OR anime.is_adult,
							description = COALESCE(EXCLUDED.description, anime.description),
							anilist_updated_at = COALESCE(EXCLUDED.anilist_updated_at, anime.anilist_updated_at)`,
						r.anilistID, r.title, r.titleEnglish, r.titleRomaji,
						r.titleNative, r.coverImage, r.coverImageLarge, r.coverImageExtraLarge,
						r.format, r.mediaType,
						r.seasonYear, r.season, r.averageScore,
						r.popularity, r.malId, r.isAdult,
						r.description, r.updatedAt); err != nil {
						jobLogger.Warn("syncPostgres anime upsert failed", "anilist_id", r.anilistID, "error", err)
					}
				}
			}
		}
	}

	// Build anilist_id → internal id map for junction inserts.
	anilistToID := map[int32]int32{}
	if len(newAnilistIDs) > 0 {
		rows, err := h.PG.Query(ctx, `SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`, newAnilistIDs)
		if err == nil {
			for rows.Next() {
				var anilistID, id int32
				_ = rows.Scan(&anilistID, &id)
				anilistToID[anilistID] = id
			}
			rows.Close()
		}
	}
	changedAnimeIDs := make([]int32, 0, len(anilistToID))
	for _, internalID := range anilistToID {
		changedAnimeIDs = append(changedAnimeIDs, internalID)
	}

	// --- Sync genres ---
	genreNameToID := map[string]int32{}
	genresFile := filepath.Join(outputDir, "genres_delta.csv")
	if f, err := os.Open(genresFile); err == nil {
		reader := csv.NewReader(f)
		_, _ = reader.Read() // skip header
		var names []string
		for {
			record, err := reader.Read()
			if err != nil {
				break
			}
			if len(record) > 0 && record[0] != "" {
				names = append(names, record[0])
			}
		}
		_ = f.Close()

		if len(names) > 0 {
			// Bulk upsert genres and get IDs back.
			rows, err := h.PG.Query(ctx, `
				INSERT INTO genre (name) SELECT unnest($1::text[])
				ON CONFLICT (name) DO NOTHING`, names)
			if err == nil {
				rows.Close()
			}
			rows, err = h.PG.Query(ctx, `SELECT name, id FROM genre WHERE name = ANY($1)`, names)
			if err == nil {
				for rows.Next() {
					var name string
					var id int32
					_ = rows.Scan(&name, &id)
					genreNameToID[name] = id
				}
				rows.Close()
			}
			jobLogger.Info("syncPostgres genres synced", "genre_count", len(genreNameToID))
		}
	}

	// Sync anime_genre junctions.
	animeGenresFile := filepath.Join(outputDir, "anime_genres_delta.csv")
	{
		var animeIDs, genreIDs []int32
		if f, err := os.Open(animeGenresFile); err == nil {
			reader := csv.NewReader(f)
			_, _ = reader.Read() // skip header: anime_id, genre_name
			for {
				record, err := reader.Read()
				if err != nil {
					break
				}
				if len(record) < 2 {
					continue
				}
				anilistID, _ := strconv.ParseInt(record[0], 10, 32)
				internalID, ok := anilistToID[int32(anilistID)]
				if !ok {
					continue
				}
				genreID, ok := genreNameToID[record[1]]
				if !ok {
					continue
				}
				animeIDs = append(animeIDs, internalID)
				genreIDs = append(genreIDs, genreID)
			}
			_ = f.Close()
		}

		if err := h.replaceJunctionRows(ctx, "anime_genre", changedAnimeIDs, func(tx pgx.Tx) error {
			if len(animeIDs) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				INSERT INTO anime_genre (anime_id, genre_id)
				SELECT * FROM unnest($1::int[], $2::int[])
				ON CONFLICT DO NOTHING`, animeIDs, genreIDs)
			return err
		}); err != nil {
			jobLogger.Warn("syncPostgres anime_genre replace error", "error", err)
		} else {
			jobLogger.Info("syncPostgres anime-genre links synced", "link_count", len(animeIDs))
		}
	}

	// --- Sync tags ---
	tagNameToID := map[string]int32{}
	tagsFile := filepath.Join(outputDir, "tags_delta.csv")
	if f, err := os.Open(tagsFile); err == nil {
		reader := csv.NewReader(f)
		_, _ = reader.Read() // skip header: name, category
		var names, categories []string
		for {
			record, err := reader.Read()
			if err != nil {
				break
			}
			if len(record) > 0 && record[0] != "" {
				names = append(names, record[0])
				cat := ""
				if len(record) > 1 {
					cat = record[1]
				}
				categories = append(categories, cat)
			}
		}
		_ = f.Close()

		if len(names) > 0 {
			_, err := h.PG.Exec(ctx, `
				INSERT INTO tag (name, category)
				SELECT * FROM unnest($1::text[], $2::text[])
				ON CONFLICT (name) DO UPDATE SET category = COALESCE(EXCLUDED.category, tag.category)`,
				names, categories)
			if err != nil {
				jobLogger.Warn("syncPostgres tag upsert error", "error", err)
			}
			rows, err := h.PG.Query(ctx, `SELECT name, id FROM tag WHERE name = ANY($1)`, names)
			if err == nil {
				for rows.Next() {
					var name string
					var id int32
					_ = rows.Scan(&name, &id)
					tagNameToID[name] = id
				}
				rows.Close()
			}
			jobLogger.Info("syncPostgres tags synced", "tag_count", len(tagNameToID))
		}
	}

	// Sync anime_tag junctions.
	animeTagsFile := filepath.Join(outputDir, "anime_tags_delta.csv")
	{
		var animeIDs, tagIDs, ranks []int32
		if f, err := os.Open(animeTagsFile); err == nil {
			reader := csv.NewReader(f)
			_, _ = reader.Read() // skip header: anime_id, tag_name, rank
			for {
				record, err := reader.Read()
				if err != nil {
					break
				}
				if len(record) < 3 {
					continue
				}
				anilistID, _ := strconv.ParseInt(record[0], 10, 32)
				internalID, ok := anilistToID[int32(anilistID)]
				if !ok {
					continue
				}
				tagID, ok := tagNameToID[record[1]]
				if !ok {
					continue
				}
				rank, _ := strconv.ParseInt(record[2], 10, 32)
				animeIDs = append(animeIDs, internalID)
				tagIDs = append(tagIDs, tagID)
				ranks = append(ranks, int32(rank))
			}
			_ = f.Close()
		}

		// Dedupe by (anime_id, tag_id) — ON CONFLICT DO UPDATE fails if the
		// source contains the same conflict key twice (SQLSTATE 21000).
		if len(animeIDs) > 0 {
			type key struct{ a, t int32 }
			seen := make(map[key]struct{}, len(animeIDs))
			w := 0
			for r := range animeIDs {
				k := key{animeIDs[r], tagIDs[r]}
				if _, ok := seen[k]; ok {
					continue
				}
				seen[k] = struct{}{}
				animeIDs[w] = animeIDs[r]
				tagIDs[w] = tagIDs[r]
				ranks[w] = ranks[r]
				w++
			}
			animeIDs = animeIDs[:w]
			tagIDs = tagIDs[:w]
			ranks = ranks[:w]
		}

		if err := h.replaceJunctionRows(ctx, "anime_tag", changedAnimeIDs, func(tx pgx.Tx) error {
			if len(animeIDs) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				INSERT INTO anime_tag (anime_id, tag_id, rank)
				SELECT * FROM unnest($1::int[], $2::int[], $3::int[])
				ON CONFLICT (anime_id, tag_id) DO UPDATE SET rank = EXCLUDED.rank`,
				animeIDs, tagIDs, ranks)
			return err
		}); err != nil {
			jobLogger.Warn("syncPostgres anime_tag replace error", "error", err)
		} else {
			jobLogger.Info("syncPostgres anime-tag links synced", "link_count", len(animeIDs))
		}
	}

	// --- Sync studios ---
	studioALIDToID := map[int32]int32{} // anilist studio_id → internal id
	studiosFile := filepath.Join(outputDir, "studios_delta.csv")
	if f, err := os.Open(studiosFile); err == nil {
		reader := csv.NewReader(f)
		_, _ = reader.Read() // skip header: studio_id, name
		var studioNames []string
		var anilistStudioIDs []int32
		for {
			record, err := reader.Read()
			if err != nil {
				break
			}
			if len(record) < 2 {
				continue
			}
			sid, _ := strconv.ParseInt(record[0], 10, 32)
			anilistStudioIDs = append(anilistStudioIDs, int32(sid))
			studioNames = append(studioNames, record[1])
		}
		_ = f.Close()

		if len(studioNames) > 0 {
			// Upsert studios by name.
			_, err := h.PG.Exec(ctx, `
				INSERT INTO studio (name) SELECT unnest($1::text[])
				ON CONFLICT (name) DO NOTHING`, studioNames)
			if err != nil {
				jobLogger.Warn("syncPostgres studio upsert error", "error", err)
			}
			nameToID := map[string]int32{}
			rows, err := h.PG.Query(ctx, `SELECT name, id FROM studio WHERE name = ANY($1)`, studioNames)
			if err == nil {
				for rows.Next() {
					var name string
					var id int32
					_ = rows.Scan(&name, &id)
					nameToID[name] = id
				}
				rows.Close()
			}
			for i, name := range studioNames {
				if id, ok := nameToID[name]; ok {
					studioALIDToID[anilistStudioIDs[i]] = id
				}
			}
			jobLogger.Info("syncPostgres studios synced", "studio_count", len(studioALIDToID))
		}
	}

	// Sync anime_studio junctions.
	animeStudiosFile := filepath.Join(outputDir, "anime_studios_delta.csv")
	{
		var animeIDs, studioIDs []int32
		var isMains []bool
		unresolvedStudioHits := 0
		sampleUnresolvedStudio := int32(0)
		if f, err := os.Open(animeStudiosFile); err == nil {
			reader := csv.NewReader(f)
			_, _ = reader.Read() // skip header: anime_id, studio_id, is_main
			for {
				record, err := reader.Read()
				if err != nil {
					break
				}
				if len(record) < 3 {
					continue
				}
				anilistID, _ := strconv.ParseInt(record[0], 10, 32)
				internalID, ok := anilistToID[int32(anilistID)]
				if !ok {
					continue
				}
				studioALID, _ := strconv.ParseInt(record[1], 10, 32)
				studioID, ok := studioALIDToID[int32(studioALID)]
				if !ok {
					unresolvedStudioHits++
					if sampleUnresolvedStudio == 0 {
						sampleUnresolvedStudio = int32(studioALID)
					}
					continue
				}
				animeIDs = append(animeIDs, internalID)
				studioIDs = append(studioIDs, studioID)
				// Accept "true"/"false" (current) and legacy "1"/"0" scraper output
				// so a transitional CSV isn't misread. Scraper now emits "true"/"false".
				flag := record[2]
				isMains = append(isMains, flag == "true" || flag == "1")
			}
			_ = f.Close()
		}

		if unresolvedStudioHits > 0 {
			jobLogger.Warn("syncPostgres unresolved studio ids in delta — junction rows will be skipped",
				"unresolved_count", unresolvedStudioHits,
				"sample_anilist_studio_id", sampleUnresolvedStudio)
		}

		// Only DELETE anime_ids that actually have replacement rows. If a delta
		// has zero junction rows for an anime (scraper hiccup, empty studios
		// edges), a blind DELETE across changedAnimeIDs would silently wipe
		// existing good data with no replacement.
		replaceIDSet := make(map[int32]struct{}, len(animeIDs))
		for _, id := range animeIDs {
			replaceIDSet[id] = struct{}{}
		}
		replaceIDs := make([]int32, 0, len(replaceIDSet))
		for id := range replaceIDSet {
			replaceIDs = append(replaceIDs, id)
		}
		skippedDeletes := len(changedAnimeIDs) - len(replaceIDs)
		if skippedDeletes > 0 {
			jobLogger.Warn("syncPostgres anime_studio: skipping DELETE for anime with no replacement rows in delta",
				"skipped_anime", skippedDeletes,
				"total_changed", len(changedAnimeIDs))
		}

		if err := h.replaceJunctionRows(ctx, "anime_studio", replaceIDs, func(tx pgx.Tx) error {
			if len(animeIDs) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				INSERT INTO anime_studio (anime_id, studio_id, is_main)
				SELECT DISTINCT ON (a, s) a, s, m FROM unnest($1::int[], $2::int[], $3::bool[]) AS t(a, s, m)
				ON CONFLICT (anime_id, studio_id) DO UPDATE SET is_main = EXCLUDED.is_main`,
				animeIDs, studioIDs, isMains)
			return err
		}); err != nil {
			jobLogger.Warn("syncPostgres anime_studio replace error", "error", err)
		} else {
			jobLogger.Info("syncPostgres anime-studio links synced", "link_count", len(animeIDs))
		}
	}

	// --- Sync staff ---
	staffFile := filepath.Join(outputDir, "staff_delta.csv")
	if f, err := os.Open(staffFile); err == nil {
		reader := csv.NewReader(f)
		reader.LazyQuotes = true
		reader.FieldsPerRecord = -1
		header, _ := reader.Read()
		colIdx := map[string]int{}
		for i, h := range header {
			colIdx[h] = i
		}

		getField := func(record []string, col string) string {
			if i, ok := colIdx[col]; ok && i < len(record) {
				return record[i]
			}
			return ""
		}

		var rows []shared.StaffUpsertRow
		seen := map[int32]struct{}{}
		for {
			record, err := reader.Read()
			if err != nil {
				break
			}
			sidStr := getField(record, "id")
			sid64, err := strconv.ParseInt(sidStr, 10, 32)
			if err != nil {
				continue
			}
			sid := int32(sid64)
			// Dedupe by staff_id, first occurrence wins. Postgres rejects
			// ON CONFLICT when the source contains the same conflict key twice.
			if _, dup := seen[sid]; dup {
				continue
			}
			seen[sid] = struct{}{}
			rows = append(rows, shared.ParseStaffCSVRow(sid, record, getField))
		}
		_ = f.Close()

		if len(rows) > 0 {
			// Upsert all 20 columns the scraper produced (not just name +
			// images as the original implementation did). For every column we
			// preserve the existing populated value when AniList returned a
			// blank — same null-friendly merge as the prior name/image path,
			// extended over scalars, nullable ints, and array fields.
			batch := &pgx.Batch{}
			for _, r := range rows {
				batch.Queue(shared.StaffUpsertSQL, shared.StaffUpsertArgs(r)...)
			}
			br := h.PG.SendBatch(ctx, batch)
			var failed int
			for range rows {
				if _, err := br.Exec(); err != nil {
					failed++
					if failed <= 5 {
						jobLogger.Warn("syncPostgres staff upsert row error", "error", err)
					}
				}
			}
			if cerr := br.Close(); cerr != nil {
				jobLogger.Warn("syncPostgres staff batch close error", "error", cerr)
			}
			jobLogger.Info("syncPostgres staff synced",
				"staff_count", len(rows), "failed_rows", failed)
		}
	}

	// --- Sync staff edges (anime_staff) ---
	edgesFile := filepath.Join(outputDir, "media_staff_edges_delta.csv")
	{
		var animeIDs, sIDs []int32
		var roles []string
		if f, err := os.Open(edgesFile); err == nil {
			reader := csv.NewReader(f)
			_, _ = reader.Read() // skip header: mediaId, staffId, role

			var edgeRows []struct {
				anilistID, staffID int32
				role               string
			}
			for {
				record, err := reader.Read()
				if err != nil {
					break
				}
				if len(record) < 3 {
					continue
				}
				mediaID, _ := strconv.ParseInt(record[0], 10, 32)
				staffID, _ := strconv.ParseInt(record[1], 10, 32)
				edgeRows = append(edgeRows, struct {
					anilistID, staffID int32
					role               string
				}{
					int32(mediaID), int32(staffID), record[2],
				})
			}
			_ = f.Close()

			if len(edgeRows) > 0 {
				staffIDSet := map[int32]bool{}
				for _, e := range edgeRows {
					staffIDSet[e.staffID] = true
				}
				staffIDList := make([]int32, 0, len(staffIDSet))
				for id := range staffIDSet {
					staffIDList = append(staffIDList, id)
				}

				staffExtToInt := map[int32]int32{}
				rows, err := h.PG.Query(ctx, `SELECT staff_id, id FROM staff WHERE staff_id = ANY($1)`, staffIDList)
				if err == nil {
					for rows.Next() {
						var extID, intID int32
						_ = rows.Scan(&extID, &intID)
						staffExtToInt[extID] = intID
					}
					rows.Close()
				}

				// Group edges by (anime, staff) and aggregate roles into array.
				type edgeKey struct{ animeID, staffID int32 }
				roleMap := map[edgeKey][]string{}
				for _, e := range edgeRows {
					animeIntID, ok := anilistToID[e.anilistID]
					if !ok {
						continue
					}
					staffIntID, ok := staffExtToInt[e.staffID]
					if !ok {
						continue
					}
					key := edgeKey{animeIntID, staffIntID}
					roleMap[key] = append(roleMap[key], e.role)
				}

				for key, r := range roleMap {
					animeIDs = append(animeIDs, key.animeID)
					sIDs = append(sIDs, key.staffID)
					roles = append(roles, pgTextArrayLiteral(r))
				}
			}
		}

		if err := h.replaceJunctionRows(ctx, "anime_staff", changedAnimeIDs, func(tx pgx.Tx) error {
			if len(animeIDs) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				INSERT INTO anime_staff (anime_id, staff_id, role)
				SELECT a, s, r::text[] FROM unnest($1::int[], $2::int[], $3::text[]) AS t(a, s, r)
				ON CONFLICT (anime_id, staff_id) DO UPDATE SET role = EXCLUDED.role`,
				animeIDs, sIDs, roles)
			return err
		}); err != nil {
			jobLogger.Warn("syncPostgres anime_staff replace error", "error", err)
		} else {
			jobLogger.Info("syncPostgres anime-staff links synced", "link_count", len(animeIDs))
		}
	}

	// --- Sync relations (anime_relation) ---
	relationsFile := filepath.Join(outputDir, "media_relations_delta.csv")
	{
		var animeIDs, relatedIDs, typeRanks []int32
		var relTypes []string

		if f, err := os.Open(relationsFile); err == nil {
			reader := csv.NewReader(f)
			_, _ = reader.Read() // skip header: mediaId, relatedMediaId, relationType, relatedType, relatedFormat, relatedTitle

			// Build a map of ALL anilist_id → internal id (not just the delta).
			// Relations can reference anime outside the current delta batch.
			allAnilistToID := map[int32]int32{}
			for k, v := range anilistToID {
				allAnilistToID[k] = v
			}
			var missingIDs []int32
			type relRow struct {
				mediaID, relatedMediaID int32
				relationType            string
			}
			var relRows []relRow
			for {
				record, err := reader.Read()
				if err != nil {
					break
				}
				if len(record) < 3 {
					continue
				}
				mid, _ := strconv.ParseInt(record[0], 10, 32)
				rid, _ := strconv.ParseInt(record[1], 10, 32)
				relRows = append(relRows, relRow{int32(mid), int32(rid), record[2]})
				if _, ok := allAnilistToID[int32(mid)]; !ok {
					missingIDs = append(missingIDs, int32(mid))
				}
				if _, ok := allAnilistToID[int32(rid)]; !ok {
					missingIDs = append(missingIDs, int32(rid))
				}
			}
			_ = f.Close()

			if len(missingIDs) > 0 {
				rows, err := h.PG.Query(ctx, `SELECT anilist_id, id FROM anime WHERE anilist_id = ANY($1)`, missingIDs)
				if err == nil {
					for rows.Next() {
						var anilistID, id int32
						_ = rows.Scan(&anilistID, &id)
						allAnilistToID[anilistID] = id
					}
					rows.Close()
				}
			}

			// Dedupe by (anime_id, related_anime_id) — the same pair can appear
			// with multiple relation_types in the CSV, and Postgres rejects
			// ON CONFLICT when the source hits the same conflict key twice.
			// Keep the lowest-rank (most important) type.
			type relEntry struct {
				aID, rID, rank int32
				relType        string
			}
			dedup := map[[2]int32]relEntry{}
			for _, r := range relRows {
				aID, ok1 := allAnilistToID[r.mediaID]
				rID, ok2 := allAnilistToID[r.relatedMediaID]
				if !ok1 || !ok2 {
					continue
				}
				key := [2]int32{aID, rID}
				rank := relationTypeRank(r.relationType)
				if prev, ok := dedup[key]; ok && prev.rank <= rank {
					continue
				}
				dedup[key] = relEntry{aID, rID, rank, r.relationType}
			}
			animeIDs = make([]int32, 0, len(dedup))
			relatedIDs = make([]int32, 0, len(dedup))
			relTypes = make([]string, 0, len(dedup))
			typeRanks = make([]int32, 0, len(dedup))
			for _, e := range dedup {
				animeIDs = append(animeIDs, e.aID)
				relatedIDs = append(relatedIDs, e.rID)
				relTypes = append(relTypes, e.relType)
				typeRanks = append(typeRanks, e.rank)
			}
		}

		if err := h.replaceJunctionRows(ctx, "anime_relation", changedAnimeIDs, func(tx pgx.Tx) error {
			if len(animeIDs) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				INSERT INTO anime_relation (anime_id, related_anime_id, relation_type, relation_type_rank)
				SELECT * FROM unnest($1::int[], $2::int[], $3::text[], $4::int[])
				ON CONFLICT (anime_id, related_anime_id) DO UPDATE SET
					relation_type = EXCLUDED.relation_type,
					relation_type_rank = EXCLUDED.relation_type_rank`,
				animeIDs, relatedIDs, relTypes, typeRanks)
			return err
		}); err != nil {
			jobLogger.Warn("syncPostgres anime_relation replace error", "error", err)
		} else {
			jobLogger.Info("syncPostgres anime-relation links synced", "link_count", len(animeIDs))
		}
	}

	// Read changed_staff_ids.txt.
	changedStaffFile := filepath.Join(outputDir, "changed_staff_ids.txt")
	if data, err := os.ReadFile(changedStaffFile); err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if id, err := strconv.ParseInt(line, 10, 32); err == nil {
				changedStaffIDs = append(changedStaffIDs, int32(id))
			}
		}
	}

	return newAnilistIDs, changedStaffIDs, nil
}

// relationTypeRank returns a sort-order rank for AniList relation types.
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

// sourceBatch holds the parsed CSV data for one source anime.
type sourceBatch struct {
	sourceAnilistID int32
	targetIDs       []int32
	scores          []float64
	ranks           []int32
}

const recsSyncBatchSize = 500

func (h *Handler) replaceRecommendationsBatch(ctx context.Context, batch []sourceBatch) error {
	tx, err := h.PG.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, src := range batch {
		_, err = tx.Exec(ctx, `
			DELETE FROM anime_recommendation ar
			USING anime a
			WHERE ar.anime_id = a.id
			  AND a.anilist_id = $1`,
			src.sourceAnilistID)
		if err != nil {
			return err
		}

		if len(src.targetIDs) > 0 {
			_, err = tx.Exec(ctx, `
				INSERT INTO anime_recommendation (anime_id, recommended_anime_id, similarity, rank)
				SELECT a1.id, a2.id, s.sim, s.rnk
				FROM anime a1
				JOIN unnest($2::int[], $3::float8[], $4::int[])
					AS s(tgt, sim, rnk) ON TRUE
				JOIN anime a2 ON a2.anilist_id = s.tgt
				WHERE a1.anilist_id = $1
				ON CONFLICT (anime_id, recommended_anime_id) DO UPDATE
				SET similarity = EXCLUDED.similarity, rank = EXCLUDED.rank`,
				src.sourceAnilistID, src.targetIDs, src.scores, src.ranks)
			if err != nil {
				return err
			}
		}
	}

	return tx.Commit(ctx)
}

// pgTextArrayLiteral builds a PostgreSQL text[] literal like {val1,"val with quotes",...}.
// Elements containing special characters are double-quoted with proper escaping.
func pgTextArrayLiteral(values []string) string {
	escaped := make([]string, len(values))
	for i, v := range values {
		if v == "" || strings.ContainsAny(v, `",{}\`) || strings.ContainsAny(v, " \t\n") {
			escaped[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
		} else {
			escaped[i] = v
		}
	}
	return "{" + strings.Join(escaped, ",") + "}"
}

// replaceJunctionRows atomically replaces junction-table rows scoped by anime_id.
// DELETE and INSERT run in a single transaction so a failed INSERT rolls back the
// DELETE — without this, a batch-insert error (duplicate conflict keys, constraint
// violation, etc.) would leave the junction wiped for the given anime set.
// `insert` is called with the active tx; it may be nil or no-op if there is nothing
// to insert, but the transactional DELETE still runs.
func (h *Handler) replaceJunctionRows(ctx context.Context, table string, animeIDs []int32, insert func(pgx.Tx) error) error {
	tx, err := h.PG.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s tx: %w", table, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if len(animeIDs) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE anime_id = ANY($1)`, table), animeIDs); err != nil {
			return fmt.Errorf("delete %s: %w", table, err)
		}
	}

	if insert != nil {
		if err := insert(tx); err != nil {
			return fmt.Errorf("insert %s: %w", table, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s: %w", table, err)
	}
	return nil
}

// syncRecommendationsToPostgres imports recommendation CSV to PG in batches.
func (h *Handler) syncRecommendationsToPostgres(ctx context.Context, csvFile string) error {
	f, err := os.Open(csvFile)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	reader := csv.NewReader(f)
	_, _ = reader.Read() // Skip header.

	var currentSource int32
	var haveCurrentSource bool
	var targetIDs []int32
	var scores []float64
	var ranks []int32

	var batch []sourceBatch
	flushedSources := 0

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := h.replaceRecommendationsBatch(ctx, batch)
		flushedSources += len(batch)
		batch = batch[:0]
		if err == nil && flushedSources%5000 == 0 {
			logger.Info("recsSync progress", "sources_synced", flushedSources)
		}
		return err
	}

	finishSource := func() {
		if !haveCurrentSource {
			return
		}
		batch = append(batch, sourceBatch{
			sourceAnilistID: currentSource,
			targetIDs:       append([]int32(nil), targetIDs...),
			scores:          append([]float64(nil), scores...),
			ranks:           append([]int32(nil), ranks...),
		})
		targetIDs = targetIDs[:0]
		scores = scores[:0]
		ranks = ranks[:0]
		haveCurrentSource = false
	}

	for {
		record, err := reader.Read()
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
		if len(record) < 4 {
			continue
		}
		src, _ := strconv.ParseInt(record[0], 10, 32)
		sourceID := int32(src)

		if !haveCurrentSource {
			currentSource = sourceID
			haveCurrentSource = true
		} else if currentSource != sourceID {
			finishSource()
			if len(batch) >= recsSyncBatchSize {
				if err := flushBatch(); err != nil {
					return err
				}
			}
			currentSource = sourceID
			haveCurrentSource = true
		}

		// Empty target columns are a delete-only tombstone for sources that
		// currently have zero recommendations.
		if strings.TrimSpace(record[1]) == "" {
			continue
		}

		tgt, _ := strconv.ParseInt(record[1], 10, 32)
		score, _ := strconv.ParseFloat(record[2], 64)
		rank, _ := strconv.ParseInt(record[3], 10, 32)

		targetIDs = append(targetIDs, int32(tgt))
		scores = append(scores, score)
		ranks = append(ranks, int32(rank))
	}

	finishSource()
	return flushBatch()
}
