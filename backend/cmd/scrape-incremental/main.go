package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	anilisterr "anigraph/backend/pkg/anilist"
	"anigraph/backend/pkg/proxy"
)

// Configuration
const (
	APIURL                    = "https://graphql.anilist.co"
	PER_PAGE                  = 50
	PAGES_PER_BATCH           = 5                           // Max pages per aliased query (complexity limit ~500, each page ~93)
	DISCOVERY_PAGES_PER_BATCH = 20                          // {id updatedAt} is tiny; comfortably fits many pages per request
	MEDIA_IDS_PER_PAGE        = 50                          // Page.media(id_in:[...]) keeps page:1 and avoids deep OFFSET scans.
	MAX_PAGE                  = anilisterr.MaxPublicAPIPage // AniList public API page-number ceiling; see anilisterr.MaxPublicAPIPage doc.
	MEDIA_ID_CHUNK_SIZE       = MEDIA_IDS_PER_PAGE * PAGES_PER_BATCH
	STAFF_BATCH_SIZE          = 20
	STAFF_PAGE_BATCH_SIZE     = 50 // Verified with curl: 50 staff-page aliases succeeds, 100 returns complexity 600 > 500.
	PROXY_PORT_START          = 10001
	PROXY_PORT_END            = 10100
	MIN_SECONDS_PER_PROXY     = 15.2 // ~4 req/min/IP, well below AniList's 90/min cap; lowered from 3.8 to reduce burst pressure on Cloudflare

	EXAMPLE_PROXY = "dc.decodo.com:10001:REDACTED_USER:REDACTED_PASSWORD"
)

// Output file names (will be prefixed with output directory)
var (
	outputDir              = "."
	MEDIA_DELTA_CSV        = "media_delta.csv"
	STAFF_DELTA_CSV        = "staff_delta.csv"
	EDGE_DELTA_CSV         = "media_staff_edges_delta.csv"
	RELATIONS_DELTA_CSV    = "media_relations_delta.csv"
	CHANGED_STAFF_IDS_FILE = "changed_staff_ids.txt"
	FAILED_PAGES_FILE      = "failed_pages.txt"
)

// Failure logger
type FailureLogger struct {
	file *os.File
	mu   sync.Mutex
}

func NewFailureLogger(filename string) (*FailureLogger, error) {
	f, err := os.OpenFile(filename, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	return &FailureLogger{file: f}, nil
}

func (fl *FailureLogger) Log(format string, args ...interface{}) {
	if fl == nil || fl.file == nil {
		return
	}
	fl.mu.Lock()
	defer fl.mu.Unlock()
	timestamp := time.Now().Format("2006-01-02 15:04:05")
	_, _ = fmt.Fprintf(fl.file, "[%s] ", timestamp)
	_, _ = fmt.Fprintf(fl.file, format, args...)
	_, _ = fmt.Fprintln(fl.file)
}

func (fl *FailureLogger) Close() {
	if fl != nil && fl.file != nil {
		_ = fl.file.Close()
	}
}

var failureLogger *FailureLogger

// Track failed pages for retry
var failedPages struct {
	mu    sync.Mutex
	pages []int
}

func recordFailedPage(page int) {
	failedPages.mu.Lock()
	failedPages.pages = append(failedPages.pages, page)
	failedPages.mu.Unlock()
}

// Track failed update pages separately from the ID_DESC discovery pass.
var failedUpdatePages struct {
	mu    sync.Mutex
	pages []int
}

func recordFailedUpdatePage(page int) {
	failedUpdatePages.mu.Lock()
	failedUpdatePages.pages = append(failedUpdatePages.pages, page)
	failedUpdatePages.mu.Unlock()
}

// Track failed media IDs for phase 2 retry. Each ID is tracked on its own so
// one failed ID doesn't re-fetch its neighbors.
var failedUpdateMediaIDs struct {
	mu  sync.Mutex
	ids []int
}

func recordFailedUpdateMediaID(id int) {
	failedUpdateMediaIDs.mu.Lock()
	failedUpdateMediaIDs.ids = append(failedUpdateMediaIDs.ids, id)
	failedUpdateMediaIDs.mu.Unlock()
}

// Track failed update staff pages separately from the ID_DESC discovery pass.
var failedUpdateStaffPages struct {
	mu    sync.Mutex
	pages []StaffPageTask
}

func recordFailedUpdateStaffPage(mediaID, page int) {
	failedUpdateStaffPages.mu.Lock()
	failedUpdateStaffPages.pages = append(failedUpdateStaffPages.pages, StaffPageTask{AnimeID: mediaID, Page: page})
	failedUpdateStaffPages.mu.Unlock()
}

// Track failed staff pages for retry
var failedStaffPages struct {
	mu    sync.Mutex
	pages []StaffPageTask
}

func recordFailedStaffPage(mediaID, page int) {
	failedStaffPages.mu.Lock()
	failedStaffPages.pages = append(failedStaffPages.pages, StaffPageTask{AnimeID: mediaID, Page: page})
	failedStaffPages.mu.Unlock()
}

const STAFF_PAGE_QUERY = `
query ($id: Int, $page: Int, $perPage: Int) {
  Media(id: $id) {
    id
    staff(page: $page, perPage: $perPage) {
      pageInfo { hasNextPage }
      edges { role node { id name { full native } } }
    }
  }
}
`

// Shared media fields used by batch query builders.
const MEDIA_FIELDS = `
      id
      title { romaji english native }
      type
      format
      status
      description
      season
      seasonYear
      startDate { year month day }
      endDate { year month day }
      episodes
      duration
      chapters
      volumes
      countryOfOrigin
      source
      updatedAt
      coverImage { extraLarge large medium color }
      bannerImage
      trailer { id site thumbnail }
      averageScore
      meanScore
      popularity
      favourites
      isLicensed
      siteUrl
      isAdult
      rankings { rank type context season year allTime }
      stats {
        scoreDistribution { score amount }
      }
      staff(page: 1, perPage: 25) {
        pageInfo { hasNextPage total }
        edges { role node { id name { full native } } }
      }
      studios { edges { isMain node { id name } } }
      genres
      synonyms
      tags { name category rank }
      relations {
        edges {
          id
          relationType
          node {
            id
            type
            format
            title { romaji english native }
          }
        }
      }`

// buildBatchMediaQuery builds an aliased GraphQL query fetching multiple pages at once.
// sort is e.g. "ID_DESC" or "UPDATED_AT_DESC".
func buildBatchMediaQuery(pages []int, sort string) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, page := range pages {
		fmt.Fprintf(&b, "  p%d: Page(page: %d, perPage: %d) {\n    pageInfo { hasNextPage lastPage }\n    media(sort: %s) {%s\n    }\n  }\n",
			page, page, PER_PAGE, sort, MEDIA_FIELDS)
	}
	b.WriteString("}")
	return b.String()
}

// buildBatchStaffPageQuery emits each alias on a single line so a Not Found
// error's `location.line` maps to a 0-based index via `(line - 2)`. AniList
// nulls every alias when any one 404s, so we need to identify the bad
// indices to prune them from a retry.
func buildBatchStaffPageQuery(tasks []StaffPageTask) string {
	var b strings.Builder
	b.WriteString("{\n")
	for i, task := range tasks {
		fmt.Fprintf(&b, "  s%d: Media(id: %d) { staff(page: %d, perPage: 25) { edges { role node { id } } } }\n",
			i, task.AnimeID, task.Page)
	}
	b.WriteString("}")
	return b.String()
}

// buildBatchDiscoveryQuery returns a lightweight Page-sweep query that selects
// only { id updatedAt } — used to enumerate IDs needing refresh without
// paying the complexity cost of the full Media projection. Deep Page(page:N)
// offsets stay responsive because AniList skips far fewer fields per row.
func buildBatchDiscoveryQuery(pages []int) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, page := range pages {
		fmt.Fprintf(&b, "  p%d: Page(page: %d, perPage: %d) {\n    pageInfo { hasNextPage lastPage }\n    media(sort: UPDATED_AT_DESC) { id updatedAt }\n  }\n",
			page, page, PER_PAGE)
	}
	b.WriteString("}")
	return b.String()
}

// buildMediaByIDQuery produces an aliased GraphQL document that fetches the
// full MEDIA_FIELDS selection for explicit IDs using Page.media(id_in:[...]):
//
//	p0: Page(page: 1, perPage: 50) { media(id_in: [1,2,...]) { ...MEDIA_FIELDS } }
//
// Unlike deep Page(page:N) pagination, this keeps page at 1 and filters by
// primary IDs. It preserves Page-level complexity amortization: five aliases
// can fetch up to 250 media at roughly the same complexity as the old five-page
// offset query, while avoiding OFFSET timeouts.
func buildMediaByIDQuery(ids []int) string {
	var b strings.Builder
	b.WriteString("{\n")
	for i, start := 0, 0; start < len(ids); i, start = i+1, start+MEDIA_IDS_PER_PAGE {
		end := start + MEDIA_IDS_PER_PAGE
		if end > len(ids) {
			end = len(ids)
		}
		fmt.Fprintf(&b, "  p%d: Page(page: 1, perPage: %d) {\n    media(id_in: [", i, MEDIA_IDS_PER_PAGE)
		for j, id := range ids[start:end] {
			if j > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%d", id)
		}
		fmt.Fprintf(&b, "]) {%s\n    }\n  }\n", MEDIA_FIELDS)
	}
	b.WriteString("}")
	return b.String()
}

var globalStats *proxy.Stats

// phase1MediaScraped accumulates the count of media items returned by Phase 1
// page workers. Used to compute a proportional failure threshold so the
// pipeline doesn't hard-abort over a small absolute number of transient
// errors when the scraped corpus is large.
var phase1MediaScraped int64

// phase1Done flips to 1 once the Phase 1 media WaitGroup has joined. The
// systemic-failure watchdog reads it to silence itself afterward — its
// signalStop() target is only observed by Phase 1 readers, so firing during
// Phase 3 (staff fetch) would be misleading and ineffective, and cumulative
// failure counters from Phase 1 must not poison later phases.
var phase1Done int32

// Types
type GraphQLRequest struct {
	Query     string                 `json:"query"`
	Variables map[string]interface{} `json:"variables,omitempty"`
}

type GraphQLResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []interface{}   `json:"errors,omitempty"`
}

// graphQLErrors checks for actionable errors in a GraphQL response.
// "Not Found" / "Private" errors are expected for deleted/banned entities in
// aliased batch queries and are silently ignored (the data for other aliases
// is still present). Complexity errors are surfaced so adaptive splitting can
// kick in.
func graphQLErrors(resp GraphQLResponse) error {
	if len(resp.Errors) == 0 {
		return nil
	}

	for _, e := range resp.Errors {
		m, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		msg, _ := m["message"].(string)
		lower := strings.ToLower(msg)

		if strings.Contains(lower, "not found") || strings.Contains(lower, "private") {
			continue // expected for deleted/banned entities — partial data is fine
		}
		if strings.Contains(lower, "complexity") {
			return fmt.Errorf("complexity error: %s", msg)
		}
		// Any other error is worth surfacing.
		return fmt.Errorf("graphql error: %s", msg)
	}
	return nil
}

type MediaPageTask struct {
	Pages []int
}

type StaffPageTask struct {
	AnimeID int
	Page    int
}

type StaffBatchTask struct {
	StaffIDs []int
}

type EdgeRow struct {
	AnimeID int
	StaffID int
	Role    string
}

type RelationRow struct {
	MediaID        int
	RelatedMediaID int
	RelationType   string
	RelatedType    string
	RelatedFormat  string
	RelatedTitle   string
}

type StaffEdge struct {
	StaffID int
	Role    string
}

// GraphQL request helper
func graphqlPost(worker *proxy.Worker, payload GraphQLRequest) ([]byte, error) {
	jsonData, err := json.Marshal(payload)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	req, err := http.NewRequest("POST", APIURL, bytes.NewBuffer(jsonData))
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := worker.Do(req)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	// Handle rate limiting (429) with Retry-After header
	if resp.StatusCode == 429 {
		retryAfter := resp.Header.Get("Retry-After")
		waitSeconds := 60 // default to 60 seconds if header missing
		if retryAfter != "" {
			if seconds, err := strconv.Atoi(retryAfter); err == nil {
				waitSeconds = seconds
			}
		}
		fmt.Printf("[rate-limit] 429 received, waiting %d seconds before retry...\n", waitSeconds)
		time.Sleep(time.Duration(waitSeconds) * time.Second)
		globalStats.RecordFailure()
		return nil, fmt.Errorf("rate limited (429), waited %ds", waitSeconds)
	}

	// Handle other non-200 status codes
	if resp.StatusCode == 404 {
		globalStats.RecordFailure()
		return nil, fmt.Errorf("not found (404)")
	}

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		globalStats.RecordFailure()
		// Surface Cloudflare edge blocks distinctly so it's obvious in logs
		// when failures are due to a flagged proxy IP rather than AniList
		// itself rejecting the request. cf-ray + cloudflare server header
		// means the request never reached AniList's app layer.
		cfRay := resp.Header.Get("Cf-Ray")
		server := resp.Header.Get("Server")
		if resp.StatusCode == 403 && cfRay != "" && strings.Contains(strings.ToLower(server), "cloudflare") {
			fmt.Printf("[cloudflare-block] proxy IP flagged (cf-ray=%s status=%d) — chunk will fall through to existing retry path\n", cfRay, resp.StatusCode)
			return nil, fmt.Errorf("cloudflare block (cf-ray=%s status=%d)", cfRay, resp.StatusCode)
		}
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}

	globalStats.RecordSuccess()
	return body, nil
}

