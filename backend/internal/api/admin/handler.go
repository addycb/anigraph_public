package admin

import (
	"anigraph/backend/internal/api/admin/admincsv"
	"anigraph/backend/internal/api/admin/adminenrichment"
	"anigraph/backend/internal/api/admin/admingraph"
	"anigraph/backend/internal/api/admin/adminrelations"
	"anigraph/backend/internal/api/admin/dailyadmin"
	"anigraph/backend/internal/api/admin/database"
	adminFranchise "anigraph/backend/internal/api/admin/franchise"
	adminPipeline "anigraph/backend/internal/api/admin/pipeline"
	"anigraph/backend/internal/api/admin/precompute"
	"anigraph/backend/internal/api/admin/reviewsummaryadmin"
	"anigraph/backend/internal/api/admin/shared"
	adminSync "anigraph/backend/internal/api/admin/sync"
	"anigraph/backend/internal/api/admin/synopsisadmin"
	"anigraph/backend/internal/api/admin/textembedadmin"
	"anigraph/backend/internal/enrichment"
	"anigraph/backend/internal/preprocessor"
	"anigraph/backend/internal/recommendations"
	"anigraph/backend/internal/sakugabooru"
	"anigraph/backend/internal/scraper"
	studioSvc "anigraph/backend/internal/studio"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Handler holds dependencies for all admin endpoints.
type Handler struct {
	*shared.Deps

	// Sub-handlers for domain-specific endpoints.
	AdminEnrichment *adminenrichment.Handler
	CSV             *admincsv.Handler
	Daily           *dailyadmin.Handler
	Database        *database.Handler
	Franchise       *adminFranchise.Handler
	Graph           *admingraph.Handler
	Pipeline        *adminPipeline.Handler
	Precompute      *precompute.Handler
	Relations       *adminrelations.Handler
	Sync            *adminSync.Handler
	ReviewSummary   *reviewsummaryadmin.Handler
	Synopsis        *synopsisadmin.Handler
	TextEmbed       *textembedadmin.Handler
}

// NewHandler creates an admin Handler with all dependencies.
func NewHandler(
	pg *pgxpool.Pool,
	es *elasticsearch.Client,
	n4j neo4j.DriverWithContext,
	sc *scraper.Service,
	en *enrichment.Service,
	sak *sakugabooru.Service,
	stu *studioSvc.Service,
	pre *preprocessor.Service,
	rec *recommendations.Service,
) *Handler {
	deps := shared.NewDeps(pg, es, n4j, sc, en, sak, stu, pre, rec)

	syncH := adminSync.NewHandler(deps)
	csvH := admincsv.NewHandler(deps)
	csvH.SetBulkIndexer(syncH)
	enrichH := adminenrichment.NewHandler(deps)
	graphH := admingraph.NewHandler(deps)

	// Wire up CSVExporter for admingraph's MigrateToPostgres.
	admingraph.SetCSVExporter(csvH)

	return &Handler{
		Deps:            deps,
		AdminEnrichment: enrichH,
		CSV:             csvH,
		Daily:           dailyadmin.NewHandler(deps),
		Database:        database.NewHandler(deps),
		Franchise:       adminFranchise.NewHandler(deps),
		Graph:           graphH,
		Pipeline:        adminPipeline.NewHandler(deps, graphH, syncH, enrichH),
		Precompute:      precompute.NewHandler(deps),
		Relations:       adminrelations.NewHandler(deps),
		Sync:            syncH,
		ReviewSummary:   reviewsummaryadmin.NewHandler(deps),
		Synopsis:        synopsisadmin.NewHandler(deps),
		TextEmbed:       textembedadmin.NewHandler(deps),
	}
}
