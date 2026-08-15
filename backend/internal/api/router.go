package api

import (
	"context"
	"log/slog"
	"net/http"
	nhpprof "net/http/pprof"
	"os"
	"strconv"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"anigraph/backend/internal/api/admin"
	"anigraph/backend/internal/api/anime"
	"anigraph/backend/internal/api/auth"
	"anigraph/backend/internal/api/cfcache"
	"anigraph/backend/internal/api/compare"
	dailyapi "anigraph/backend/internal/api/daily"
	"anigraph/backend/internal/api/franchise"
	"anigraph/backend/internal/api/graph"
	"anigraph/backend/internal/api/health"
	"anigraph/backend/internal/api/lists"
	"anigraph/backend/internal/api/middleware"
	"anigraph/backend/internal/api/overview"
	"anigraph/backend/internal/api/search"
	"anigraph/backend/internal/api/staff"
	"anigraph/backend/internal/api/studio"
	"anigraph/backend/internal/api/user"
	"anigraph/backend/internal/daily"
	"anigraph/backend/internal/enrichment"
	"anigraph/backend/internal/personalize"
	"anigraph/backend/internal/preprocessor"
	"anigraph/backend/internal/recommendations"
	"anigraph/backend/internal/reranker"
	"anigraph/backend/internal/sakugabooru"
	"anigraph/backend/internal/scraper"
	studioSvc "anigraph/backend/internal/studio"
)