var graphqlPostForAdaptiveFetch = graphqlPost
var adaptiveFetchSleep = time.Sleep

// Signal to stop pagination when we hit our max ID
var stopSignal = make(chan struct{})
var stopOnce sync.Once

func signalStop() {
	stopOnce.Do(func() {
		close(stopSignal)
	})
}

func isStopped() bool {
	select {
	case <-stopSignal:
		return true
	default:
		return false
	}
}

// processMediaItems extracts media rows, staff edges, and relations from a list
// of media JSON objects. It returns true if the dbMaxID boundary was hit.
func processMediaItems(
	media []map[string]interface{},
	mediaRows chan<- []string,
	edgeRows chan<- EdgeRow,
	relationRows chan<- RelationRow,
	staffPageTasks chan<- StaffPageTask,
	staffIDsFound chan<- int,
	dbMaxID int,
) bool {
	for _, m := range media {
		mediaID := 0
		if idVal, ok := m["id"].(float64); ok {
			mediaID = int(idVal)
		}

		if mediaID <= dbMaxID && dbMaxID > 0 {
			signalStop()
			return true
		}

		mediaRows <- buildMediaRow(m)

		if staff, ok := m["staff"].(map[string]interface{}); ok {
			if edges, ok := staff["edges"].([]interface{}); ok {
				for _, e := range edges {
					if edge, ok := e.(map[string]interface{}); ok {
						if node, ok := edge["node"].(map[string]interface{}); ok {
							if staffID, ok := node["id"].(float64); ok {
								sid := int(staffID)
								role := ""
								if r, ok := edge["role"].(string); ok {
									role = r
								}
								edgeRows <- EdgeRow{AnimeID: mediaID, StaffID: sid, Role: role}
								if staffIDsFound != nil {
									staffIDsFound <- sid
								}
							}
						}
					}
				}
			}

			if pageInfo, ok := staff["pageInfo"].(map[string]interface{}); ok {
				if total, ok := pageInfo["total"].(float64); ok && total > 25 {
					totalPages := int((int(total) + 24) / 25)
					for page := 2; page <= totalPages; page++ {
						staffPageTasks <- StaffPageTask{AnimeID: mediaID, Page: page}
					}
				}
			}
		}

		if relations, ok := m["relations"].(map[string]interface{}); ok {
			if edges, ok := relations["edges"].([]interface{}); ok {
				for _, e := range edges {
					if edge, ok := e.(map[string]interface{}); ok {
						relationType := ""
						if rt, ok := edge["relationType"].(string); ok {
							relationType = rt
						}

						if node, ok := edge["node"].(map[string]interface{}); ok {
							relatedMediaID := 0
							if idVal, ok := node["id"].(float64); ok {
								relatedMediaID = int(idVal)
							}
							relatedType := ""
							if t, ok := node["type"].(string); ok {
								relatedType = t
							}
							relatedFormat := ""
							if f, ok := node["format"].(string); ok {
								relatedFormat = f
							}
							relatedTitle := ""
							if title, ok := node["title"].(map[string]interface{}); ok {
								if romaji, ok := title["romaji"].(string); ok {
									relatedTitle = romaji
								} else if english, ok := title["english"].(string); ok {
									relatedTitle = english
								}
							}

							relationRows <- RelationRow{
								MediaID:        mediaID,
								RelatedMediaID: relatedMediaID,
								RelationType:   relationType,
								RelatedType:    relatedType,
								RelatedFormat:  relatedFormat,
								RelatedTitle:   relatedTitle,
							}
						}
					}
				}
			}
		}
	}
	return false
}

// parseBatchMediaResponse parses an aliased batch response into per-page results.
// Returns a map of page number → (media list, hasNextPage).
func parseBatchMediaResponse(data []byte) (map[int]struct {
	Media       []map[string]interface{}
	HasNextPage bool
}, error) {
	var resp GraphQLResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if err := graphQLErrors(resp); err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return nil, fmt.Errorf("graphql response has no data")
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Data, &raw); err != nil {
		return nil, err
	}

	type pageResult struct {
		PageInfo struct {
			HasNextPage bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Media []map[string]interface{} `json:"media"`
	}

	results := make(map[int]struct {
		Media       []map[string]interface{}
		HasNextPage bool
	})

	for key, val := range raw {
		if len(key) < 2 || key[0] != 'p' {
			continue
		}
		pageNum, err := strconv.Atoi(key[1:])
		if err != nil {
			continue
		}
		var pr pageResult
		if err := json.Unmarshal(val, &pr); err != nil {
			continue
		}
		results[pageNum] = struct {
			Media       []map[string]interface{}
			HasNextPage bool
		}{Media: pr.Media, HasNextPage: pr.PageInfo.HasNextPage}
	}
	return results, nil
}

// DiscoveryItem carries the minimum data needed from phase 1 to decide which
// media IDs phase 2 should re-fetch with the full MEDIA_FIELDS projection.
type DiscoveryItem struct {
	ID        int
	UpdatedAt int64
}

// DiscoveryPageResult is the parsed result for a single Page(page:N) in the
// phase 1 discovery sweep.
type DiscoveryPageResult struct {
	Items       []DiscoveryItem
	HasNextPage bool
}

// parseBatchDiscoveryResponse parses an aliased discovery batch response keyed
// by p<page> into per-page DiscoveryPageResult values.
func parseBatchDiscoveryResponse(data []byte) (map[int]DiscoveryPageResult, error) {
	var resp GraphQLResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if err := graphQLErrors(resp); err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return nil, fmt.Errorf("graphql response has no data")
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Data, &raw); err != nil {
		return nil, err
	}

	type pageResult struct {
		PageInfo struct {
			HasNextPage bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Media []struct {
			ID        int   `json:"id"`
			UpdatedAt int64 `json:"updatedAt"`
		} `json:"media"`
	}

	results := make(map[int]DiscoveryPageResult)
	for key, val := range raw {
		if len(key) < 2 || key[0] != 'p' {
			continue
		}
		pageNum, err := strconv.Atoi(key[1:])
		if err != nil {
			continue
		}
		var pr pageResult
		if err := json.Unmarshal(val, &pr); err != nil {
			continue
		}
		items := make([]DiscoveryItem, 0, len(pr.Media))
		for _, m := range pr.Media {
			items = append(items, DiscoveryItem{ID: m.ID, UpdatedAt: m.UpdatedAt})
		}
		results[pageNum] = DiscoveryPageResult{Items: items, HasNextPage: pr.PageInfo.HasNextPage}
	}
	return results, nil
}

// parseMediaByIDResponse parses an aliased Page.media(id_in:[...]) batch into
// a map of anime ID → raw media map. IDs missing from the response are treated
// as deleted/private and are silently skipped by the caller.
func parseMediaByIDResponse(data []byte, ids []int) (map[int]map[string]interface{}, error) {
	var resp GraphQLResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if err := graphQLErrors(resp); err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return nil, fmt.Errorf("graphql response has no data")
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Data, &raw); err != nil {
		return nil, err
	}

	type pageResult struct {
		Media []map[string]interface{} `json:"media"`
	}

	results := make(map[int]map[string]interface{}, len(ids))
	for i := 0; i*MEDIA_IDS_PER_PAGE < len(ids); i++ {
		val, ok := raw[fmt.Sprintf("p%d", i)]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var pr pageResult
		if err := json.Unmarshal(val, &pr); err != nil {
			continue
		}
		for _, media := range pr.Media {
			if media == nil {
				continue
			}
			mediaID := 0
			if idVal, ok := media["id"].(float64); ok {
				mediaID = int(idVal)
			}
			if mediaID <= 0 {
				continue
			}
			results[mediaID] = media
		}
	}
	return results, nil
}