// noDirListing wraps a file handler so requests ending in "/" return
// 404 instead of an auto-generated directory index. Defense-in-depth
// against accidentally exposing the on-disk layout if a URL ever
// collides with a directory.
func noDirListing(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || r.URL.Path[len(r.URL.Path)-1] == '/' {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// NewRouter creates the chi router with all API routes mounted.
func NewRouter(
	ctx context.Context,
	pg *pgxpool.Pool,
	es *elasticsearch.Client,
	n4j neo4j.DriverWithContext,
	sc *scraper.Service,
	en *enrichment.Service,
	sak *sakugabooru.Service,
	stu *studioSvc.Service,
	pre *preprocessor.Service,
	rec *recommendations.Service,
) (http.Handler, *admin.Handler, *overview.Handler) {
	r := chi.NewRouter()
	pgRequired := middleware.RequirePostgres(ctx, pg)
	esRequired := middleware.RequireElasticsearch(ctx, es)

	// Global middleware.
	r.Use(middleware.Security)
	r.Use(middleware.Timing)

	// CF cache (collaborative filtering embeddings).
	cf := cfcache.New(pg)
	if pg != nil {
		if err := cf.Load(ctx); err != nil {
			slog.Warn("failed to load CF cache, collaborative filtering disabled", "error", err)
		}
		// After the cache reloads with a new model version, re-enqueue fold-in
		// jobs for linked users who lost their provisional embedding during import.
		cf.OnReload(func(reloadCtx context.Context) {
			tag, err := pg.Exec(reloadCtx, `
				INSERT INTO user_refresh_job (job_type, user_id, scope_key, generation, status, requested_at)
				SELECT 'cf_fold_in', ual.user_id, '', 1, 'pending', CURRENT_TIMESTAMP
				FROM user_anilist_link ual
				WHERE NOT EXISTS (
					SELECT 1 FROM cf_user_embedding ce
					WHERE ce.anilist_user_id = ual.anilist_user_id
						AND ce.model_version = (SELECT COALESCE(MAX(model_version), 0) FROM cf_item_embedding)
				)
				ON CONFLICT (job_type, user_id, scope_key) DO UPDATE SET
					generation = user_refresh_job.generation + 1,
					status = 'pending',
					requested_at = CURRENT_TIMESTAMP,
					started_at = NULL,
					completed_at = NULL,
					error = NULL`)
			if err != nil {
				slog.Warn("cf reload: failed to enqueue fold-in jobs", "error", err)
			} else if tag.RowsAffected() > 0 {
				slog.Info("cf reload: enqueued fold-in jobs", "count", tag.RowsAffected())
			}
		})
		cf.StartPeriodicReload(ctx, 5*time.Minute)
	}

	// Phase 2 reranker. Optional — gated on the model file existing on disk.
	// The reranker's Ready() also requires item statics, which are built from
	// the CF cache. If CF isn't ready yet at boot we still init the service
	// and register OnReload; statics get built the first time CF finishes a
	// (re)load, so the reranker turns on without a process restart.
	var rr *reranker.Service
	if pg != nil {
		// Defaults align with the pipeline-output volume mount in
		// docker-compose-prod.yml. Override via env in dev/staging.
		modelPath := os.Getenv("RERANKER_MODEL_PATH")
		if modelPath == "" {
			modelPath = "/app/pipeline-output/reranker.json"
		}
		easePath := os.Getenv("RERANKER_EASE_CSV")
		if easePath == "" {
			easePath = "/app/pipeline-output/ease_item_embeddings.csv"
		}
		// Model file must exist on disk; if it doesn't, the reranker stays disabled
		// (legacy hybrid path serves traffic, no error).
		if _, statErr := os.Stat(modelPath); statErr == nil {
			tail := 0.5
			if v := os.Getenv("RERANKER_TAIL_PENALTY"); v != "" {
				if parsed, err := strconv.ParseFloat(v, 32); err == nil {
					tail = parsed
				}
			}
			cfg := reranker.Config{
				ModelPath:   modelPath,
				EaseCSVPath: easePath,
				TailPenalty: float32(tail),
				ReloadEvery: 60 * time.Second,
			}
			s, err := reranker.NewService(ctx, pg, cfg)
			if err != nil {
				slog.Warn("reranker disabled: NewService failed", "error", err)
			} else {
				rr = s
				if cf.Ready() {
					if err := rr.ReloadStatics(ctx, cf.AnimeIDs(), cf.IDIndex()); err != nil {
						slog.Warn("reranker: initial ReloadStatics failed; will retry on CF reload", "error", err)
					}
				} else {
					slog.Info("reranker: CF not ready at boot, statics will load on next CF reload")
				}
				rr.StartPeriodicReload(ctx)
				cf.OnReload(func(reloadCtx context.Context) {
					if err := rr.ReloadStatics(reloadCtx, cf.AnimeIDs(), cf.IDIndex()); err != nil {
						slog.Warn("reranker statics reload failed", "error", err)
					}
				})
				slog.Info("reranker enabled", "model_path", modelPath, "tail_penalty", cfg.TailPenalty)
			}
		}
	}

	// Interest-based reranking orchestration (CF retrieval + XGBoost reranker).
	// Safe when cf/rr are nil — it reports not-eligible and callers fall back.
	pers := personalize.NewService(pg, cf, rr)

	// Auth middlewares. Declared here (not at the user-endpoints block) because
	// authOptional is also applied to public listing routes (e.g. browse) so a
	// logged-in user's ID is available for personalization without blocking anon.
	authRequired := middleware.Auth(pg, true)
	authOptional := middleware.Auth(pg, false)
	csrfAuth := func(next http.Handler) http.Handler {
		return authRequired(middleware.RequireCSRF(next))
	}

	// Health endpoints.
	h := health.NewHandler(pg, es, n4j)
	r.Get("/api/health", h.Health)

	// Search endpoints (Elasticsearch).
	s := search.NewHandler(es)
	r.With(esRequired).Get("/api/search", s.Search)
	r.With(esRequired).Get("/api/search/unified", s.Unified)
	r.With(esRequired).Get("/api/search/autocomplete", s.Autocomplete)
	r.With(esRequired).Get("/api/search/suggest", s.Suggest)

	// Anime endpoints (PostgreSQL + Elasticsearch).
	a := anime.NewHandler(pg, cf)
	a.SetPersonalize(pers)
	a.StartBackgroundWarmers(ctx)
	// Bust the personalized-browse rerank cache the moment a user's favorites
	// change (every favorites mutation funnels through EnqueueImmediateRefreshes).
	user.SetTasteSignalHook(a.InvalidateUserRerank)
	r.With(esRequired).Get("/api/anime/search", s.AnimeSearch)
	r.With(pgRequired, authOptional).Get("/api/anime/popular", a.Popular)
	r.With(pgRequired, authRequired).Get("/api/anime/for-you-feed", a.ForYouFeed)
	r.With(pgRequired).Get("/api/anime/advanced-search", a.AdvancedSearch)
	r.With(pgRequired).Get("/api/anime/bulk", a.Bulk)
	r.With(pgRequired).Get("/api/anime/filter-counts", a.FilterCounts)
	r.With(pgRequired).Get("/api/anime/filter-metadata", a.FilterMetadata)
	r.With(pgRequired).Get("/api/anime/genres-tags", a.GenresTags)
	r.With(pgRequired).Get("/api/recommendations/discover", a.Discover)
	r.With(pgRequired).Get("/api/clusters", a.Clusters)
	r.With(pgRequired).Get("/api/clusters/{id}", a.ClusterDetail)
	r.With(pgRequired).Get("/api/anime/{id}", a.GetByID)
	r.With(pgRequired).Get("/api/anime/{id}/sakuga", a.Sakuga)
	r.With(pgRequired).Get("/api/anime/{id}/similar-ops", a.SimilarOps)
	r.With(pgRequired).Get("/api/anime/{id}/recommendations", a.Recommendations)
	r.With(pgRequired).Get("/api/anime/{id}/collaborative", a.CollaborativeRecommendations)
	r.With(pgRequired).Get("/api/anime/{id}/model-picks", a.ModelPicks)
	r.With(pgRequired).Get("/api/anime/{id}/relations", a.Relations)
	r.With(pgRequired).Get("/api/anime/{id}/similar", a.Similar)

	// Staff endpoints.
	st := staff.NewHandler(pg, es)
	r.With(esRequired).Get("/api/staff/search", st.Search)
	r.With(pgRequired).Get("/api/staff/{id}", st.GetByID)

	// Studio endpoints.
	studioH := studio.NewHandler(pg, es)
	r.With(esRequired).Get("/api/studio/search", studioH.Search)
	r.With(pgRequired).Get("/api/studio/{name}", studioH.GetByName)

	// Franchise endpoints.
	f := franchise.NewHandler(pg, es)
	r.With(esRequired).Get("/api/franchise/search", f.Search)
	r.With(pgRequired).Get("/api/franchise/{id}", f.GetByID)

	// Graph endpoint.
	g := graph.NewHandler(pg)
	r.With(pgRequired).Get("/api/graph/{animeId}", g.GetByAnimeID)

	// Compare endpoints — batch fan-in for the compare page.
	cmp := compare.NewHandler(pg, a, g)
	r.With(pgRequired).Get("/api/compare", cmp.Batch)
	r.With(pgRequired).Get("/api/compare/similar-ops", cmp.SimilarOps)

	// Overview endpoint (precomputed at startup).
	ov := overview.NewHandler(pg)
	r.With(pgRequired).Get("/api/overview", ov.Get)

	// Auth endpoints (Google OAuth, session, CSRF).
	au := auth.NewHandler(pg)
	r.Get("/api/auth/google/login", au.GoogleLogin)
	r.Get("/api/auth/google/callback", au.GoogleCallback)
	r.With(pgRequired).Get("/api/auth/me", au.Me)
	r.Get("/api/auth/csrf-token", au.CSRFToken)
	// Logout requires CSRF validation (state-changing).
	r.With(pgRequired, middleware.RequireCSRF).Post("/api/auth/logout", au.Logout)

	// User endpoints (auth required).
	u := user.NewHandler(pg, cf, rr, pers)
	u.StartBackgroundWorkers(ctx, 4)

	// Preferences.
	r.With(authRequired).Get("/api/user/preferences", u.GetPreferences)
	r.With(csrfAuth).Patch("/api/user/preferences", u.PatchPreferences)

	// Favorites.
	r.With(authRequired).Get("/api/user/favorites", u.GetFavorites)
	r.With(csrfAuth).Post("/api/user/favorite-anime", u.FavoriteAnime)

	// Taste profile.
	r.With(authRequired).Get("/api/user/taste-profile", u.GetTasteProfile)
	r.With(csrfAuth).Post("/api/user/compute-taste-profile", u.ComputeTasteProfile)

	// AniList link (collaborative filtering).
	r.With(authRequired).Get("/api/user/anilist-link", u.GetAniListLink)
	r.With(csrfAuth).Post("/api/user/link-anilist", u.LinkAniList)

	// Recommendations.
	r.With(authRequired).Get("/api/user/recommendations", u.GetRecommendations)
	r.With(csrfAuth).Post("/api/user/compute-recommendations", u.ComputeRecommendations)

	// Interest-based reranking of an explicit candidate set ("For You" sort on
	// studio/staff pages), plus a cheap eligibility check for the browse default.
	r.With(csrfAuth).Post("/api/user/rerank", u.Rerank)
	r.With(authRequired).Get("/api/user/personalization", u.Personalization)

	// SSE stream for background job status updates.
	r.With(authRequired).Get("/api/user/job-events", u.JobEvents)

	// Lists (CRUD).
	l := lists.NewHandler(pg)
	r.With(authRequired).Get("/api/user/lists", l.GetLists)
	r.With(authRequired).Get("/api/user/lists/{id}/taste-profile", l.GetListTasteProfile)
	r.With(authRequired).Get("/api/user/lists/{id}/recommendations", l.GetListRecommendations)
	r.With(csrfAuth).Post("/api/user/lists", l.CreateList)
	r.With(csrfAuth).Patch("/api/user/lists/{id}", l.UpdateList)
	r.With(csrfAuth).Delete("/api/user/lists/{id}", l.DeleteList)

	// List items.
	r.With(authOptional).Get("/api/user/lists/{id}/items", l.GetListItems)
	r.With(csrfAuth).Post("/api/user/lists/{id}/items", l.AddListItem)
	r.With(csrfAuth).Delete("/api/user/lists/{id}/items", l.RemoveListItem)

	// Public lists (no auth required).
	r.Get("/api/lists/public", l.PublicLists)
	r.Get("/api/lists/{id}/taste-profile", l.GetPublicListTasteProfile)
	r.Get("/api/lists/{id}/recommendations", l.GetPublicListRecommendations)
	r.Get("/api/lists/share/{token}", l.ShareToken)

	// Daily Rabbit Hole — the LLM-curated reel artifact.
	dailyH := dailyapi.NewHandler(pg)
	r.Get("/api/daily/today", dailyH.Today)
	r.Get("/api/daily/{date}", dailyH.ByDate)
	// Static files: rendered reels (.mp4) and posters (.jpg) live under
	// DAILY_REEL_ROOT and are referenced by reel_path / poster_path in
	// API responses. Served under /daily-media/* (NOT /daily/*) so the
	// SPA route /daily/:date doesn't collide with file lookups.
	dailyFS := http.StripPrefix("/daily-media/", noDirListing(http.FileServer(http.Dir(daily.RootDir()))))
	r.Handle("/daily-media/*", dailyFS)

	// Admin endpoints (API key auth).
	adm := admin.NewHandler(pg, es, n4j, sc, en, sak, stu, pre, rec)
	r.Route("/api/admin", func(r chi.Router) {
		r.Use(admin.RequireAdmin)
		r.Use(pgRequired)

		// pprof profiling (admin-only).
		r.Route("/debug/pprof", func(r chi.Router) {
			r.Get("/", nhpprof.Index)
			r.Get("/cmdline", nhpprof.Cmdline)
			r.Get("/profile", nhpprof.Profile)
			r.Get("/symbol", nhpprof.Symbol)
			r.Post("/symbol", nhpprof.Symbol)
			r.Get("/trace", nhpprof.Trace)
			r.Handle("/allocs", nhpprof.Handler("allocs"))
			r.Handle("/block", nhpprof.Handler("block"))
			r.Handle("/goroutine", nhpprof.Handler("goroutine"))
			r.Handle("/heap", nhpprof.Handler("heap"))
			r.Handle("/mutex", nhpprof.Handler("mutex"))
			r.Handle("/threadcreate", nhpprof.Handler("threadcreate"))
		})

		// Database stats & management.
		r.Get("/db-stats", adm.Database.DBStats)
		r.Post("/benchmark-anime-details", adm.Database.BenchmarkAnimeDetails)
		r.Post("/benchmark-anime-detail", adm.Database.BenchmarkAnimeDetail)
		r.Post("/benchmark-anime-detail-concurrent", adm.Database.BenchmarkAnimeDetailConcurrent)
		r.Get("/profile-anime-detail", adm.Database.ProfileAnimeDetail)
		r.Get("/anime-detail-report", adm.Database.AnimeDetailReport)
		r.Post("/setup-gin-indexes", adm.Database.SetupGINIndexes)
		r.Post("/create-indices", adm.Database.CreateIndices)
		r.Post("/clear-databases", adm.Database.ClearDatabases)

		// Review summarization (bulk, background job).
		r.Post("/summarize-reviews", adm.ReviewSummary.Start)
		r.Get("/summarize-reviews/status", adm.ReviewSummary.Status)

		// Daily Rabbit Hole compute (on-demand trigger for the scheduled
		// pipeline; background job).
		r.Post("/daily/run", adm.Daily.Run)
		r.Get("/daily/run/status", adm.Daily.Status)

		// Synopsis generation (bulk, background job).
		r.Post("/synopsize", adm.Synopsis.Start)
		r.Get("/synopsize/status", adm.Synopsis.Status)

		// Dense "vibes" text embeddings (bulk, background job; resumable,
		// gracefully stoppable).
		r.Post("/embed-text", adm.TextEmbed.Start)
		r.Post("/embed-text/stop", adm.TextEmbed.Stop)
		r.Post("/embed-text/index-es", adm.TextEmbed.IndexES)
		r.Get("/embed-text/status", adm.TextEmbed.Status)

		// Precomputation.
		r.Post("/precompute-bitmaps", adm.Precompute.PrecomputeBitmaps)
		r.Post("/precompute-counts", adm.Precompute.PrecomputeCounts)
		r.Post("/precompute-global-rankings", adm.Precompute.PrecomputeGlobalRankings)
		r.Post("/populate-mal-ids", adm.Precompute.PopulateMalIDs)

		// Enrichment (delegates to ConnectRPC services).
		r.Post("/enrich-wikidata", adm.AdminEnrichment.EnrichWikidata)
		r.Post("/backfill-wikidata-props", adm.AdminEnrichment.BackfillWikidataProps)
		r.Post("/wikipedia-production", adm.AdminEnrichment.WikipediaProduction)
		r.Post("/wikipedia-studio-content", adm.AdminEnrichment.WikipediaStudioContent)
		r.Post("/enrich-staff-alternative-names", adm.AdminEnrichment.EnrichStaffAlternativeNames)
		r.Post("/sakugabooru-enrich", adm.AdminEnrichment.SakugabooruEnrich)
		r.Post("/fetch-studio-images", adm.AdminEnrichment.FetchStudioImages)
		r.Post("/enrich-wikidata-studios", adm.AdminEnrichment.EnrichWikidataStudios)
		r.Post("/backfill-mal-ids", adm.AdminEnrichment.BackfillMalIDs)
		r.Post("/backfill-kitsu-ids", adm.AdminEnrichment.BackfillKitsuIDs)
		r.Post("/scrape-reviews", adm.AdminEnrichment.ScrapeReviews)
		r.Post("/scrape-animeplanet-reviews", adm.AdminEnrichment.ScrapeAnimeplanetReviews)
		r.Post("/scrape-anilist-users", adm.AdminEnrichment.ScrapeAnilistUsers)
		r.Post("/backfill-anilist-review-users", adm.AdminEnrichment.BackfillAnilistReviewUsers)
		r.Post("/backfill-mal-ids-wikidata", adm.AdminEnrichment.BackfillMalIDsFromWikidata)
		r.Post("/backfill-wikipedia", adm.AdminEnrichment.BackfillWikipedia)
		r.Post("/backfill-external-ids-fribb", adm.AdminEnrichment.BackfillExternalIDsFromFribb)
		r.Get("/test-scraper-path", adm.AdminEnrichment.TestScraperPath)

		// Elasticsearch sync.
		r.Post("/sync-elasticsearch", adm.Sync.SyncElasticsearch)

		// CSV operations.
		r.Post("/import-csv-to-postgres", adm.CSV.ImportCSVToPostgres)
		r.Post("/ingest-es", adm.CSV.IngestES)
		r.Post("/preprocess-csv", adm.CSV.PreprocessCSV)
		r.Post("/export-neo4j-to-csv", adm.CSV.ExportNeo4jToCSV)
		r.Post("/export-backup", adm.CSV.ExportBackup)

		// Neo4j + graph operations.
		r.Post("/recompute-graphs", adm.Graph.RecomputeGraphs)
		r.Post("/compute-missing-graphs", adm.Graph.ComputeMissingGraphs)
		r.Post("/remove-adr-roles", adm.Graph.RemoveADRRoles)
		r.Post("/update-dates", adm.Graph.UpdateDates)
		r.Post("/update-season-years", adm.Graph.UpdateSeasonYears)
		r.Post("/load-csv-data", adm.Graph.LoadCSVData)
		r.Post("/load-csv-delta", adm.Graph.LoadCSVData)
		r.Post("/migrate-to-postgres", adm.Graph.MigrateToPostgres)
		r.Post("/extract-colors", adm.Graph.ExtractColors)

		// Franchise operations.
		r.Post("/generate-franchises", adm.Franchise.GenerateFranchises)
		r.Post("/rename-franchises", adm.Franchise.RenameFranchises)
		r.Post("/generate-recommendations", adm.Franchise.GenerateRecommendations)

		// Pipeline & scheduler.
		r.Post("/incremental-update", adm.Pipeline.IncrementalUpdate)
		r.Post("/recompute-recommendations", adm.Pipeline.RecomputeRecommendations)
		r.Post("/schedule-incremental-update", adm.Pipeline.ScheduleIncrementalUpdate)
		r.Get("/incremental-update-logs", adm.Pipeline.IncrementalUpdateLogs)

		// Relations recovery (re-fetches anime_relation from AniList directly).
		r.Post("/recover-relations", adm.Relations.RecoverRelations)
		// Studios recovery — same pattern, re-fetches anime_studio from AniList.
		// Preserves existing rows when AniList returns empty/missing for an anime.
		r.Post("/recover-studios", adm.Relations.RecoverStudios)
		// Staff recovery — paginates AniList staff per anime, replaces
		// anime_staff only when AniList returns strictly more edges than DB.
		r.Post("/recover-staff", adm.Relations.RecoverStaff)
		// Staff detail backfill — refreshes the rich staff columns
		// (description, primary_occupations, gender, dob, etc.) from
		// AniList for staff whose detail fields are NULL.
		r.Post("/backfill-staff-details", adm.Relations.BackfillStaffDetails)
	})

	return r, adm, ov
}