// parseBatchStaffPageResponse parses an aliased staff-page batch response.
//
// Returns (results-by-index, notFound-task-indices, error). notFoundIndices
// are tasks AniList confirmed are deleted/private — the caller must drop
// these silently rather than recording them as failures (otherwise the
// scrape pipeline retries deleted anime forever).
//
// When the response has Not Found errors AND not every alias was identified
// by location, returns an "adaptive batch" error so the caller's recursive
// splitting kicks in. Without that fallback, batches where AniList omitted
// or coalesced locations would silently lose data.
func parseBatchStaffPageResponse(data []byte, tasks []StaffPageTask) (map[int][]StaffEdge, map[int]struct{}, error) {
	var resp GraphQLResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, nil, err
	}
	notFoundIdx, hadNotFound, hardErr := anilisterr.NotFoundAliasIndices(resp.Errors, 1)
	if hardErr != nil {
		return nil, nil, hardErr
	}
	// Surface complexity errors via the existing helper for adaptive split.
	if err := graphQLErrors(resp); err != nil {
		return nil, nil, err
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return nil, nil, fmt.Errorf("graphql response has no data")
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.Data, &raw); err != nil {
		return nil, nil, err
	}

	notFoundSet := make(map[int]struct{}, len(notFoundIdx))
	for _, i := range notFoundIdx {
		if i >= 0 && i < len(tasks) {
			notFoundSet[i] = struct{}{}
		}
	}

	type staffPageResult struct {
		Staff struct {
			Edges []struct {
				Role string `json:"role"`
				Node struct {
					ID int `json:"id"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"staff"`
	}

	results := make(map[int][]StaffEdge, len(tasks))
	resolved := 0
	for i := range tasks {
		if _, bad := notFoundSet[i]; bad {
			// Treat as resolved: AniList gave us a definitive answer for
			// this task (the anime is gone). No edges, no failure.
			results[i] = nil
			resolved++
			continue
		}
		val, ok := raw[fmt.Sprintf("s%d", i)]
		if !ok || len(val) == 0 || string(val) == "null" {
			continue
		}
		var page staffPageResult
		if err := json.Unmarshal(val, &page); err != nil {
			continue
		}
		edges := make([]StaffEdge, 0, len(page.Staff.Edges))
		for _, edge := range page.Staff.Edges {
			edges = append(edges, StaffEdge{StaffID: edge.Node.ID, Role: edge.Role})
		}
		results[i] = edges
		resolved++
	}

	// If AniList returned Not Found errors AND we ended up resolving fewer
	// tasks than the batch size, the rest were nulled as collateral. Force
	// an adaptive split so they get retried in smaller batches that don't
	// share a fate with the bad alias.
	if hadNotFound && resolved < len(tasks) && len(tasks) > 1 {
		return nil, notFoundSet, fmt.Errorf("alias-null-out from Not Found error in batch (%d/%d resolved)", resolved, len(tasks))
	}
	return results, notFoundSet, nil
}

func nextStaffPageBatch(first StaffPageTask, tasks <-chan StaffPageTask) ([]StaffPageTask, bool) {
	batch := []StaffPageTask{first}
	for len(batch) < STAFF_PAGE_BATCH_SIZE {
		select {
		case task, ok := <-tasks:
			if !ok {
				return batch, false
			}
			batch = append(batch, task)
		default:
			return batch, true
		}
	}
	return batch, true
}

func splitInts(values []int) ([]int, []int) {
	mid := len(values) / 2
	return values[:mid], values[mid:]
}

func splitStaffPageTasks(values []StaffPageTask) ([]StaffPageTask, []StaffPageTask) {
	mid := len(values) / 2
	return values[:mid], values[mid:]
}

func fetchMediaPagesAdaptive(worker *proxy.Worker, pages []int, sort string, label string) (map[int]struct {
	Media       []map[string]interface{}
	HasNextPage bool
}, []int) {
	query := buildBatchMediaQuery(pages, sort)
	payload := GraphQLRequest{Query: query}

	var data []byte
	var fetchErr error
	for attempt := 0; attempt < 4; attempt++ {
		data, fetchErr = graphqlPostForAdaptiveFetch(worker, payload)
		if fetchErr == nil {
			break
		}
		if anilisterr.IsPageCapError(fetchErr) {
			break
		}
		if len(pages) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			break
		}
		backoff := time.Duration(1<<uint(attempt)) * time.Second
		fmt.Printf("[%s] pages %v attempt %d failed: %v, retry in %.1fs\n", label, pages, attempt+1, fetchErr, backoff.Seconds())
		adaptiveFetchSleep(backoff)
	}

	if fetchErr != nil {
		if anilisterr.IsPageCapError(fetchErr) {
			fmt.Printf("[%s] pages %v hit AniList page cap; treating as end-of-pagination\n", label, pages)
			signalStop()
			results := make(map[int]struct {
				Media       []map[string]interface{}
				HasNextPage bool
			}, len(pages))
			for _, p := range pages {
				results[p] = struct {
					Media       []map[string]interface{}
					HasNextPage bool
				}{HasNextPage: false}
			}
			return results, nil
		}
		if len(pages) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			left, right := splitInts(pages)
			fmt.Printf("[%s] pages %v failed with adaptive error (%v); retrying as %v and %v\n", label, pages, fetchErr, left, right)
			leftResults, leftFailed := fetchMediaPagesAdaptive(worker, left, sort, label)
			rightResults, rightFailed := fetchMediaPagesAdaptive(worker, right, sort, label)
			if leftResults == nil {
				leftResults = map[int]struct {
					Media       []map[string]interface{}
					HasNextPage bool
				}{}
			}
			for page, result := range rightResults {
				leftResults[page] = result
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, pages
	}

	results, parseErr := parseBatchMediaResponse(data)
	if parseErr != nil {
		if len(pages) > 1 && anilisterr.IsAdaptiveBatchError(parseErr) {
			left, right := splitInts(pages)
			fmt.Printf("[%s] pages %v parse failed with adaptive error (%v); retrying as %v and %v\n", label, pages, parseErr, left, right)
			leftResults, leftFailed := fetchMediaPagesAdaptive(worker, left, sort, label)
			rightResults, rightFailed := fetchMediaPagesAdaptive(worker, right, sort, label)
			if leftResults == nil {
				leftResults = map[int]struct {
					Media       []map[string]interface{}
					HasNextPage bool
				}{}
			}
			for page, result := range rightResults {
				leftResults[page] = result
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, pages
	}

	return results, nil
}

// fetchDiscoveryPagesAdaptive runs the phase 1 lightweight {id, updatedAt}
// sweep for a batch of page numbers, halving on complexity/timeout like
// fetchMediaPagesAdaptive. Returned map is keyed by page number; the failed
// slice is non-empty only for pages that could not be fetched as a singleton.
func fetchDiscoveryPagesAdaptive(worker *proxy.Worker, pages []int, label string) (map[int]DiscoveryPageResult, []int) {
	query := buildBatchDiscoveryQuery(pages)
	payload := GraphQLRequest{Query: query}

	var data []byte
	var fetchErr error
	for attempt := 0; attempt < 4; attempt++ {
		data, fetchErr = graphqlPostForAdaptiveFetch(worker, payload)
		if fetchErr == nil {
			break
		}
		if anilisterr.IsPageCapError(fetchErr) {
			break
		}
		if len(pages) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			break
		}
		backoff := time.Duration(1<<uint(attempt)) * time.Second
		fmt.Printf("[%s] discovery pages %v attempt %d failed: %v, retry in %.1fs\n", label, pages, attempt+1, fetchErr, backoff.Seconds())
		adaptiveFetchSleep(backoff)
	}

	if fetchErr != nil {
		if anilisterr.IsPageCapError(fetchErr) {
			fmt.Printf("[%s] discovery pages %v hit AniList page cap; treating as end-of-pagination\n", label, pages)
			results := make(map[int]DiscoveryPageResult, len(pages))
			for _, p := range pages {
				results[p] = DiscoveryPageResult{HasNextPage: false}
			}
			return results, nil
		}
		if len(pages) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			left, right := splitInts(pages)
			fmt.Printf("[%s] discovery pages %v failed with adaptive error (%v); retrying as %v and %v\n", label, pages, fetchErr, left, right)
			leftResults, leftFailed := fetchDiscoveryPagesAdaptive(worker, left, label)
			rightResults, rightFailed := fetchDiscoveryPagesAdaptive(worker, right, label)
			if leftResults == nil {
				leftResults = map[int]DiscoveryPageResult{}
			}
			for page, result := range rightResults {
				leftResults[page] = result
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, pages
	}

	results, parseErr := parseBatchDiscoveryResponse(data)
	if parseErr != nil {
		if len(pages) > 1 && anilisterr.IsAdaptiveBatchError(parseErr) {
			left, right := splitInts(pages)
			fmt.Printf("[%s] discovery pages %v parse failed with adaptive error (%v); retrying as %v and %v\n", label, pages, parseErr, left, right)
			leftResults, leftFailed := fetchDiscoveryPagesAdaptive(worker, left, label)
			rightResults, rightFailed := fetchDiscoveryPagesAdaptive(worker, right, label)
			if leftResults == nil {
				leftResults = map[int]DiscoveryPageResult{}
			}
			for page, result := range rightResults {
				leftResults[page] = result
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, pages
	}

	return results, nil
}

// fetchMediaByIDAdaptive fires aliased Page.media(id_in:[...]) queries for
// the given IDs, halving the chunk on complexity/timeout like the page-batch
// variants. Missing IDs (deleted/private) are not treated as failures — they
// simply won't appear in the returned map. The failed slice contains IDs that
// could not be fetched even as a singleton request.
func fetchMediaByIDAdaptive(worker *proxy.Worker, ids []int, label string) (map[int]map[string]interface{}, []int) {
	if len(ids) == 0 {
		return map[int]map[string]interface{}{}, nil
	}

	query := buildMediaByIDQuery(ids)
	payload := GraphQLRequest{Query: query}

	var data []byte
	var fetchErr error
	for attempt := 0; attempt < 4; attempt++ {
		data, fetchErr = graphqlPostForAdaptiveFetch(worker, payload)
		if fetchErr == nil {
			break
		}
		if len(ids) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			break
		}
		backoff := time.Duration(1<<uint(attempt)) * time.Second
		fmt.Printf("[%s] media-by-id-page %d ids attempt %d failed: %v, retry in %.1fs\n", label, len(ids), attempt+1, fetchErr, backoff.Seconds())
		adaptiveFetchSleep(backoff)
	}

	if fetchErr != nil {
		if len(ids) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			left, right := splitInts(ids)
			fmt.Printf("[%s] media-by-id-page %d ids failed with adaptive error (%v); retrying as %d and %d\n", label, len(ids), fetchErr, len(left), len(right))
			leftResults, leftFailed := fetchMediaByIDAdaptive(worker, left, label)
			rightResults, rightFailed := fetchMediaByIDAdaptive(worker, right, label)
			if leftResults == nil {
				leftResults = map[int]map[string]interface{}{}
			}
			for id, media := range rightResults {
				leftResults[id] = media
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, ids
	}

	results, parseErr := parseMediaByIDResponse(data, ids)
	if parseErr != nil {
		if len(ids) > 1 && anilisterr.IsAdaptiveBatchError(parseErr) {
			left, right := splitInts(ids)
			fmt.Printf("[%s] media-by-id-page %d ids parse failed with adaptive error (%v); retrying as %d and %d\n", label, len(ids), parseErr, len(left), len(right))
			leftResults, leftFailed := fetchMediaByIDAdaptive(worker, left, label)
			rightResults, rightFailed := fetchMediaByIDAdaptive(worker, right, label)
			if leftResults == nil {
				leftResults = map[int]map[string]interface{}{}
			}
			for id, media := range rightResults {
				leftResults[id] = media
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, ids
	}

	return results, nil
}

func fetchStaffPagesAdaptive(worker *proxy.Worker, tasks []StaffPageTask, label string) (map[StaffPageTask][]StaffEdge, []StaffPageTask) {
	query := buildBatchStaffPageQuery(tasks)
	payload := GraphQLRequest{Query: query}

	var data []byte
	var fetchErr error
	for attempt := 0; attempt < 4; attempt++ {
		data, fetchErr = graphqlPostForAdaptiveFetch(worker, payload)
		if fetchErr == nil {
			break
		}
		if len(tasks) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			break
		}
		adaptiveFetchSleep(time.Duration(1<<uint(attempt)) * time.Second)
	}

	if fetchErr != nil {
		if len(tasks) > 1 && anilisterr.IsAdaptiveBatchError(fetchErr) {
			left, right := splitStaffPageTasks(tasks)
			fmt.Printf("[%s] %d staff pages failed with adaptive error (%v); retrying as %d and %d\n", label, len(tasks), fetchErr, len(left), len(right))
			leftResults, leftFailed := fetchStaffPagesAdaptive(worker, left, label)
			rightResults, rightFailed := fetchStaffPagesAdaptive(worker, right, label)
			if leftResults == nil {
				leftResults = map[StaffPageTask][]StaffEdge{}
			}
			for task, edges := range rightResults {
				leftResults[task] = edges
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, tasks
	}

	byIndex, _, parseErr := parseBatchStaffPageResponse(data, tasks)
	if parseErr != nil {
		if len(tasks) > 1 && anilisterr.IsAdaptiveBatchError(parseErr) {
			left, right := splitStaffPageTasks(tasks)
			fmt.Printf("[%s] %d staff pages parse failed with adaptive error (%v); retrying as %d and %d\n", label, len(tasks), parseErr, len(left), len(right))
			leftResults, leftFailed := fetchStaffPagesAdaptive(worker, left, label)
			rightResults, rightFailed := fetchStaffPagesAdaptive(worker, right, label)
			if leftResults == nil {
				leftResults = map[StaffPageTask][]StaffEdge{}
			}
			for task, edges := range rightResults {
				leftResults[task] = edges
			}
			return leftResults, append(leftFailed, rightFailed...)
		}
		return nil, tasks
	}

	results := make(map[StaffPageTask][]StaffEdge, len(byIndex))
	var failed []StaffPageTask
	for i, task := range tasks {
		edges, ok := byIndex[i]
		if !ok {
			failed = append(failed, task)
			continue
		}
		results[task] = edges
	}
	return results, failed
}

// Media page worker - processes batches of pages from work queue
func mediaPageWorker(
	id int,
	worker *proxy.Worker,
	tasks <-chan MediaPageTask,
	mediaRows chan<- []string,
	edgeRows chan<- EdgeRow,
	relationRows chan<- RelationRow,
	staffPageTasks chan<- StaffPageTask,
	staffIDsFound chan<- int,
	dbMaxID int,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for task := range tasks {
		if isStopped() {
			continue // drain the channel
		}

		results, failedPages := fetchMediaPagesAdaptive(worker, task.Pages, "ID_DESC", fmt.Sprintf("worker-%d", id))
		if len(failedPages) > 0 {
			fmt.Printf("[worker-%d] pages %v FAILED after retries\n", id, task.Pages)
			for _, p := range failedPages {
				failureLogger.Log("MEDIA_PAGE page=%d", p)
				recordFailedPage(p)
			}
		}

		totalMedia := 0
		for _, r := range results {
			totalMedia += len(r.Media)
		}
		atomic.AddInt64(&phase1MediaScraped, int64(totalMedia))
		fmt.Printf("[worker-%d] fetched pages %v (%d media)\n", id, task.Pages, totalMedia)

		// Process pages in order so we hit dbMaxID boundary correctly
		shouldStop := false
		for _, page := range task.Pages {
			pr, ok := results[page]
			if !ok {
				continue
			}

			if processMediaItems(pr.Media, mediaRows, edgeRows, relationRows, staffPageTasks, staffIDsFound, dbMaxID) {
				fmt.Printf("[worker-%d] Hit DB max ID %d on page %d, signaling stop\n", id, dbMaxID, page)
				shouldStop = true
				break
			}

			if !pr.HasNextPage || len(pr.Media) == 0 {
				fmt.Printf("[worker-%d] Reached last page (page %d), signaling stop\n", id, page)
				signalStop()
				shouldStop = true
				break
			}
		}

		if shouldStop {
			break
		}
	}
}

// Staff page worker - fetches additional staff pages for media with >25 staff
func staffPageWorker(
	id int,
	worker *proxy.Worker,
	tasks <-chan StaffPageTask,
	edgeRows chan<- EdgeRow,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for first := range tasks {
		batch, keepGoing := nextStaffPageBatch(first, tasks)
		results, failedTasks := fetchStaffPagesAdaptive(worker, batch, fmt.Sprintf("staff-worker-%d", id))
		if len(failedTasks) > 0 {
			fmt.Printf("[staff-worker-%d] staff page batch of %d FAILED\n", id, len(batch))
			for _, task := range failedTasks {
				failureLogger.Log("STAFF_PAGE media=%d page=%d", task.AnimeID, task.Page)
				recordFailedStaffPage(task.AnimeID, task.Page)
			}
		}

		for _, task := range batch {
			edges := results[task]
			for _, edge := range edges {
				edgeRows <- EdgeRow{AnimeID: task.AnimeID, StaffID: edge.StaffID, Role: edge.Role}
			}
		}
		if !keepGoing {
			return
		}
	}
}

// Staff batch worker - fetches staff details in batches
func staffBatchWorker(
	id int,
	worker *proxy.Worker,
	tasks <-chan StaffBatchTask,
	staffRows chan<- []string,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for task := range tasks {
		// AniList nulls every alias's data when any one alias 404s. We
		// iteratively prune Not Found ids (identified via error.locations)
		// and retry the batch as a whole, instead of falling into
		// per-id queries on every batch that contains a deleted staff.
		// Capped at maxStaffBatchPrunes to bound work.
		const maxStaffBatchPrunes = 6
		remaining := append([]int(nil), task.StaffIDs...)
		fetchedCount := 0
		batchFailed := false
		var lastErr error
		converged := false

		for prune := 0; prune <= maxStaffBatchPrunes; prune++ {
			if len(remaining) == 0 {
				converged = true
				break
			}
			query := buildStaffBatchQuery(remaining)
			payload := GraphQLRequest{Query: query}

			var data []byte
			var err error
			for attempt := 0; attempt < 4; attempt++ {
				data, err = graphqlPost(worker, payload)
				if err == nil {
					break
				}
				time.Sleep(time.Duration(1<<uint(attempt)) * time.Second)
			}
			if err != nil {
				lastErr = err
				batchFailed = true
				break
			}

			var resp GraphQLResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				lastErr = err
				batchFailed = true
				break
			}
			notFoundIdx, hadNotFound, hardErr := anilisterr.NotFoundAliasIndices(resp.Errors, 1)
			if hardErr != nil {
				lastErr = hardErr
				batchFailed = true
				break
			}
			if err := graphQLErrors(resp); err != nil {
				lastErr = err
				batchFailed = true
				break
			}

			if !hadNotFound {
				// Clean response — emit rows.
				var result map[string]interface{}
				if err := json.Unmarshal(resp.Data, &result); err != nil {
					lastErr = err
					batchFailed = true
					break
				}
				for _, s := range result {
					if staff, ok := s.(map[string]interface{}); ok && staff != nil {
						staffRows <- buildStaffRow(staff)
						fetchedCount++
					}
				}
				converged = true
				break
			}

			// Prune Not Found indices and retry. Don't trust partial data
			// from this response — sibling aliases may have been nulled
			// out as collateral damage.
			notFoundSet := make(map[int]struct{}, len(notFoundIdx))
			for _, i := range notFoundIdx {
				if i >= 0 && i < len(remaining) {
					notFoundSet[i] = struct{}{}
				}
			}
			next := remaining[:0]
			for i, sid := range remaining {
				if _, bad := notFoundSet[i]; bad {
					failureLogger.Log("STAFF_BATCH id=%d not found (likely deleted)", sid)
					continue
				}
				next = append(next, sid)
			}
			if len(next) == len(remaining) {
				// No progress — locations didn't map. Bail to per-id fallback.
				lastErr = fmt.Errorf("alias-null-out with no resolvable indices")
				batchFailed = true
				break
			}
			remaining = next
		}

		if converged && !batchFailed {
			fmt.Printf("[staff-batch-%d] fetched %d/%d staff\n", id, fetchedCount, len(task.StaffIDs))
			continue
		}

		if batchFailed {
			fmt.Printf("[staff-batch-%d] batch FAILED (%v), trying individually\n", id, lastErr)
			failureLogger.Log("STAFF_BATCH ids=%v failed (%v), trying individually", task.StaffIDs, lastErr)
			// Fallback to individual queries. Skip ids we already
			// confirmed are Not Found during the batch-prune loop —
			// they're definitively deleted, no point burning a request.
			alreadyDropped := map[int]bool{}
			for _, sid := range task.StaffIDs {
				stillRemaining := false
				for _, r := range remaining {
					if r == sid {
						stillRemaining = true
						break
					}
				}
				if !stillRemaining {
					alreadyDropped[sid] = true
				}
			}
			for _, staffID := range task.StaffIDs {
				if alreadyDropped[staffID] {
					continue
				}
				individualQuery := buildStaffIndividualQuery(staffID)
				payload := GraphQLRequest{Query: individualQuery}

				var (
					data []byte
					err  error
				)
				for attempt := 0; attempt < 2; attempt++ {
					data, err = graphqlPost(worker, payload)
					if err == nil {
						break
					}
					time.Sleep(time.Second)
				}

				if err != nil {
					failureLogger.Log("STAFF_INDIVIDUAL id=%d error=%v", staffID, err)
					continue
				}

				var resp GraphQLResponse
				if err := json.Unmarshal(data, &resp); err != nil {
					continue
				}
				if err := graphQLErrors(resp); err != nil {
					failureLogger.Log("STAFF_INDIVIDUAL id=%d graphql_error=%v", staffID, err)
					continue
				}

				var result struct {
					Staff map[string]interface{} `json:"Staff"`
				}
				if err := json.Unmarshal(resp.Data, &result); err != nil {
					continue
				}

				if result.Staff != nil {
					staffRows <- buildStaffRow(result.Staff)
				} else {
					failureLogger.Log("STAFF_INDIVIDUAL id=%d not found (likely deleted)", staffID)
				}
			}
			continue
		}
	}
}

// buildStaffBatchQuery emits each alias on its own line so that a Not Found
// error's `location.line` maps to a 0-based index via `(line - 2)`. See the
// comment on buildBatchStaffPageQuery for why this matters.
func buildStaffBatchQuery(staffIDs []int) string {
	const fields = `id name { full native alternative } languageV2 image { large medium } description primaryOccupations gender dateOfBirth { year month day } dateOfDeath { year month day } age yearsActive homeTown bloodType`

	var b strings.Builder
	b.WriteString("{\n")
	for i, sid := range staffIDs {
		fmt.Fprintf(&b, "  s%d: Staff(id: %d) { %s }\n", i, sid, fields)
	}
	b.WriteString("}")
	return b.String()
}

func buildStaffIndividualQuery(staffID int) string {
	return fmt.Sprintf("{ Staff(id: %d) { id name { full native alternative } languageV2 image { large medium } description primaryOccupations gender dateOfBirth { year month day } dateOfDeath { year month day } age yearsActive homeTown bloodType } }", staffID)
}

func buildMediaRow(a map[string]interface{}) []string {
	getString := func(key string) string {
		if v, ok := a[key].(string); ok {
			return v
		}
		return ""
	}

	getNestedString := func(parent, child string) string {
		if p, ok := a[parent].(map[string]interface{}); ok {
			if v, ok := p[child].(string); ok {
				return v
			}
		}
		return ""
	}

	getInt := func(key string) string {
		if v, ok := a[key].(float64); ok {
			return strconv.Itoa(int(v))
		}
		return ""
	}

	getBool := func(key string) string {
		if v, ok := a[key].(bool); ok {
			if v {
				return "1"
			}
			return "0"
		}
		return "0"
	}

	joinArray := func(key string) string {
		if arr, ok := a[key].([]interface{}); ok {
			var strs []string
			for _, v := range arr {
				if s, ok := v.(string); ok {
					strs = append(strs, s)
				}
			}
			return strings.Join(strs, "|")
		}
		return ""
	}

	// Tags as JSON
	tagsJSON := "[]"
	if tags, ok := a["tags"].([]interface{}); ok {
		var tagList []map[string]interface{}
		for _, t := range tags {
			if tag, ok := t.(map[string]interface{}); ok {
				if name, ok := tag["name"].(string); ok && name != "" {
					tagList = append(tagList, tag)
				}
			}
		}
		if len(tagList) > 0 {
			if b, err := json.Marshal(tagList); err == nil {
				tagsJSON = string(b)
			}
		}
	}

	// Studios
	studiosStr := ""
	if studios, ok := a["studios"].(map[string]interface{}); ok {
		if edges, ok := studios["edges"].([]interface{}); ok {
			var parts []string
			for _, e := range edges {
				if edge, ok := e.(map[string]interface{}); ok {
					if node, ok := edge["node"].(map[string]interface{}); ok {
						studioID := ""
						studioName := ""
						isMain := "0"

						if idVal, ok := node["id"].(float64); ok {
							studioID = strconv.Itoa(int(idVal))
						}
						if name, ok := node["name"].(string); ok {
							studioName = name
						}
						if main, ok := edge["isMain"].(bool); ok && main {
							isMain = "1"
						}

						parts = append(parts, fmt.Sprintf("%s:%s:%s", studioID, studioName, isMain))
					}
				}
			}
			studiosStr = strings.Join(parts, "|")
		}
	}

	// Rankings as JSON
	rankingsJSON := "[]"
	if rankings, ok := a["rankings"].([]interface{}); ok && len(rankings) > 0 {
		if b, err := json.Marshal(rankings); err == nil {
			rankingsJSON = string(b)
		}
	}

	// Score distribution as JSON
	scoreDistJSON := "[]"
	if stats, ok := a["stats"].(map[string]interface{}); ok {
		if scoreDist, ok := stats["scoreDistribution"].([]interface{}); ok && len(scoreDist) > 0 {
			if b, err := json.Marshal(scoreDist); err == nil {
				scoreDistJSON = string(b)
			}
		}
	}

	getNestedInt := func(parent, child string) string {
		if p, ok := a[parent].(map[string]interface{}); ok {
			if v, ok := p[child].(float64); ok {
				return strconv.Itoa(int(v))
			}
		}
		return ""
	}

	return []string{
		getInt("id"),
		getNestedString("title", "romaji"),
		getNestedString("title", "english"),
		getNestedString("title", "native"),
		getString("type"),
		getString("format"),
		getString("status"),
		getString("description"),
		getString("season"),
		getInt("seasonYear"),
		getNestedInt("startDate", "year"),
		getNestedInt("startDate", "month"),
		getNestedInt("startDate", "day"),
		getNestedInt("endDate", "year"),
		getNestedInt("endDate", "month"),
		getNestedInt("endDate", "day"),
		getInt("episodes"),
		getInt("duration"),
		getInt("chapters"),
		getInt("volumes"),
		getString("countryOfOrigin"),
		getString("source"),
		getInt("updatedAt"),
		getNestedString("coverImage", "extraLarge"),
		getNestedString("coverImage", "large"),
		getNestedString("coverImage", "medium"),
		getNestedString("coverImage", "color"),
		getString("bannerImage"),
		getNestedString("trailer", "id"),
		getNestedString("trailer", "site"),
		getNestedString("trailer", "thumbnail"),
		joinArray("genres"),
		joinArray("synonyms"),
		tagsJSON,
		getInt("averageScore"),
		getInt("meanScore"),
		getInt("popularity"),
		getInt("favourites"),
		getBool("isLicensed"),
		getString("siteUrl"),
		rankingsJSON,
		scoreDistJSON,
		getBool("isAdult"),
		studiosStr,
	}
}

func buildStaffRow(s map[string]interface{}) []string {
	getString := func(key string) string {
		if v, ok := s[key].(string); ok {
			return v
		}
		return ""
	}

	getNestedString := func(parent, child string) string {
		if p, ok := s[parent].(map[string]interface{}); ok {
			if v, ok := p[child].(string); ok {
				return v
			}
		}
		return ""
	}

	getInt := func(key string) string {
		if v, ok := s[key].(float64); ok {
			return strconv.Itoa(int(v))
		}
		return ""
	}

	getNestedInt := func(parent, child string) string {
		if p, ok := s[parent].(map[string]interface{}); ok {
			if v, ok := p[child].(float64); ok {
				return strconv.Itoa(int(v))
			}
		}
		return ""
	}

	joinArray := func(key string) string {
		if arr, ok := s[key].([]interface{}); ok {
			var strs []string
			for _, v := range arr {
				if str, ok := v.(string); ok {
					strs = append(strs, str)
				} else if num, ok := v.(float64); ok {
					strs = append(strs, strconv.Itoa(int(num)))
				}
			}
			return strings.Join(strs, "|")
		}
		return ""
	}

	joinNestedArray := func(parent, child string) string {
		if p, ok := s[parent].(map[string]interface{}); ok {
			if arr, ok := p[child].([]interface{}); ok {
				var strs []string
				for _, v := range arr {
					if str, ok := v.(string); ok {
						strs = append(strs, str)
					}
				}
				return strings.Join(strs, "|")
			}
		}
		return ""
	}

	return []string{
		getInt("id"),
		getNestedString("name", "full"),
		getNestedString("name", "native"),
		getString("languageV2"),
		getNestedString("image", "large"),
		getNestedString("image", "medium"),
		getString("description"),
		joinArray("primaryOccupations"),
		getString("gender"),
		getNestedInt("dateOfBirth", "year"),
		getNestedInt("dateOfBirth", "month"),
		getNestedInt("dateOfBirth", "day"),
		getNestedInt("dateOfDeath", "year"),
		getNestedInt("dateOfDeath", "month"),
		getNestedInt("dateOfDeath", "day"),
		getInt("age"),
		joinArray("yearsActive"),
		getString("homeTown"),
		getString("bloodType"),
		joinNestedArray("name", "alternative"),
	}
}

// CSV writer - streams data directly to file (memory efficient)
func csvWriter(filename string, header []string, dataChan <-chan []string, wg *sync.WaitGroup) {
	defer wg.Done()

	file, err := os.Create(filename)
	if err != nil {
		panic(err)
	}
	defer func() { _ = file.Close() }()

	writer := csv.NewWriter(file)
	defer writer.Flush()

	_ = writer.Write(header)

	rowCount := 0
	for row := range dataChan {
		_ = writer.Write(row)
		rowCount++
	}
	fmt.Printf("[csv-writer] %s: Wrote %d rows\n", filename, rowCount)
}

// Read unique staff IDs from already-written edges CSV
func readUniqueStaffIDs(filename string) []int {
	file, err := os.Open(filename)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()

	reader := csv.NewReader(file)
	records, _ := reader.ReadAll()

	seen := make(map[int]bool)
	var ids []int

	for i, record := range records {
		if i == 0 { // skip header
			continue
		}
		if len(record) >= 2 {
			if id, err := strconv.Atoi(record[1]); err == nil {
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
	}

	return ids
}

// Retry failed media pages at the end (batched, using processMediaItems)
func retryFailedMediaPages(
	workers []*proxy.Worker,
	mediaRows chan<- []string,
	edgeRows chan<- EdgeRow,
	relationRows chan<- RelationRow,
	staffPageTasks chan<- StaffPageTask,
	dbMaxID int,
) int {
	failedPages.mu.Lock()
	pagesToRetry := make([]int, len(failedPages.pages))
	copy(pagesToRetry, failedPages.pages)
	failedPages.pages = nil // Clear for tracking permanent failures
	failedPages.mu.Unlock()

	if len(pagesToRetry) == 0 {
		return 0
	}

	fmt.Printf("\n[retry] Retrying %d failed media pages individually...\n", len(pagesToRetry))
	successCount := 0

	for i, page := range pagesToRetry {
		worker := workers[i%len(workers)]

		query := buildBatchMediaQuery([]int{page}, "ID_DESC")
		payload := GraphQLRequest{Query: query}

		var data []byte
		var err error
		for attempt := 0; attempt < 4; attempt++ {
			data, err = graphqlPost(worker, payload)
			if err == nil {
				break
			}
			backoff := time.Duration(1<<uint(attempt)) * time.Second
			fmt.Printf("[retry] page %d attempt %d failed: %v, retry in %.1fs\n", page, attempt+1, err, backoff.Seconds())
			time.Sleep(backoff)
		}

		if err != nil {
			fmt.Printf("[retry] page %d FAILED permanently\n", page)
			failureLogger.Log("MEDIA_PAGE_RETRY page=%d error=%v", page, err)
			recordFailedPage(page)
			continue
		}

		results, parseErr := parseBatchMediaResponse(data)
		if parseErr != nil {
			fmt.Printf("[retry] page %d parse error: %v\n", page, parseErr)
			recordFailedPage(page)
			continue
		}

		pr, ok := results[page]
		if !ok {
			recordFailedPage(page)
			continue
		}
		fmt.Printf("[retry] page %d succeeded (%d media)\n", page, len(pr.Media))
		successCount++
		processMediaItems(pr.Media, mediaRows, edgeRows, relationRows, staffPageTasks, nil, dbMaxID)
	}

	fmt.Printf("[retry] Media page retry complete: %d/%d succeeded\n", successCount, len(pagesToRetry))
	return successCount
}

// Retry failed staff pages at the end
func retryFailedStaffPages(
	workers []*proxy.Worker,
	edgeRows chan<- EdgeRow,
) int {
	failedStaffPages.mu.Lock()
	pagesToRetry := make([]StaffPageTask, len(failedStaffPages.pages))
	copy(pagesToRetry, failedStaffPages.pages)
	failedStaffPages.pages = nil // Clear for tracking permanent failures
	failedStaffPages.mu.Unlock()

	if len(pagesToRetry) == 0 {
		return 0
	}

	fmt.Printf("\n[retry] Retrying %d failed staff pages...\n", len(pagesToRetry))
	successCount := 0

	for i, task := range pagesToRetry {
		worker := workers[i%len(workers)]

		var data []byte
		var err error

		for attempt := 0; attempt < 4; attempt++ {
			payload := GraphQLRequest{
				Query: STAFF_PAGE_QUERY,
				Variables: map[string]interface{}{
					"id":      task.AnimeID,
					"page":    task.Page,
					"perPage": 25,
				},
			}

			data, err = graphqlPost(worker, payload)
			if err == nil {
				break
			}

			backoff := time.Duration(1<<uint(attempt)) * time.Second
			time.Sleep(backoff)
		}

		if err != nil {
			fmt.Printf("[retry] staff page media=%d page=%d FAILED permanently\n", task.AnimeID, task.Page)
			failureLogger.Log("STAFF_PAGE_RETRY media=%d page=%d error=%v", task.AnimeID, task.Page, err)
			recordFailedStaffPage(task.AnimeID, task.Page) // Record as permanently failed
			continue
		}

		var resp GraphQLResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			failureLogger.Log("STAFF_PAGE_RETRY_PARSE media=%d page=%d error=%v", task.AnimeID, task.Page, err)
			recordFailedStaffPage(task.AnimeID, task.Page)
			continue
		}
		if err := graphQLErrors(resp); err != nil {
			failureLogger.Log("STAFF_PAGE_RETRY_GRAPHQL media=%d page=%d error=%v", task.AnimeID, task.Page, err)
			recordFailedStaffPage(task.AnimeID, task.Page)
			continue
		}

		var result struct {
			Media struct {
				Staff struct {
					Edges []map[string]interface{} `json:"edges"`
				} `json:"staff"`
			} `json:"Media"`
		}

		if err := json.Unmarshal(resp.Data, &result); err != nil {
			failureLogger.Log("STAFF_PAGE_RETRY_DATA media=%d page=%d error=%v", task.AnimeID, task.Page, err)
			recordFailedStaffPage(task.AnimeID, task.Page)
			continue
		}

		edgeCount := 0
		for _, edge := range result.Media.Staff.Edges {
			if node, ok := edge["node"].(map[string]interface{}); ok {
				if staffID, ok := node["id"].(float64); ok {
					sid := int(staffID)
					role := ""
					if r, ok := edge["role"].(string); ok {
						role = r
					}
					edgeRows <- EdgeRow{AnimeID: task.AnimeID, StaffID: sid, Role: role}
					edgeCount++
				}
			}
		}

		fmt.Printf("[retry] staff page media=%d page=%d succeeded (%d edges)\n", task.AnimeID, task.Page, edgeCount)
		successCount++
	}

	fmt.Printf("[retry] Staff page retry complete: %d/%d succeeded\n", successCount, len(pagesToRetry))
	return successCount
}

func main() {
	// Parse command line flags
	maxID := flag.Int("max-id", 0, "Maximum anilist ID currently in database")
	outDir := flag.String("output-dir", ".", "Directory to write output CSV files")
	updatedSince := flag.Int64("updated-since", -1, "Unix timestamp; re-scrape anime updated after this time (0=full baseline, -1=skip)")
	flag.Parse()

	outputDir = *outDir

	fmt.Printf("[init] Starting incremental scrape\n")
	fmt.Printf("[init] DB max ID: %d\n", *maxID)
	fmt.Printf("[init] Output directory: %s\n", outputDir)

	dbMaxID := *maxID
	if dbMaxID == 0 {
		fmt.Println("[init] max-id=0 detected - will scrape ALL media (fresh database)")
	}

	globalStats = proxy.NewStats()

	// Initialize failure logger
	var err error
	failureLogger, err = NewFailureLogger(outputDir + "/" + FAILED_PAGES_FILE)
	if err != nil {
		fmt.Printf("[ERROR] Could not create failure log: %v\n", err)
	}
	defer failureLogger.Close()

	// Build proxy workers
	interval := time.Duration(MIN_SECONDS_PER_PROXY * float64(time.Second))
	workers := proxy.BuildWorkers(EXAMPLE_PROXY, PROXY_PORT_START, PROXY_PORT_END, interval)
	fmt.Printf("[init] Using %d proxies\n", len(workers))

	// Start stats reporter
	stopStats := make(chan bool)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		// Systemic-failure watchdog: once we have a representative sample of
		// requests, if the bulk are failing, treat it as an AniList-side
		// breakage (new auth requirement, renamed field, the recent
		// page-cap, etc.) and abort early instead of grinding through 30
		// minutes of doomed retries. Fires at most once per run.
		//
		// The min-request count is intentionally generous because adaptive
		// batch retries inflate globalStats — a single bad page can split
		// into multiple recorded failures — and we want a real sample
		// before drawing conclusions. Stops checking after Phase 1 because
		// signalStop() only signals Phase 1 readers and the cumulative
		// counters would otherwise carry Phase 1's transient errors into
		// later phases' ratios.
		const watchdogMinRequests int64 = 200
		const watchdogFailureRatio = 0.80
		watchdogFired := false
		for {
			select {
			case <-ticker.C:
				intervalReqs, intervalRate := globalStats.GetIntervalStats()
				total, success, failed, avgRate := globalStats.GetStats()
				fmt.Printf("\n[STATS] Interval: %d reqs (%.1f req/s) | Total: %d reqs (%.1f req/s avg) | Success: %d | Failed: %d\n\n",
					intervalReqs, intervalRate, total, avgRate, success, failed)

				if !watchdogFired && atomic.LoadInt32(&phase1Done) == 0 && total >= watchdogMinRequests && float64(failed)/float64(total) >= watchdogFailureRatio {
					watchdogFired = true
					fmt.Printf("\n[WATCHDOG] %d/%d requests failed (%.0f%%) — aborting Phase 1 early. This usually means AniList changed something (auth, schema, page cap, etc). Check failed_pages.txt for the error pattern.\n\n",
						failed, total, 100*float64(failed)/float64(total))
					signalStop()
				}
			case <-stopStats:
				return
			}
		}
	}()

	// Channels
	mediaPageTasks := make(chan MediaPageTask, 1000)
	staffPageTasks := make(chan StaffPageTask, 5000)
	staffBatchTasks := make(chan StaffBatchTask, 500)

	mediaDataChan := make(chan []string, 1000)
	edgeDataChan := make(chan []string, 2000)
	relationsDataChan := make(chan []string, 2000)
	staffDataChan := make(chan []string, 1000)

	edgeChan := make(chan EdgeRow, 2000)
	relationsChan := make(chan RelationRow, 2000)

	// Start streaming CSV writers (memory efficient - writes directly to disk)
	var writerWg sync.WaitGroup
	writerWg.Add(4)

	mediaHeader := []string{"id", "title_romaji", "title_english", "title_native", "type", "format", "status", "description", "season", "seasonYear", "startDate_year", "startDate_month", "startDate_day", "endDate_year", "endDate_month", "endDate_day", "episodes", "duration", "chapters", "volumes", "countryOfOrigin", "source", "updatedAt", "coverImage_extraLarge", "coverImage_large", "coverImage_medium", "coverImage_color", "bannerImage", "trailer_id", "trailer_site", "trailer_thumbnail", "genres", "synonyms", "tags", "averageScore", "meanScore", "popularity", "favourites", "isLicensed", "siteUrl", "rankings", "scoreDistribution", "isAdult", "studios"}
	staffHeader := []string{"id", "name_full", "name_native", "languageV2", "image_large", "image_medium", "description", "primaryOccupations", "gender", "dateOfBirth_year", "dateOfBirth_month", "dateOfBirth_day", "dateOfDeath_year", "dateOfDeath_month", "dateOfDeath_day", "age", "yearsActive", "homeTown", "bloodType", "alternativeNames"}
	edgeHeader := []string{"mediaId", "staffId", "role"}
	relationsHeader := []string{"mediaId", "relatedMediaId", "relationType", "relatedType", "relatedFormat", "relatedTitle"}

	go csvWriter(outputDir+"/"+MEDIA_DELTA_CSV, mediaHeader, mediaDataChan, &writerWg)
	go csvWriter(outputDir+"/"+STAFF_DELTA_CSV, staffHeader, staffDataChan, &writerWg)
	go csvWriter(outputDir+"/"+EDGE_DELTA_CSV, edgeHeader, edgeDataChan, &writerWg)
	go csvWriter(outputDir+"/"+RELATIONS_DELTA_CSV, relationsHeader, relationsDataChan, &writerWg)

	// Edge collector - transforms EdgeRow to []string and forwards to CSV writer
	go func() {
		edgeCount := 0
		for edge := range edgeChan {
			edgeDataChan <- []string{strconv.Itoa(edge.AnimeID), strconv.Itoa(edge.StaffID), edge.Role}
			edgeCount++
		}
		fmt.Printf("[edge-collector] Transformed %d edges total\n", edgeCount)
		close(edgeDataChan)
	}()

	// Relations collector - transforms RelationRow to []string and forwards to CSV writer
	go func() {
		relationsCount := 0
		for relation := range relationsChan {
			relationsDataChan <- []string{
				strconv.Itoa(relation.MediaID),
				strconv.Itoa(relation.RelatedMediaID),
				relation.RelationType,
				relation.RelatedType,
				relation.RelatedFormat,
				relation.RelatedTitle,
			}
			relationsCount++
		}
		fmt.Printf("[relations-collector] Transformed %d relations total\n", relationsCount)
		close(relationsDataChan)
	}()

	// Start worker pools (one goroutine per proxy)
	var mediaWg sync.WaitGroup
	var staffPageWg sync.WaitGroup
	var staffBatchWg sync.WaitGroup

	for i, worker := range workers {
		mediaWg.Add(1)
		go mediaPageWorker(i, worker, mediaPageTasks, mediaDataChan, edgeChan, relationsChan, staffPageTasks, nil, dbMaxID, &mediaWg)

		staffPageWg.Add(1)
		go staffPageWorker(i, worker, staffPageTasks, edgeChan, &staffPageWg)

		staffBatchWg.Add(1)
		go staffBatchWorker(i, worker, staffBatchTasks, staffDataChan, &staffBatchWg)
	}

	// Phase 1: Fetch all media pages
	fmt.Println("[main] Starting media fetch...")
	startTime := time.Now()

	// Queue media page batches dynamically until we hit the end
	go func() {
		page := 1
		lookAhead := 10 // Number of batch tasks to queue ahead
		fmt.Printf("[main] Starting dynamic pagination (%d pages/batch, will stop when we hit DB max ID, last page, or page %d cap)\n", PAGES_PER_BATCH, MAX_PAGE)

		for {
			for i := 0; i < lookAhead; i++ {
				select {
				case <-stopSignal:
					fmt.Printf("[main] Stop signal received, queued up to page %d\n", page-1)
					close(mediaPageTasks)
					return
				default:
					if page > MAX_PAGE {
						fmt.Printf("[main] Reached AniList page cap (%d) without hitting DB max ID; stopping Phase 1 dispatch\n", MAX_PAGE)
						signalStop()
						close(mediaPageTasks)
						return
					}
					batch := make([]int, 0, PAGES_PER_BATCH)
					for j := 0; j < PAGES_PER_BATCH && page <= MAX_PAGE; j++ {
						batch = append(batch, page)
						page++
					}
					if len(batch) > 0 {
						mediaPageTasks <- MediaPageTask{Pages: batch}
					}
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()

	// Wait for media workers
	mediaWg.Wait()
	atomic.StoreInt32(&phase1Done, 1)

	// Retry failed media pages before closing channels
	retryFailedMediaPages(workers, mediaDataChan, edgeChan, relationsChan, staffPageTasks, dbMaxID)

	close(staffPageTasks)
	close(mediaDataChan)
	close(relationsChan)

	// Wait for staff page workers
	staffPageWg.Wait()

	// Retry failed staff pages before closing edge channel
	retryFailedStaffPages(workers, edgeChan)

	close(edgeChan)

	elapsed := time.Since(startTime)
	fmt.Printf("[main] Media fetch complete in %.1fs\n", elapsed.Seconds())

	// Phase 2: Read unique staff IDs from edges CSV (already written to disk)
	fmt.Println("[main] Extracting unique staff IDs from edges file...")
	edgeFilePath := outputDir + "/" + EDGE_DELTA_CSV
	staffIDs := readUniqueStaffIDs(edgeFilePath)
	fmt.Printf("[main] Found %d unique staff\n", len(staffIDs))

	// Phase 3: Fetch staff in batches
	fmt.Println("[main] Starting staff fetch...")
	go func() {
		for i := 0; i < len(staffIDs); i += STAFF_BATCH_SIZE {
			end := min(i+STAFF_BATCH_SIZE, len(staffIDs))
			staffBatchTasks <- StaffBatchTask{StaffIDs: staffIDs[i:end]}
		}
		close(staffBatchTasks)
	}()

	staffBatchWg.Wait()
	close(staffDataChan)

	// Wait for CSV writers to finish
	writerWg.Wait()

	// Stop stats reporter
	stopStats <- true

	// Write changed staff IDs file
	changedFile, _ := os.Create(outputDir + "/" + CHANGED_STAFF_IDS_FILE)
	for _, sid := range staffIDs {
		_, _ = fmt.Fprintf(changedFile, "%d\n", sid)
	}
	_ = changedFile.Close()

	totalElapsed := time.Since(startTime)

	// Check for failed pages
	failedPages.mu.Lock()
	numFailedPages := len(failedPages.pages)
	failedPagesList := make([]int, len(failedPages.pages))
	copy(failedPagesList, failedPages.pages)
	failedPages.mu.Unlock()

	// Check for failed staff pages
	failedStaffPages.mu.Lock()
	numFailedStaffPages := len(failedStaffPages.pages)
	failedStaffPages.mu.Unlock()

	// Final stats
	total, success, failed, avgRate := globalStats.GetStats()
	fmt.Print("\n" + strings.Repeat("=", 70) + "\n")
	fmt.Printf("[FINAL STATS]\n")
	fmt.Printf("  Total runtime:    %.1fs\n", totalElapsed.Seconds())
	fmt.Printf("  Total requests:   %d\n", total)
	fmt.Printf("  Successful:       %d\n", success)
	fmt.Printf("  Failed:           %d\n", failed)
	fmt.Printf("  Average rate:     %.2f req/s\n", avgRate)
	fmt.Printf("  Proxies used:     %d\n", len(workers))
	fmt.Printf("  Theoretical max:  %.1f req/s (30 req/min per proxy)\n", float64(len(workers))*0.5)
	fmt.Printf("  Efficiency:       %.1f%%\n", (avgRate/(float64(len(workers))*0.5))*100)
	if numFailedPages > 0 {
		fmt.Printf("  FAILED MEDIA PAGES:  %d (see %s)\n", numFailedPages, FAILED_PAGES_FILE)
	}
	if numFailedStaffPages > 0 {
		fmt.Printf("  FAILED STAFF PAGES:  %d (see %s)\n", numFailedStaffPages, FAILED_PAGES_FILE)
	}
	fmt.Print(strings.Repeat("=", 70) + "\n\n")

	if numFailedPages > 0 {
		fmt.Printf("[WARNING] %d media pages failed after retries: %v\n", numFailedPages, failedPagesList)
		fmt.Printf("          These pages are logged in %s\n", outputDir+"/"+FAILED_PAGES_FILE)
		fmt.Printf("          You may want to re-run the scraper or manually check these pages.\n\n")
	}

	if numFailedStaffPages > 0 {
		fmt.Printf("[WARNING] %d staff pages failed after retries (logged in %s)\n\n", numFailedStaffPages, outputDir+"/"+FAILED_PAGES_FILE)
	}

	initialFailures := numFailedPages + numFailedStaffPages
	if *updatedSince >= 0 && initialFailures > 0 {
		// Threshold mirrors Phase 2's proportional rule (max(10, items/1000)) so
		// the pipeline doesn't abort over a small absolute number of transient
		// errors when the scraped corpus is large.
		phase1Items := atomic.LoadInt64(&phase1MediaScraped)
		maxTolerable := max(int64(10), phase1Items/1000)
		if int64(initialFailures) > maxTolerable {
			// Phase 2 (UPDATED_AT_DESC sweep) is the actual delta source and
			// can run independently. Log loudly but continue — losing the
			// whole day's delta over a Phase 1 hiccup is worse than scraping
			// the failures' new IDs on the next run when they fall back into
			// Phase 2's window.
			fmt.Printf("[WARNING] Initial incremental pass had %d permanent failures (threshold: %d, items: %d) — continuing to update-since pass anyway. Failed pages logged in %s\n",
				initialFailures, maxTolerable, phase1Items, FAILED_PAGES_FILE)
		} else {
			fmt.Printf("[WARNING] Initial incremental pass had %d permanent failures (threshold: %d) — within tolerance, continuing\n", initialFailures, maxTolerable)
		}
	}

	fmt.Printf("[main] Complete! Total time: %.1fs\n", totalElapsed.Seconds())
	fmt.Printf("  Changed staff IDs: %d\n", len(staffIDs))
	fmt.Printf("\nOutput files:\n")
	fmt.Printf("  - %s\n", MEDIA_DELTA_CSV)
	fmt.Printf("  - %s\n", STAFF_DELTA_CSV)
	fmt.Printf("  - %s\n", EDGE_DELTA_CSV)
	fmt.Printf("  - %s\n", RELATIONS_DELTA_CSV)
	fmt.Printf("  - %s\n", CHANGED_STAFF_IDS_FILE)
	if numFailedPages > 0 {
		fmt.Printf("  - %s (contains %d failed pages)\n", FAILED_PAGES_FILE, numFailedPages)
	}

	// Phase 4: Update scrape — re-fetch anime updated since the given timestamp
	if *updatedSince >= 0 {
		if err := runUpdateScrape(workers, *updatedSince, dbMaxID); err != nil {
			fmt.Printf("[update-scrape] ERROR: %v\n", err)
			os.Exit(1)
		}
	}
}

// runUpdateScrape re-scrapes anime modified after updatedSince (unix timestamp).
// When updatedSince == 0, it scrapes ALL anime (full baseline pass).
// Results are appended to the existing delta CSV files.
func runUpdateScrape(workers []*proxy.Worker, updatedSince int64, dbMaxID int) error {
	if updatedSince == 0 {
		fmt.Println("\n[update-scrape] Starting FULL baseline scrape (updated-since=0)")
	} else {
		fmt.Printf("\n[update-scrape] Starting update scrape for anime modified after %d (%s)\n",
			updatedSince, time.Unix(updatedSince, 0).UTC().Format(time.RFC3339))
	}

	startTime := time.Now()

	// Local stop signal for the update pass (global one is already consumed).
	updateStop := make(chan struct{})
	var updateStopOnce sync.Once
	signalUpdateStop := func() {
		updateStopOnce.Do(func() { close(updateStop) })
	}
	isUpdateStopped := func() bool {
		select {
		case <-updateStop:
			return true
		default:
			return false
		}
	}

	// Stats reporter + systemic-failure watchdog for the update pass. Phase 4
	// is the actual delta source for daily incrementals — silent failure here
	// would let a broken AniList session burn a full retry budget without
	// surfacing the problem. Mirrors the Phase 1 watchdog but uses deltas
	// against a snapshot taken now, so Phase 1's residual failure counts
	// don't poison Phase 4's ratio.
	startTotal, _, startFailed, _ := globalStats.GetStats()
	stopUpdateStats := make(chan struct{})
	defer close(stopUpdateStats)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		const watchdogMinRequests int64 = 200
		const watchdogFailureRatio = 0.80
		watchdogFired := false
		for {
			select {
			case <-ticker.C:
				intervalReqs, intervalRate := globalStats.GetIntervalStats()
				total, success, failed, avgRate := globalStats.GetStats()
				phaseTotal := total - startTotal
				phaseFailed := failed - startFailed
				fmt.Printf("\n[update-stats] Interval: %d reqs (%.1f req/s) | Phase: %d reqs | Total: %d (%.1f req/s avg) | Success: %d | Failed: %d\n\n",
					intervalReqs, intervalRate, phaseTotal, total, avgRate, success, failed)
				if !watchdogFired && phaseTotal >= watchdogMinRequests && float64(phaseFailed)/float64(phaseTotal) >= watchdogFailureRatio {
					watchdogFired = true
					fmt.Printf("\n[WATCHDOG] Phase 4: %d/%d requests failed (%.0f%%) — aborting update scrape early. Likely AniList-side breakage (auth, schema, page cap). See %s.\n\n",
						phaseFailed, phaseTotal, 100*float64(phaseFailed)/float64(phaseTotal), FAILED_PAGES_FILE)
					signalUpdateStop()
				}
			case <-stopUpdateStats:
				return
			}
		}
	}()

	// Open CSV files in append mode.
	mediaFile, err := os.OpenFile(outputDir+"/"+MEDIA_DELTA_CSV, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("cannot open media CSV: %w", err)
	}
	defer func() { _ = mediaFile.Close() }()

	edgeFile, err := os.OpenFile(outputDir+"/"+EDGE_DELTA_CSV, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("cannot open edge CSV: %w", err)
	}
	defer func() { _ = edgeFile.Close() }()

	relationsFile, err := os.OpenFile(outputDir+"/"+RELATIONS_DELTA_CSV, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("cannot open relations CSV: %w", err)
	}
	defer func() { _ = relationsFile.Close() }()

	staffFile, err := os.OpenFile(outputDir+"/"+STAFF_DELTA_CSV, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("cannot open staff CSV: %w", err)
	}
	defer func() { _ = staffFile.Close() }()

	changedStaffFile, err := os.OpenFile(outputDir+"/"+CHANGED_STAFF_IDS_FILE, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("cannot open changed staff file: %w", err)
	}
	defer func() { _ = changedStaffFile.Close() }()

	// Channels for parallel workers.
	// Phase 1 (discovery): tiny {id, updatedAt} sweep to collect IDs needing refresh.
	// Phase 2 (id-batch): aliased Page.media(id_in:[...]) chunks fetch the full MEDIA_FIELDS.
	discoveryPageTasks := make(chan []int, 50)
	idChunkTasks := make(chan []int, 500)
	mediaDataChan := make(chan []string, 1000)
	edgeDataChan := make(chan []string, 2000)
	relationsDataChan := make(chan []string, 2000)
	staffPageTasks := make(chan StaffPageTask, 5000)

	// Concurrent-safe tracking.
	var seenMedia sync.Map
	var staffIDMu sync.Mutex
	staffIDSet := map[int]bool{}
	var mediaCount, edgeCount, relCount int64
	var discoveredIDCount int64
	var updateStopPage int64
	permanentUpdatePageFailures := 0

	// Phase 1 output — IDs that need re-fetching with full fields, deduped.
	var pendingIDMu sync.Mutex
	pendingIDSet := make(map[int]struct{})
	var pendingIDs []int

	markUpdateStopPage := func(page int) {
		for {
			current := atomic.LoadInt64(&updateStopPage)
			if current != 0 && current <= int64(page) {
				return
			}
			if atomic.CompareAndSwapInt64(&updateStopPage, current, int64(page)) {
				return
			}
		}
	}

	isRequiredUpdatePage := func(page int) bool {
		stopPage := atomic.LoadInt64(&updateStopPage)
		return stopPage == 0 || int64(page) <= stopPage
	}

	// collectDiscoveryIDs examines a page of {id, updatedAt} tuples from phase 1.
	// Returns true once a stale (or zero) updatedAt is seen — since discovery
	// pages are sorted UPDATED_AT_DESC, everything beyond is older than the
	// threshold and the caller should signal stop.
	collectDiscoveryIDs := func(page int, items []DiscoveryItem) bool {
		for _, it := range items {
			if updatedSince > 0 && it.UpdatedAt <= updatedSince {
				fmt.Printf("[update-scrape] page %d: media %d updatedAt %d <= %d, signaling stop\n",
					page, it.ID, it.UpdatedAt, updatedSince)
				markUpdateStopPage(page)
				signalUpdateStop()
				return true
			}
			// IDs above dbMaxID are typically scraped by Phase 1's ID_DESC
			// pass, but we no longer skip them here: if Phase 1 hits a
			// failure threshold or AniList caps it short, Phase 2's
			// UPDATED_AT_DESC sweep is the only path that catches those new
			// IDs. The pendingIDSet dedup below makes including them safe
			// even when Phase 1 succeeded — the id_in batch fetch just
			// re-emits a row that was already written, and downstream
			// dedup handles it.
			pendingIDMu.Lock()
			if _, dup := pendingIDSet[it.ID]; !dup {
				pendingIDSet[it.ID] = struct{}{}
				pendingIDs = append(pendingIDs, it.ID)
				atomic.AddInt64(&discoveredIDCount, 1)
			}
			pendingIDMu.Unlock()
		}
		return false
	}

	// emitUpdateMediaItem renders a full Media object (from phase 2 or retry)
	// into CSV rows and queues any additional staff pages.
	emitUpdateMediaItem := func(m map[string]interface{}) {
		mediaID := 0
		if idVal, ok := m["id"].(float64); ok {
			mediaID = int(idVal)
		}
		if mediaID == 0 {
			return
		}

		// Skip duplicates (phase 1 already dedup'd IDs; this is belt-and-braces).
		if _, loaded := seenMedia.LoadOrStore(mediaID, true); loaded {
			return
		}

		mediaDataChan <- buildMediaRow(m)
		atomic.AddInt64(&mediaCount, 1)

		// Extract staff edges.
		if staff, ok := m["staff"].(map[string]interface{}); ok {
			if edges, ok := staff["edges"].([]interface{}); ok {
				for _, e := range edges {
					if edge, ok := e.(map[string]interface{}); ok {
						if node, ok := edge["node"].(map[string]interface{}); ok {
							if staffID, ok := node["id"].(float64); ok {
								sid := int(staffID)
								role := ""
								if r, ok := edge["role"].(string); ok {
									role = r
								}
								edgeDataChan <- []string{strconv.Itoa(mediaID), strconv.Itoa(sid), role}
								atomic.AddInt64(&edgeCount, 1)
								staffIDMu.Lock()
								staffIDSet[sid] = true
								staffIDMu.Unlock()
							}
						}
					}
				}
			}

			// Queue additional staff pages.
			if pageInfo, ok := staff["pageInfo"].(map[string]interface{}); ok {
				if total, ok := pageInfo["total"].(float64); ok && total > 25 {
					totalPages := int((int(total) + 24) / 25)
					for sp := 2; sp <= totalPages; sp++ {
						staffPageTasks <- StaffPageTask{AnimeID: mediaID, Page: sp}
					}
				}
			}
		}

		// Extract relations.
		if relations, ok := m["relations"].(map[string]interface{}); ok {
			if edges, ok := relations["edges"].([]interface{}); ok {
				for _, e := range edges {
					if edge, ok := e.(map[string]interface{}); ok {
						relationType := ""
						if rt, ok := edge["relationType"].(string); ok {
							relationType = rt
						}
						if node, ok := edge["node"].(map[string]interface{}); ok {
							relatedMediaID := 0
							if idVal, ok := node["id"].(float64); ok {
								relatedMediaID = int(idVal)
							}
							relatedType := ""
							if t, ok := node["type"].(string); ok {
								relatedType = t
							}
							relatedFormat := ""
							if f, ok := node["format"].(string); ok {
								relatedFormat = f
							}
							relatedTitle := ""
							if title, ok := node["title"].(map[string]interface{}); ok {
								if romaji, ok := title["romaji"].(string); ok {
									relatedTitle = romaji
								} else if english, ok := title["english"].(string); ok {
									relatedTitle = english
								}
							}
							relationsDataChan <- []string{
								strconv.Itoa(mediaID),
								strconv.Itoa(relatedMediaID),
								relationType,
								relatedType,
								relatedFormat,
								relatedTitle,
							}
							atomic.AddInt64(&relCount, 1)
						}
					}
				}
			}
		}
	}

	// Append-mode CSV writer goroutines.
	var writerWg sync.WaitGroup
	writerWg.Add(3)

	mediaWriter := csv.NewWriter(mediaFile)
	go func() {
		defer writerWg.Done()
		for row := range mediaDataChan {
			_ = mediaWriter.Write(row)
		}
		mediaWriter.Flush()
	}()

	edgeWriter := csv.NewWriter(edgeFile)
	go func() {
		defer writerWg.Done()
		for row := range edgeDataChan {
			_ = edgeWriter.Write(row)
		}
		edgeWriter.Flush()
	}()

	relationsWriter := csv.NewWriter(relationsFile)
	go func() {
		defer writerWg.Done()
		for row := range relationsDataChan {
			_ = relationsWriter.Write(row)
		}
		relationsWriter.Flush()
	}()

	retryFailedUpdateMediaPages := func() int {
		failedUpdatePages.mu.Lock()
		pagesToRetry := make([]int, len(failedUpdatePages.pages))
		copy(pagesToRetry, failedUpdatePages.pages)
		failedUpdatePages.pages = nil
		failedUpdatePages.mu.Unlock()

		if len(pagesToRetry) == 0 {
			return 0
		}

		fmt.Printf("\n[update-retry] Retrying %d failed discovery pages individually...\n", len(pagesToRetry))
		successCount := 0

		for i, page := range pagesToRetry {
			if !isRequiredUpdatePage(page) {
				fmt.Printf("[update-retry] page %d skipped after stop boundary\n", page)
				continue
			}

			worker := workers[i%len(workers)]
			query := buildBatchDiscoveryQuery([]int{page})
			payload := GraphQLRequest{Query: query}

			var data []byte
			var err error
			for attempt := 0; attempt < 4; attempt++ {
				data, err = graphqlPost(worker, payload)
				if err == nil {
					break
				}
				backoff := time.Duration(1<<uint(attempt)) * time.Second
				fmt.Printf("[update-retry] page %d attempt %d failed: %v, retry in %.1fs\n", page, attempt+1, err, backoff.Seconds())
				time.Sleep(backoff)
			}

			if err != nil {
				fmt.Printf("[update-retry] page %d FAILED permanently\n", page)
				failureLogger.Log("UPDATE_MEDIA_PAGE_RETRY page=%d error=%v", page, err)
				if isRequiredUpdatePage(page) {
					recordFailedUpdatePage(page)
				}
				continue
			}

			results, parseErr := parseBatchDiscoveryResponse(data)
			if parseErr != nil {
				fmt.Printf("[update-retry] page %d parse error: %v\n", page, parseErr)
				failureLogger.Log("UPDATE_MEDIA_PAGE_RETRY_PARSE page=%d error=%v", page, parseErr)
				if isRequiredUpdatePage(page) {
					recordFailedUpdatePage(page)
				}
				continue
			}

			pr, ok := results[page]
			if !ok {
				fmt.Printf("[update-retry] page %d missing from response\n", page)
				failureLogger.Log("UPDATE_MEDIA_PAGE_RETRY_MISSING page=%d", page)
				if isRequiredUpdatePage(page) {
					recordFailedUpdatePage(page)
				}
				continue
			}

			fmt.Printf("[update-retry] page %d succeeded (%d media)\n", page, len(pr.Items))
			successCount++
			collectDiscoveryIDs(page, pr.Items)
		}

		failedUpdatePages.mu.Lock()
		permanentFailures := len(failedUpdatePages.pages)
		failedUpdatePages.mu.Unlock()

		fmt.Printf("[update-retry] Discovery page retry complete: %d/%d succeeded\n", successCount, len(pagesToRetry))
		return permanentFailures
	}

	retryFailedUpdateMediaIDs := func() int {
		failedUpdateMediaIDs.mu.Lock()
		idsToRetry := make([]int, len(failedUpdateMediaIDs.ids))
		copy(idsToRetry, failedUpdateMediaIDs.ids)
		failedUpdateMediaIDs.ids = nil
		failedUpdateMediaIDs.mu.Unlock()

		if len(idsToRetry) == 0 {
			return 0
		}

		fmt.Printf("\n[update-retry] Retrying %d failed media IDs individually...\n", len(idsToRetry))
		successCount := 0

		for i, id := range idsToRetry {
			worker := workers[i%len(workers)]
			query := buildMediaByIDQuery([]int{id})
			payload := GraphQLRequest{Query: query}

			var data []byte
			var err error
			for attempt := 0; attempt < 4; attempt++ {
				data, err = graphqlPost(worker, payload)
				if err == nil {
					break
				}
				backoff := time.Duration(1<<uint(attempt)) * time.Second
				fmt.Printf("[update-retry] id %d attempt %d failed: %v, retry in %.1fs\n", id, attempt+1, err, backoff.Seconds())
				time.Sleep(backoff)
			}

			if err != nil {
				failureLogger.Log("UPDATE_MEDIA_ID_RETRY id=%d error=%v", id, err)
				recordFailedUpdateMediaID(id)
				continue
			}

			results, parseErr := parseMediaByIDResponse(data, []int{id})
			if parseErr != nil {
				failureLogger.Log("UPDATE_MEDIA_ID_RETRY_PARSE id=%d error=%v", id, parseErr)
				recordFailedUpdateMediaID(id)
				continue
			}

			m, ok := results[id]
			if !ok {
				// Deleted or private — not a fetch failure, just absent.
				successCount++
				continue
			}
			emitUpdateMediaItem(m)
			successCount++
		}

		failedUpdateMediaIDs.mu.Lock()
		permanentFailures := len(failedUpdateMediaIDs.ids)
		failedUpdateMediaIDs.mu.Unlock()

		fmt.Printf("[update-retry] Media ID retry complete: %d/%d succeeded\n", successCount, len(idsToRetry))
		return permanentFailures
	}

	retryFailedUpdateStaffPages := func() int {
		failedUpdateStaffPages.mu.Lock()
		pagesToRetry := make([]StaffPageTask, len(failedUpdateStaffPages.pages))
		copy(pagesToRetry, failedUpdateStaffPages.pages)
		failedUpdateStaffPages.pages = nil
		failedUpdateStaffPages.mu.Unlock()

		if len(pagesToRetry) == 0 {
			return 0
		}

		fmt.Printf("\n[update-retry] Retrying %d failed update staff pages...\n", len(pagesToRetry))
		successCount := 0

		for i, task := range pagesToRetry {
			worker := workers[i%len(workers)]
			payload := GraphQLRequest{
				Query: STAFF_PAGE_QUERY,
				Variables: map[string]interface{}{
					"id":      task.AnimeID,
					"page":    task.Page,
					"perPage": 25,
				},
			}

			var data []byte
			var err error
			for attempt := 0; attempt < 4; attempt++ {
				data, err = graphqlPost(worker, payload)
				if err == nil {
					break
				}
				time.Sleep(time.Duration(1<<uint(attempt)) * time.Second)
			}

			if err != nil {
				failureLogger.Log("UPDATE_STAFF_PAGE_RETRY media=%d page=%d error=%v", task.AnimeID, task.Page, err)
				recordFailedUpdateStaffPage(task.AnimeID, task.Page)
				continue
			}

			var resp GraphQLResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				failureLogger.Log("UPDATE_STAFF_PAGE_RETRY_PARSE media=%d page=%d error=%v", task.AnimeID, task.Page, err)
				recordFailedUpdateStaffPage(task.AnimeID, task.Page)
				continue
			}
			if err := graphQLErrors(resp); err != nil {
				failureLogger.Log("UPDATE_STAFF_PAGE_RETRY_GRAPHQL media=%d page=%d error=%v", task.AnimeID, task.Page, err)
				recordFailedUpdateStaffPage(task.AnimeID, task.Page)
				continue
			}

			var result struct {
				Media struct {
					Staff struct {
						Edges []struct {
							Role string `json:"role"`
							Node struct {
								ID int `json:"id"`
							} `json:"node"`
						} `json:"edges"`
					} `json:"staff"`
				} `json:"Media"`
			}
			if err := json.Unmarshal(resp.Data, &result); err != nil {
				failureLogger.Log("UPDATE_STAFF_PAGE_RETRY_DATA media=%d page=%d error=%v", task.AnimeID, task.Page, err)
				recordFailedUpdateStaffPage(task.AnimeID, task.Page)
				continue
			}

			edgeCountForPage := 0
			for _, edge := range result.Media.Staff.Edges {
				edgeDataChan <- []string{strconv.Itoa(task.AnimeID), strconv.Itoa(edge.Node.ID), edge.Role}
				atomic.AddInt64(&edgeCount, 1)
				staffIDMu.Lock()
				staffIDSet[edge.Node.ID] = true
				staffIDMu.Unlock()
				edgeCountForPage++
			}
			fmt.Printf("[update-retry] staff page media=%d page=%d succeeded (%d edges)\n", task.AnimeID, task.Page, edgeCountForPage)
			successCount++
		}

		failedUpdateStaffPages.mu.Lock()
		permanentFailures := len(failedUpdateStaffPages.pages)
		failedUpdateStaffPages.mu.Unlock()

		fmt.Printf("[update-retry] Update staff page retry complete: %d/%d succeeded\n", successCount, len(pagesToRetry))
		return permanentFailures
	}

	// Staff page workers for the update pass — reuse all proxies. These run
	// throughout phase 2 since emitUpdateMediaItem feeds staffPageTasks.
	var staffPageWg sync.WaitGroup
	for i, w := range workers {
		staffPageWg.Add(1)
		go func(id int, worker *proxy.Worker) {
			defer staffPageWg.Done()
			for first := range staffPageTasks {
				batch, keepGoing := nextStaffPageBatch(first, staffPageTasks)
				results, failedTasks := fetchStaffPagesAdaptive(worker, batch, fmt.Sprintf("update-staff-worker-%d", id))
				if len(failedTasks) > 0 {
					for _, task := range failedTasks {
						failureLogger.Log("UPDATE_STAFF_PAGE media=%d page=%d", task.AnimeID, task.Page)
						recordFailedUpdateStaffPage(task.AnimeID, task.Page)
					}
				}

				for _, task := range batch {
					edges := results[task]
					for _, edge := range edges {
						edgeDataChan <- []string{strconv.Itoa(task.AnimeID), strconv.Itoa(edge.StaffID), edge.Role}
						atomic.AddInt64(&edgeCount, 1)
						staffIDMu.Lock()
						staffIDSet[edge.StaffID] = true
						staffIDMu.Unlock()
					}
				}
				if !keepGoing {
					return
				}
			}
		}(i, w)
	}

	// ---------- Phase 1: discovery ----------
	// Cheap {id, updatedAt} sweep to enumerate IDs needing a full refresh.
	// Deep Page(page:N) offsets stay responsive because AniList skips far
	// fewer fields per row than the full MEDIA_FIELDS projection.
	var discoveryWg sync.WaitGroup
	for i, w := range workers {
		discoveryWg.Add(1)
		go func(id int, worker *proxy.Worker) {
			defer discoveryWg.Done()
			for pages := range discoveryPageTasks {
				if isUpdateStopped() {
					continue // drain the channel
				}

				results, failedPages := fetchDiscoveryPagesAdaptive(worker, pages, fmt.Sprintf("discovery-worker-%d", id))
				if len(failedPages) > 0 {
					fmt.Printf("[discovery-worker-%d] pages %v FAILED after retries\n", id, failedPages)
					for _, page := range failedPages {
						failureLogger.Log("UPDATE_MEDIA_PAGE page=%d", page)
						recordFailedUpdatePage(page)
					}
				}

				for _, page := range pages {
					pr, ok := results[page]
					if !ok {
						failureLogger.Log("UPDATE_MEDIA_PAGE_MISSING page=%d", page)
						recordFailedUpdatePage(page)
						continue
					}

					if len(pr.Items) == 0 {
						fmt.Printf("[discovery-worker-%d] page %d: no media, signaling stop\n", id, page)
						markUpdateStopPage(page)
						signalUpdateStop()
						break
					}

					if collectDiscoveryIDs(page, pr.Items) {
						break
					}

					if !pr.HasNextPage {
						fmt.Printf("[discovery-worker-%d] page %d: last page, signaling stop\n", id, page)
						markUpdateStopPage(page)
						signalUpdateStop()
						break
					}
				}

				dc := atomic.LoadInt64(&discoveredIDCount)
				if dc > 0 && dc%2000 == 0 {
					fmt.Printf("[update-scrape] %d IDs discovered so far\n", dc)
				}
			}
		}(i, w)
	}

	// Discovery dispatcher — look-ahead over page ranges until stop.
	go func() {
		page := 1
		lookAhead := 10
		for {
			for i := 0; i < lookAhead; i++ {
				select {
				case <-updateStop:
					close(discoveryPageTasks)
					return
				default:
					if page > MAX_PAGE {
						fmt.Printf("[update-scrape] Reached AniList page cap (%d) without hitting updatedSince; stopping discovery\n", MAX_PAGE)
						signalUpdateStop()
						close(discoveryPageTasks)
						return
					}
					batch := make([]int, 0, DISCOVERY_PAGES_PER_BATCH)
					for j := 0; j < DISCOVERY_PAGES_PER_BATCH && page <= MAX_PAGE; j++ {
						batch = append(batch, page)
						page++
					}
					if len(batch) > 0 {
						discoveryPageTasks <- batch
					}
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()

	discoveryWg.Wait()

	// Retry failed discovery pages. A permanent miss means we cannot honestly
	// claim the metadata timestamp is current, so failures are tallied below.
	permanentUpdatePageFailures = retryFailedUpdateMediaPages()

	fmt.Printf("\n[update-scrape] Phase 1 complete: %d unique IDs to refresh\n", len(pendingIDs))

	// ---------- Phase 2: ID-filtered full fetch ----------
	// Chunk collected IDs into aliased Page(page:1){media(id_in:[...])}
	// queries. This keeps the old Page-level complexity amortization (up to
	// 250 media/request) without deep OFFSET pagination.
	var idWorkerWg sync.WaitGroup
	for i, w := range workers {
		idWorkerWg.Add(1)
		go func(id int, worker *proxy.Worker) {
			defer idWorkerWg.Done()
			for ids := range idChunkTasks {
				results, failedIDs := fetchMediaByIDAdaptive(worker, ids, fmt.Sprintf("id-worker-%d", id))
				if len(failedIDs) > 0 {
					for _, mid := range failedIDs {
						failureLogger.Log("UPDATE_MEDIA_ID id=%d", mid)
						recordFailedUpdateMediaID(mid)
					}
				}
				for _, mid := range ids {
					m, ok := results[mid]
					if !ok {
						// Either deleted/private (silently absent) or failed (already
						// recorded above). Either way, nothing to emit.
						continue
					}
					emitUpdateMediaItem(m)
				}

				mc := atomic.LoadInt64(&mediaCount)
				if mc > 0 && mc%500 == 0 {
					fmt.Printf("[update-scrape] %d media processed so far\n", mc)
				}
			}
		}(i, w)
	}

	for start := 0; start < len(pendingIDs); start += MEDIA_ID_CHUNK_SIZE {
		end := start + MEDIA_ID_CHUNK_SIZE
		if end > len(pendingIDs) {
			end = len(pendingIDs)
		}
		idChunkTasks <- pendingIDs[start:end]
	}
	close(idChunkTasks)
	idWorkerWg.Wait()

	permanentUpdateMediaIDFailures := retryFailedUpdateMediaIDs()

	// Close staff page tasks and wait for staff page workers.
	close(staffPageTasks)
	staffPageWg.Wait()
	permanentUpdateStaffPageFailures := retryFailedUpdateStaffPages()

	// Close output channels so writer goroutines finish.
	close(mediaDataChan)
	close(edgeDataChan)
	close(relationsDataChan)
	writerWg.Wait()

	// Fetch staff details using parallel workers.
	staffIDs := make([]int, 0, len(staffIDSet))
	for sid := range staffIDSet {
		staffIDs = append(staffIDs, sid)
	}

	staffWriter := csv.NewWriter(staffFile)
	var staffCount int
	var staffDetailFailures int64
	if len(staffIDs) > 0 {
		fmt.Printf("[update-scrape] fetching %d staff details using %d workers\n", len(staffIDs), len(workers))

		staffBatchChan := make(chan []int, 100)
		staffRowChan := make(chan []string, 1000)

		var staffBatchWg sync.WaitGroup
		for i, w := range workers {
			staffBatchWg.Add(1)
			go func(id int, worker *proxy.Worker) {
				defer staffBatchWg.Done()
				for batch := range staffBatchChan {
					rows, failures := fetchStaffBatch(worker, batch)
					atomic.AddInt64(&staffDetailFailures, int64(failures))
					for _, row := range rows {
						staffRowChan <- row
					}
				}
			}(i, w)
		}

		var staffWriterWg sync.WaitGroup
		staffWriterWg.Add(1)
		go func() {
			defer staffWriterWg.Done()
			for row := range staffRowChan {
				_ = staffWriter.Write(row)
				staffCount++
			}
		}()

		for i := 0; i < len(staffIDs); i += STAFF_BATCH_SIZE {
			end := min(i+STAFF_BATCH_SIZE, len(staffIDs))
			staffBatchChan <- staffIDs[i:end]
		}
		close(staffBatchChan)

		staffBatchWg.Wait()
		close(staffRowChan)
		staffWriterWg.Wait()

		// Append to changed_staff_ids.txt
		for _, sid := range staffIDs {
			_, _ = fmt.Fprintf(changedStaffFile, "%d\n", sid)
		}
	}
	staffWriter.Flush()

	elapsed := time.Since(startTime)
	fmt.Printf("\n[update-scrape] Complete in %.1fs using %d workers\n", elapsed.Seconds(), len(workers))
	fmt.Printf("  Updated media:     %d\n", atomic.LoadInt64(&mediaCount))
	fmt.Printf("  Updated edges:     %d\n", atomic.LoadInt64(&edgeCount))
	fmt.Printf("  Updated relations: %d\n", atomic.LoadInt64(&relCount))
	fmt.Printf("  Updated staff:     %d\n", staffCount)

	// Tolerate a small number of permanent failures (up to 0.1% of total items).
	// The failed items are logged to failed_pages.txt for retry on the next run.
	totalItems := atomic.LoadInt64(&mediaCount) + int64(staffCount)
	maxTolerable := int64(max(10, totalItems/1000)) // at least 10, or 0.1%

	totalFailures := int64(permanentUpdatePageFailures) + int64(permanentUpdateMediaIDFailures) + int64(permanentUpdateStaffPageFailures) + atomic.LoadInt64(&staffDetailFailures)
	if totalFailures > 0 {
		fmt.Printf("\n[WARNING] %d permanent failures (threshold: %d) — see %s\n", totalFailures, maxTolerable, outputDir+"/"+FAILED_PAGES_FILE)
		fmt.Printf("  Discovery page failures:    %d\n", permanentUpdatePageFailures)
		fmt.Printf("  Media ID failures:          %d\n", permanentUpdateMediaIDFailures)
		fmt.Printf("  Staff page failures:        %d\n", permanentUpdateStaffPageFailures)
		fmt.Printf("  Staff detail failures:      %d\n", atomic.LoadInt64(&staffDetailFailures))
	}
	if totalFailures > maxTolerable {
		return fmt.Errorf("%d permanent failures exceeded threshold of %d; see %s", totalFailures, maxTolerable, outputDir+"/"+FAILED_PAGES_FILE)
	}
	return nil
}

// fetchStaffBatch fetches staff details in a batch, then falls back to
// individual Staff queries when the batch is bad or all-null.
func fetchStaffBatch(worker *proxy.Worker, staffIDs []int) ([][]string, int) {
	query := buildStaffBatchQuery(staffIDs)
	payload := GraphQLRequest{Query: query}

	var data []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		data, err = graphqlPost(worker, payload)
		if err == nil {
			break
		}
		time.Sleep(time.Duration(1<<uint(attempt)) * time.Second)
	}

	batchFailed := err != nil
	var rows [][]string
	if !batchFailed {
		var resp GraphQLResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			batchFailed = true
		} else if err := graphQLErrors(resp); err != nil {
			batchFailed = true
		} else {
			var result map[string]interface{}
			if err := json.Unmarshal(resp.Data, &result); err != nil {
				batchFailed = true
			} else {
				for _, s := range result {
					if staff, ok := s.(map[string]interface{}); ok && staff != nil {
						rows = append(rows, buildStaffRow(staff))
					}
				}
				batchFailed = len(rows) == 0 && len(staffIDs) > 0
			}
		}
	}

	if !batchFailed {
		return rows, 0
	}

	failureLogger.Log("UPDATE_STAFF_BATCH ids=%v failed, trying individually", staffIDs)
	failures := 0
	for _, staffID := range staffIDs {
		individualQuery := buildStaffIndividualQuery(staffID)
		payload := GraphQLRequest{Query: individualQuery}

		var individualData []byte
		var individualErr error
		for attempt := 0; attempt < 2; attempt++ {
			individualData, individualErr = graphqlPost(worker, payload)
			if individualErr == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if individualErr != nil {
			failures++
			failureLogger.Log("UPDATE_STAFF_INDIVIDUAL id=%d error=%v", staffID, individualErr)
			continue
		}

		var resp GraphQLResponse
		if err := json.Unmarshal(individualData, &resp); err != nil {
			failures++
			failureLogger.Log("UPDATE_STAFF_INDIVIDUAL_PARSE id=%d error=%v", staffID, err)
			continue
		}
		if err := graphQLErrors(resp); err != nil {
			failures++
			failureLogger.Log("UPDATE_STAFF_INDIVIDUAL_GRAPHQL id=%d error=%v", staffID, err)
			continue
		}

		var result struct {
			Staff map[string]interface{} `json:"Staff"`
		}
		if err := json.Unmarshal(resp.Data, &result); err != nil {
			failures++
			failureLogger.Log("UPDATE_STAFF_INDIVIDUAL_DATA id=%d error=%v", staffID, err)
			continue
		}
		if result.Staff == nil {
			failures++
			failureLogger.Log("UPDATE_STAFF_INDIVIDUAL id=%d not found", staffID)
			continue
		}
		rows = append(rows, buildStaffRow(result.Staff))
	}
	return rows, failures
}
