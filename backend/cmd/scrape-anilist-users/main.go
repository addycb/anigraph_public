package main

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"

	"anigraph/backend/internal/db"
	"anigraph/backend/internal/logging"
	anilisterr "anigraph/backend/pkg/anilist"
	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	anilistAPIURL              = "https://graphql.anilist.co"
	defaultMinInterval         = 3800 * time.Millisecond
	defaultTimeout             = 45 * time.Second
	defaultDiscoveryWorkers    = 3
	defaultDiscoveryBatchPages = 3
	defaultIDRangeBatchSize    = 95 // Page(id:N) aliases per query (95 * 5 complexity = 475, under 500 limit)
	defaultWriterCount         = 8
	discoveryPrefillTasks      = 500
	writeQueueSize             = 256
	mediaTypeAnime             = "ANIME"
	mediaTypeManga             = "MANGA"

	defaultProxyTemplate  = proxy.DefaultTemplate
	defaultProxyPortStart = proxy.DefaultPortStart
	defaultProxyPortEnd   = proxy.DefaultPortEnd
)

var globalStats *proxy.Stats

const viewerQuery = `
query ViewerBootstrap {
  Viewer {
    id
    name
    updatedAt
    mediaListOptions {
      scoreFormat
      rowOrder
      animeList {
        customLists
        sectionOrder
        splitCompletedSectionByFormat
        advancedScoring
        advancedScoringEnabled
      }
      mangaList {
        customLists
        sectionOrder
        splitCompletedSectionByFormat
        advancedScoring
        advancedScoringEnabled
      }
    }
    favourites {
      anime {
        nodes { id }
      }
      manga {
        nodes { id }
      }
    }
  }
}
`

const userByIDQuery = `
query UserById($id: Int) {
  User(id: $id) {
    id
    name
    updatedAt
    mediaListOptions {
      scoreFormat
      rowOrder
      animeList {
        customLists
        sectionOrder
        splitCompletedSectionByFormat
        advancedScoring
        advancedScoringEnabled
      }
      mangaList {
        customLists
        sectionOrder
        splitCompletedSectionByFormat
        advancedScoring
        advancedScoringEnabled
      }
    }
    favourites {
      anime {
        nodes { id }
      }
      manga {
        nodes { id }
      }
    }
  }
}
`

const userByNameQuery = `
query UserByName($name: String) {
  User(name: $name) {
    id
    name
    updatedAt
    mediaListOptions {
      scoreFormat
      rowOrder
      animeList {
        customLists
        sectionOrder
        splitCompletedSectionByFormat
        advancedScoring
        advancedScoringEnabled
      }
      mangaList {
        customLists
        sectionOrder
        splitCompletedSectionByFormat
        advancedScoring
        advancedScoringEnabled
      }
    }
    favourites {
      anime {
        nodes { id }
      }
      manga {
        nodes { id }
      }
    }
  }
}
`

const usersPageQuery = `
query UsersPage($page: Int, $perPage: Int, $sort: [UserSort]) {
  Page(page: $page, perPage: $perPage) {
    pageInfo { hasNextPage }
    users(sort: $sort) {
      id
      name
      updatedAt
    }
  }
}
`

type discoveryPageResult struct {
	PageInfo pageInfo         `json:"pageInfo"`
	Users    []discoveredUser `json:"users"`
}

// AniList GraphQL complexity costs (empirically measured).
// The API rejects queries exceeding 500 total complexity.
const (
	qlBudget                 = 500
	qlCostUser               = 26
	qlCostMediaList          = 32
	qlCostFollowPage         = 5
	maxFollowPagesPerRequest = 12
)

var complexityLimitPattern = regexp.MustCompile(`Max query complexity should be (\d+) but got (\d+)`)

// buildBulkQuery constructs a GraphQL query that packs multiple aliased
// MediaListCollection and Page(following) requests into a single API call.
// Each alias uses literal arguments (no variables) so different chunk/page
// numbers can coexist in one query.
func buildBulkQuery(userID, perChunk, pageSize int, withUser bool, animeChunks, mangaChunks, followPages []int) string {
	var b strings.Builder
	b.WriteString("{\n")

	if withUser {
		fmt.Fprintf(&b, "  user: User(id: %d) {\n", userID)
		b.WriteString("    id name updatedAt\n")
		b.WriteString("    mediaListOptions {\n")
		b.WriteString("      scoreFormat rowOrder\n")
		b.WriteString("      animeList { customLists sectionOrder splitCompletedSectionByFormat advancedScoring advancedScoringEnabled }\n")
		b.WriteString("      mangaList { customLists sectionOrder splitCompletedSectionByFormat advancedScoring advancedScoringEnabled }\n")
		b.WriteString("    }\n")
		b.WriteString("    favourites { anime { nodes { id } } manga { nodes { id } } }\n")
		b.WriteString("  }\n")
	}

	mlcBody := " {\n" +
		"    hasNextChunk\n" +
		"    lists {\n" +
		"      name status isCustomList isSplitCompletedList\n" +
		"      entries {\n" +
		"        id status score progress progressVolumes repeat priority private notes\n" +
		"        hiddenFromStatusLists customLists advancedScores createdAt updatedAt\n" +
		"        startedAt { year month day }\n" +
		"        completedAt { year month day }\n" +
		"        media { id }\n" +
		"      }\n" +
		"    }\n" +
		"  }\n"

	for _, chunk := range animeChunks {
		fmt.Fprintf(&b, "  a%d: MediaListCollection(userId: %d, type: ANIME, chunk: %d, perChunk: %d)%s",
			chunk, userID, chunk, perChunk, mlcBody)
	}
	for _, chunk := range mangaChunks {
		fmt.Fprintf(&b, "  m%d: MediaListCollection(userId: %d, type: MANGA, chunk: %d, perChunk: %d)%s",
			chunk, userID, chunk, perChunk, mlcBody)
	}
	for _, page := range followPages {
		fmt.Fprintf(&b, "  f%d: Page(page: %d, perPage: %d) {\n    pageInfo { hasNextPage }\n    following(userId: %d) { id }\n  }\n",
			page, page, pageSize, userID)
	}

	b.WriteString("}")
	return b.String()
}

func buildDiscoveryBatchQuery(pages []int, perPage int, sort string) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, page := range pages {
		fmt.Fprintf(&b, "  p%d: Page(page: %d, perPage: %d) {\n", page, page, perPage)
		b.WriteString("    pageInfo { hasNextPage }\n")
		fmt.Fprintf(&b, "    users(sort: %s) { id name updatedAt }\n", sort)
		b.WriteString("  }\n")
	}
	b.WriteString("}")
	return b.String()
}

func estimateBulkCost(withUser bool, animeChunks, mangaChunks, followPages []int) int {
	cost := len(animeChunks)*qlCostMediaList + len(mangaChunks)*qlCostMediaList + len(followPages)*qlCostFollowPage
	if withUser {
		cost += qlCostUser
	}
	return cost
}

func complexityErrorDetails(err error) (limit int, got int, ok bool) {
	if err == nil {
		return 0, 0, false
	}
	matches := complexityLimitPattern.FindStringSubmatch(err.Error())
	if len(matches) != 3 {
		return 0, 0, false
	}
	limit, _ = strconv.Atoi(matches[1])
	got, _ = strconv.Atoi(matches[2])
	return limit, got, true
}

func trimBulkPlan(withUser bool, animeChunks, mangaChunks, followPages []int, limit, got int) ([]int, []int, []int, bool) {
	estimated := estimateBulkCost(withUser, animeChunks, mangaChunks, followPages)
	target := limit
	if got > 0 {
		target = min(target, estimated-(got-limit))
	}
	if target < 0 {
		target = 0
	}

	newAnime := append([]int(nil), animeChunks...)
	newManga := append([]int(nil), mangaChunks...)
	newFollows := append([]int(nil), followPages...)

	for estimateBulkCost(withUser, newAnime, newManga, newFollows) > target {
		switch {
		case len(newFollows) > 0:
			newFollows = newFollows[:len(newFollows)-1]
		case len(newManga) > 0:
			newManga = newManga[:len(newManga)-1]
		case len(newAnime) > 0:
			newAnime = newAnime[:len(newAnime)-1]
		default:
			return nil, nil, nil, false
		}
	}

	if len(newAnime) == len(animeChunks) && len(newManga) == len(mangaChunks) && len(newFollows) == len(followPages) {
		return nil, nil, nil, false
	}
	if len(newAnime) == 0 && len(newManga) == 0 && len(newFollows) == 0 && !withUser {
		return nil, nil, nil, false
	}
	return newAnime, newManga, newFollows, true
}

// planFetch determines how many anime chunks, manga chunks, and follow pages
// can be packed into a single query without exceeding the complexity budget.
// It tries to fit everything requested; when that isn't possible it fills
// media chunks (alternating anime/manga) first, then follow pages.
func planFetch(budget, wantAnime, wantManga, wantFollow int) (a, m, f int) {
	total := wantAnime*qlCostMediaList + wantManga*qlCostMediaList + wantFollow*qlCostFollowPage
	if total <= budget {
		return wantAnime, wantManga, wantFollow
	}

	// Alternate anime/manga chunks, then fill remaining budget with follows.
	for (a+m+1)*qlCostMediaList <= budget {
		needA := a < wantAnime
		needM := m < wantManga
		switch {
		case needA && needM:
			if a <= m {
				a++
			} else {
				m++
			}
		case needA:
			a++
		case needM:
			m++
		default:
			goto fillFollows
		}
	}
fillFollows:
	remaining := budget - (a+m)*qlCostMediaList
	f = min(wantFollow, remaining/qlCostFollowPage)
	return
}

type followsPageResult struct {
	PageInfo  pageInfo         `json:"pageInfo"`
	Following []followUserNode `json:"following"`
}

type bulkResult struct {
	User    *anilistUser
	Anime   map[int]*mediaListCollection
	Manga   map[int]*mediaListCollection
	Follows map[int]*followsPageResult
}

type bulkQueryPlan struct {
	WithUser    bool
	AnimeChunks []int
	MangaChunks []int
	FollowPages []int
}

func parseBulkResult(raw map[string]json.RawMessage) (*bulkResult, error) {
	res := &bulkResult{
		Anime:   make(map[int]*mediaListCollection, len(raw)),
		Manga:   make(map[int]*mediaListCollection, len(raw)),
		Follows: make(map[int]*followsPageResult, len(raw)),
	}
	for key, data := range raw {
		switch {
		case key == "user":
			var u anilistUser
			if err := json.Unmarshal(data, &u); err != nil {
				return nil, fmt.Errorf("parse user: %w", err)
			}
			res.User = &u
		case len(key) > 1 && key[0] == 'a':
			n, err := strconv.Atoi(key[1:])
			if err != nil {
				continue
			}
			var c mediaListCollection
			if err := json.Unmarshal(data, &c); err != nil {
				return nil, fmt.Errorf("parse anime chunk %d: %w", n, err)
			}
			res.Anime[n] = &c
		case len(key) > 1 && key[0] == 'm':
			n, err := strconv.Atoi(key[1:])
			if err != nil {
				continue
			}
			var c mediaListCollection
			if err := json.Unmarshal(data, &c); err != nil {
				return nil, fmt.Errorf("parse manga chunk %d: %w", n, err)
			}
			res.Manga[n] = &c
		case len(key) > 1 && key[0] == 'f':
			n, err := strconv.Atoi(key[1:])
			if err != nil {
				continue
			}
			var fp followsPageResult
			if err := json.Unmarshal(data, &fp); err != nil {
				return nil, fmt.Errorf("parse follow page %d: %w", n, err)
			}
			res.Follows[n] = &fp
		}
	}
	return res, nil
}

func mergeBulkResults(dst, src *bulkResult) *bulkResult {
	if dst == nil {
		return src
	}
	if src == nil {
		return dst
	}
	if dst.User == nil {
		dst.User = src.User
	}
	for k, v := range src.Anime {
		dst.Anime[k] = v
	}
	for k, v := range src.Manga {
		dst.Manga[k] = v
	}
	for k, v := range src.Follows {
		dst.Follows[k] = v
	}
	return dst
}

func splitBulkQueryPlan(plan bulkQueryPlan) (bulkQueryPlan, bulkQueryPlan, bool) {
	aliasCount := len(plan.AnimeChunks) + len(plan.MangaChunks) + len(plan.FollowPages)
	if aliasCount == 0 {
		return bulkQueryPlan{}, bulkQueryPlan{}, false
	}
	if aliasCount == 1 {
		if plan.WithUser {
			left := bulkQueryPlan{WithUser: true}
			right := bulkQueryPlan{
				AnimeChunks: append([]int(nil), plan.AnimeChunks...),
				MangaChunks: append([]int(nil), plan.MangaChunks...),
				FollowPages: append([]int(nil), plan.FollowPages...),
			}
			return left, right, true
		}
		return bulkQueryPlan{}, bulkQueryPlan{}, false
	}

	targetLeft := aliasCount / 2
	left := bulkQueryPlan{WithUser: plan.WithUser}
	right := bulkQueryPlan{}

	assign := func(src []int, leftDst, rightDst *[]int) {
		need := targetLeft - (len(left.AnimeChunks) + len(left.MangaChunks) + len(left.FollowPages))
		if need < 0 {
			need = 0
		}
		if need > len(src) {
			need = len(src)
		}
		*leftDst = append(*leftDst, src[:need]...)
		*rightDst = append(*rightDst, src[need:]...)
	}

	assign(plan.AnimeChunks, &left.AnimeChunks, &right.AnimeChunks)
	assign(plan.MangaChunks, &left.MangaChunks, &right.MangaChunks)
	assign(plan.FollowPages, &left.FollowPages, &right.FollowPages)

	if len(left.AnimeChunks)+len(left.MangaChunks)+len(left.FollowPages) == 0 ||
		len(right.AnimeChunks)+len(right.MangaChunks)+len(right.FollowPages) == 0 {
		return bulkQueryPlan{}, bulkQueryPlan{}, false
	}
	return left, right, true
}

func makeRange(start, count int) []int {
	if count <= 0 {
		return nil
	}
	s := make([]int, count)
	for i := range s {
		s[i] = start + i
	}
	return s
}

type graphQLRequest struct {
	Query     string                 `json:"query"`
	Variables map[string]interface{} `json:"variables,omitempty"`
}

type graphQLError struct {
	Message string `json:"message"`
}

type graphQLEnvelope[T any] struct {
	Data   T              `json:"data"`
	Errors []graphQLError `json:"errors,omitempty"`
}

type userTask struct {
	UserID         int
	Username       string
	KnownUpdatedAt *int
	UseViewer      bool
	DiscoveryPage  int // page this task was discovered on (0 = explicit/no page tracking)
}

type anilistUser struct {
	ID               int              `json:"id"`
	Name             string           `json:"name"`
	UpdatedAt        *int             `json:"updatedAt"`
	MediaListOptions mediaListOptions `json:"mediaListOptions"`
	Favourites       userFavourites   `json:"favourites"`
}

type mediaListOptions struct {
	ScoreFormat string           `json:"scoreFormat"`
	RowOrder    string           `json:"rowOrder"`
	AnimeList   mediaTypeOptions `json:"animeList"`
	MangaList   mediaTypeOptions `json:"mangaList"`
}

type mediaTypeOptions struct {
	CustomLists                   []string `json:"customLists"`
	SectionOrder                  []string `json:"sectionOrder"`
	SplitCompletedSectionByFormat bool     `json:"splitCompletedSectionByFormat"`
	AdvancedScoring               []string `json:"advancedScoring"`
	AdvancedScoringEnabled        bool     `json:"advancedScoringEnabled"`
}

type userFavourites struct {
	Anime favouriteAnimeConnection `json:"anime"`
	Manga favouriteAnimeConnection `json:"manga"`
}

type favouriteAnimeConnection struct {
	Nodes []mediaIDNode `json:"nodes"`
}

type mediaIDNode struct {
	ID int `json:"id"`
}

type dateParts struct {
	Year  *int `json:"year"`
	Month *int `json:"month"`
	Day   *int `json:"day"`
}

type mediaListCollection struct {
	HasNextChunk bool             `json:"hasNextChunk"`
	Lists        []mediaListGroup `json:"lists"`
}

type mediaListGroup struct {
	Name                 string           `json:"name"`
	Status               *string          `json:"status"`
	IsCustomList         bool             `json:"isCustomList"`
	IsSplitCompletedList bool             `json:"isSplitCompletedList"`
	Entries              []mediaListEntry `json:"entries"`
}

type mediaListEntry struct {
	ID                    int             `json:"id"`
	Status                *string         `json:"status"`
	Score                 float64         `json:"score"`
	Progress              *int            `json:"progress"`
	ProgressVolumes       *int            `json:"progressVolumes"`
	Repeat                *int            `json:"repeat"`
	Priority              *int            `json:"priority"`
	Private               bool            `json:"private"`
	Notes                 *string         `json:"notes"`
	HiddenFromStatusLists bool            `json:"hiddenFromStatusLists"`
	CustomLists           map[string]bool `json:"customLists"`
	AdvancedScores        json.RawMessage `json:"advancedScores"`
	CreatedAt             *int            `json:"createdAt"`
	UpdatedAt             *int            `json:"updatedAt"`
	StartedAt             dateParts       `json:"startedAt"`
	CompletedAt           dateParts       `json:"completedAt"`
	Media                 mediaIDNode     `json:"media"`
}

type pageInfo struct {
	HasNextPage bool `json:"hasNextPage"`
}

type usersPageResponse struct {
	Page struct {
		PageInfo pageInfo         `json:"pageInfo"`
		Users    []discoveredUser `json:"users"`
	} `json:"Page"`
}

type discoveredUser struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	UpdatedAt *int   `json:"updatedAt"`
}

type followUserNode struct {
	ID int `json:"id"`
}

type fetchedUserData struct {
	Profile   anilistUser
	Favorites []favoriteRow
	Media     []mediaRow
	Follows   []followRow
}

type favoriteRow struct {
	MediaID   int
	MediaType string
	Position  int
}

type mediaRow struct {
	MediaID               int
	MediaType             string
	Status                *string
	ScoreRaw              *float64
	ScoreNormalized100    *float64
	Progress              *int
	ProgressVolumes       *int
	RepeatCount           *int
	Priority              *int
	Private               bool
	HiddenFromStatusLists bool
	Notes                 *string
	StartedAt             dateParts
	CompletedAt           dateParts
	CreatedAt             *int
	UpdatedAt             *int
	ListName              string
	IsCustomList          bool
	IsSplitCompletedList  bool
	CustomListsJSON       []byte
	AdvancedScoresJSON    []byte
	RawEntryJSON          []byte
}

type followRow struct {
	DstUserID int
	Position  int
}

type scrapeConfig struct {
	UsernamesFile    string
	UserIDsFile      string
	UserIDs          string
	Usernames        string
	Token            string
	Incremental      bool
	IncrementalPages bool
	StartPage        int
	EndPage          int
	StartID          int
	EndID            int
	MaxUsers         int
	DiscoverPerPage  int
	WithFollows      bool
	Force            bool
	PerChunk         int
	PageSize         int
	MinInterval      time.Duration
	ProxyTemplate    string
	ProxyPortStart   int
	ProxyPortEnd     int
}

type graphQLClient struct {
	worker *proxy.Worker
	token  string
	logger *slog.Logger
}

type fetchedWriteTask struct {
	task userTask
	data *fetchedUserData
}

type pipelineStats struct {
	fetchCompleted  atomic.Int64
	fetchReady      atomic.Int64
	fetchDurationMS atomic.Int64
	writeCompleted  atomic.Int64
	writeDurationMS atomic.Int64
}

// pageTracker tracks per-page (or per-ID-range) task completion and advances
// the checkpoint to the highest contiguous completed slot (TCP-ack style).
// Slots are registered in order and can be non-contiguous (e.g. ID range start IDs).
type pageTracker struct {
	mu            sync.Mutex
	expected      map[int]int // slot -> total tasks enqueued
	completed     map[int]int // slot -> tasks completed (written or skipped)
	orderedSlots  []int       // slots in registration order
	watermarkIdx  int         // index into orderedSlots: slots before this are done
	pool          *pgxpool.Pool
	checkpointKey string // "discovery" or "discovery_id"
	// checkpointValue returns the value to save when the given slot completes.
	// For page-based: slot+1 (next page). For ID-range: slot+batchSize (next start ID).
	checkpointValue func(slot int) int
	logger          *slog.Logger
}

func newPageTracker(pool *pgxpool.Pool, checkpointKey string, checkpointValue func(int) int, logger *slog.Logger) *pageTracker {
	return &pageTracker{
		expected:        make(map[int]int),
		completed:       make(map[int]int),
		pool:            pool,
		checkpointKey:   checkpointKey,
		checkpointValue: checkpointValue,
		logger:          logger,
	}
}

// Register records that n tasks were enqueued for the given slot.
func (pt *pageTracker) Register(slot, n int) {
	pt.mu.Lock()
	_, exists := pt.expected[slot]
	pt.expected[slot] += n
	if !exists {
		pt.orderedSlots = append(pt.orderedSlots, slot)
	}
	pt.mu.Unlock()
}

// Complete marks one task from the given slot as done and advances the
// checkpoint watermark if possible.
func (pt *pageTracker) Complete(slot int) {
	if slot == 0 {
		return // explicit tasks have no slot
	}
	pt.mu.Lock()
	defer pt.mu.Unlock()

	pt.completed[slot]++

	// Advance watermark over contiguous completed slots.
	advanced := false
	for pt.watermarkIdx < len(pt.orderedSlots) {
		s := pt.orderedSlots[pt.watermarkIdx]
		exp, ok := pt.expected[s]
		if !ok {
			break
		}
		if pt.completed[s] < exp {
			break
		}
		pt.watermarkIdx++
		delete(pt.expected, s)
		delete(pt.completed, s)
		advanced = true
	}

	if advanced && pt.watermarkIdx > 0 {
		lastDone := pt.orderedSlots[pt.watermarkIdx-1]
		saveScrapeCheckpoint(context.Background(), pt.pool, pt.checkpointKey, pt.checkpointValue(lastDone))
	}
}

func main() {
	logger := logging.Configure().With("service", "scrape-anilist-users")

	cfg := scrapeConfig{}
	var minIntervalRaw string
	flag.StringVar(&cfg.UsernamesFile, "usernames-file", "", "Path to usernames file (one AniList username per line)")
	flag.StringVar(&cfg.UserIDsFile, "user-ids-file", "", "Path to user ids file (one AniList user id per line)")
	flag.StringVar(&cfg.UserIDs, "user-ids", "", "Comma-separated AniList user IDs")
	flag.StringVar(&cfg.Usernames, "usernames", "", "Comma-separated AniList usernames")
	flag.StringVar(&cfg.Token, "oauth-token", "", "AniList OAuth token for Viewer/private imports")
	flag.BoolVar(&cfg.Incremental, "incremental", false, "Discover only new users from (max imported user ID + 1) up to AniList's current max, using the ID-range path. Bypasses AniList's 100-page public-API ceiling. Combine with -incremental-pages to use the legacy descending-page strategy instead.")
	flag.BoolVar(&cfg.IncrementalPages, "incremental-pages", false, "Legacy: when -incremental is set, walk Page(users, sort: ID_DESC) descending until reaching the high-watermark user ID. Capped by AniList's 100-page public-API ceiling, so this can no longer reach high-watermarks beyond the top 5000 users.")
	flag.IntVar(&cfg.StartPage, "start-page", 1, "User discovery start page (legacy offset pagination)")
	flag.IntVar(&cfg.EndPage, "end-page", 0, "User discovery end page (0 = no limit, legacy offset pagination)")
	flag.IntVar(&cfg.StartID, "start-id", 0, "User discovery start ID (0 = auto-detect from checkpoint/DB)")
	flag.IntVar(&cfg.EndID, "end-id", 0, "User discovery end ID (0 = query max from AniList)")
	flag.IntVar(&cfg.MaxUsers, "max-users", 0, "Maximum discovered users to enqueue (0 = no limit)")
	flag.IntVar(&cfg.DiscoverPerPage, "discover-per-page", 50, "Users discovered per AniList page")
	flag.BoolVar(&cfg.WithFollows, "with-follows", true, "Fetch following edges")
	flag.BoolVar(&cfg.Force, "force", false, "Ignore updated_at and force full refresh")
	flag.IntVar(&cfg.PerChunk, "per-chunk", 500, "MediaListCollection perChunk value")
	flag.IntVar(&cfg.PageSize, "page-size", 50, "Page size for following/reviews pagination")
	flag.StringVar(&minIntervalRaw, "min-interval", defaultMinInterval.String(), "Minimum delay between AniList requests")
	flag.StringVar(&cfg.ProxyTemplate, "proxy-template", defaultProxyTemplate, "Proxy template (host:port:user:pass)")
	flag.IntVar(&cfg.ProxyPortStart, "proxy-port-start", defaultProxyPortStart, "First proxy port")
	flag.IntVar(&cfg.ProxyPortEnd, "proxy-port-end", defaultProxyPortEnd, "Last proxy port")
	flag.Parse()

	minInterval, err := time.ParseDuration(minIntervalRaw)
	if err != nil {
		logger.Error("invalid min interval", "value", minIntervalRaw, "error", err)
		os.Exit(1)
	}
	cfg.MinInterval = minInterval
	if cfg.StartPage <= 0 {
		logger.Error("invalid start page", "start_page", cfg.StartPage)
		os.Exit(1)
	}
	if cfg.DiscoverPerPage <= 0 {
		logger.Error("invalid discover per page", "discover_per_page", cfg.DiscoverPerPage)
		os.Exit(1)
	}
	if cfg.EndPage > 0 && cfg.EndPage < cfg.StartPage {
		logger.Error("invalid end page", "start_page", cfg.StartPage, "end_page", cfg.EndPage)
		os.Exit(1)
	}

	// Detect whether --start-page or --start-id was explicitly set by the user.
	startPageExplicit := false
	startIDExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "start-page" {
			startPageExplicit = true
		}
		if f.Name == "start-id" {
			startIDExplicit = true
		}
	})
	// ID-range discovery is the safe default. It is used when:
	//   - the caller did not pass --start-page, AND
	//   - the caller did not opt into the legacy --incremental-pages path.
	// Both --incremental (new default) and the bare invocation route here.
	useIDRangeDiscovery := !startPageExplicit && !cfg.IncrementalPages

	ctx := context.Background()
	pool, err := db.NewPostgresPool(ctx)
	if err != nil {
		logger.Error("postgres connect failed", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := ensureScrapeCheckpointTable(ctx, pool); err != nil {
		logger.Error("create checkpoint table failed", "error", err)
		os.Exit(1)
	}
	if useIDRangeDiscovery {
		if !startIDExplicit {
			if cp, err := loadScrapeCheckpoint(ctx, pool, "discovery_id"); err == nil && cp > 0 {
				cfg.StartID = cp
				logger.Info("resuming from ID checkpoint", "start_id", cp)
			} else if cfg.StartID == 0 {
				// Fall back: start from max imported user ID + 1.
				var maxID *int
				_ = pool.QueryRow(ctx, `SELECT MAX(anilist_user_id) FROM anilist_user_import_state`).Scan(&maxID)
				if maxID != nil && *maxID > 0 {
					cfg.StartID = *maxID + 1
					logger.Info("starting from max imported user ID", "start_id", cfg.StartID)
				} else {
					cfg.StartID = 1
				}
			}
		}
	} else if !startPageExplicit && cfg.StartPage == 1 {
		if cp, err := loadScrapeCheckpoint(ctx, pool, "discovery"); err == nil && cp > 0 {
			cfg.StartPage = cp
			logger.Info("resuming from checkpoint", "start_page", cp)
		}
	}

	workers := proxy.BuildWorkers(cfg.ProxyTemplate, cfg.ProxyPortStart, cfg.ProxyPortEnd, cfg.MinInterval,
		proxy.WithTimeout(defaultTimeout),
		proxy.WithBrowserPreset(proxy.BrowserRotating),
		proxy.WithJitter(2*time.Second),
	)
	// Only the legacy sequential page path (--incremental-pages) is single-threaded.
	// ID-range discovery (the new --incremental default) is parallel-safe.
	discoveryWorkers, scrapeWorkers := splitDiscoveryWorkers(workers, cfg.IncrementalPages)
	logger.Info("proxy pool ready",
		"workers", len(workers),
		"scrape_workers", len(scrapeWorkers),
		"discover_workers", len(discoveryWorkers),
		"interval", cfg.MinInterval.String())

	globalStats = proxy.NewStats()

	// Load explicit tasks (inline IDs/usernames, files, OAuth token).
	explicitTasks, err := loadExplicitTasks(cfg)
	if err != nil {
		logger.Error("load tasks failed", "error", err)
		os.Exit(1)
	}
	useDiscovery := len(explicitTasks) == 0

	logger.Info("starting AniList user scrape",
		"explicit_tasks", len(explicitTasks), "discovery", useDiscovery,
		"workers", len(scrapeWorkers), "discovery_workers", len(discoveryWorkers), "with_follows", cfg.WithFollows,
		"force", cfg.Force, "incremental", cfg.Incremental, "incremental_pages", cfg.IncrementalPages)

	// Task channel -- workers pull from this concurrently.
	// Buffer fits two full discovery batches (71 pages * 50 users = 3550 each)
	// so discovery can start the next API call without waiting for workers to drain.
	taskChan := make(chan userTask, 8000)
	writeChan := make(chan fetchedWriteTask, writeQueueSize)
	pipeline := &pipelineStats{}
	var pgTracker *pageTracker
	if useIDRangeDiscovery {
		pgTracker = newPageTracker(pool, "discovery_id", func(slot int) int {
			return slot + defaultIDRangeBatchSize // next start ID
		}, logger)
	} else {
		pgTracker = newPageTracker(pool, "discovery", func(slot int) int {
			return slot + 1 // next page
		}, logger)
	}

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
				fetchCompleted := pipeline.fetchCompleted.Load()
				fetchReady := pipeline.fetchReady.Load()
				writeCompleted := pipeline.writeCompleted.Load()
				fetchAvgMS := averageDurationMS(pipeline.fetchDurationMS.Load(), fetchCompleted)
				writeAvgMS := averageDurationMS(pipeline.writeDurationMS.Load(), writeCompleted)
				logger.Info("stats", "interval_reqs", intervalReqs, "interval_rps", fmt.Sprintf("%.1f", intervalRate),
					"total", total, "success", success, "failed", failed, "avg_rps", fmt.Sprintf("%.1f", avgRate),
					"task_queue_depth", len(taskChan), "write_queue_depth", len(writeChan),
					"fetch_completed", fetchCompleted, "fetch_ready", fetchReady, "avg_fetch_ms", fetchAvgMS,
					"writes_completed", writeCompleted, "avg_write_ms", writeAvgMS)
			case <-stopStats:
				return
			}
		}
	}()

	// Producer goroutine: feeds tasks into the channel.
	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		defer close(taskChan)
		if useDiscovery {
			discoverUserTasksStreaming(ctx, pool, discoveryWorkers, cfg, taskChan, pgTracker, useIDRangeDiscovery, logger)
		} else {
			// Explicit mode: push all tasks immediately.
			for _, t := range explicitTasks {
				taskChan <- t
			}
		}
	}()

	writerCount := len(scrapeWorkers)
	if writerCount > defaultWriterCount {
		writerCount = defaultWriterCount
	}
	if writerCount < 1 {
		writerCount = 1
	}

	// Start worker pool -- one goroutine per proxy, all consuming from taskChan.
	var mu sync.Mutex
	var succeeded, skipped, failedCount int

	var fetchWG sync.WaitGroup
	for i, w := range scrapeWorkers {
		startFetchWorker(ctx, &fetchWG, pool, w, cfg, taskChan, writeChan, pipeline, pgTracker, logger.With("worker", i), &mu, &succeeded, &skipped, &failedCount)
	}
	if useDiscovery && len(discoveryWorkers) > 0 {
		go func() {
			<-producerDone
			logger.Info("discovery complete; reassigning reserved discovery workers to scraping", "workers", len(discoveryWorkers))
			for i, w := range discoveryWorkers {
				startFetchWorker(ctx, &fetchWG, pool, w, cfg, taskChan, writeChan, pipeline, pgTracker, logger.With("worker", len(scrapeWorkers)+i), &mu, &succeeded, &skipped, &failedCount)
			}
		}()
	}

	go func() {
		fetchWG.Wait()
		close(writeChan)
	}()

	var writeWG sync.WaitGroup
	for i := 0; i < writerCount; i++ {
		writeWG.Add(1)
		go func(writerIdx int) {
			defer writeWG.Done()
			writerLogger := logger.With("writer", writerIdx)
			for item := range writeChan {
				startedAt := time.Now()
				err := writeFetchedData(ctx, pool, cfg, item, writerLogger)
				pipeline.writeCompleted.Add(1)
				pipeline.writeDurationMS.Add(time.Since(startedAt).Milliseconds())
				mu.Lock()
				if err != nil {
					failedCount++
					writerLogger.Error("write failed", "user_id", item.data.Profile.ID, "username", item.task.Username, "viewer", item.task.UseViewer, "error", err)
				} else {
					succeeded++
				}
				mu.Unlock()
				pgTracker.Complete(item.task.DiscoveryPage)
			}
		}(i)
	}
	writeWG.Wait()
	close(stopStats)

	total, success, failed, avgRate := globalStats.GetStats()
	logger.Info("AniList user scrape complete",
		"succeeded", succeeded, "skipped", skipped, "failed", failedCount,
		"total_reqs", total, "success_reqs", success, "failed_reqs", failed, "avg_rps", fmt.Sprintf("%.1f", avgRate))
	if failedCount > 0 {
		os.Exit(1)
	}
}

func fetchTask(ctx context.Context, pool *pgxpool.Pool, client *graphQLClient, cfg scrapeConfig, task userTask, logger *slog.Logger) (*fetchedWriteTask, string, error) {
	if !cfg.Force && task.UserID > 0 {
		if task.KnownUpdatedAt != nil {
			skip, err := shouldSkipUser(ctx, pool, task.UserID, task.KnownUpdatedAt, false)
			if err != nil {
				logger.Warn("state lookup failed during discovery skip check; continuing", "user_id", task.UserID, "error", err)
			} else if skip {
				if err := markStateSkipped(ctx, pool, task.UserID, task.KnownUpdatedAt); err != nil {
					logger.Warn("mark skipped failed", "user_id", task.UserID, "error", err)
				}
				logger.Info("skipped unchanged user", "user_id", task.UserID, "name", task.Username)
				return nil, "skipped", nil
			}
		} else {
			imported, err := isUserImported(ctx, pool, task.UserID)
			if err != nil {
				logger.Warn("import check failed; continuing", "user_id", task.UserID, "error", err)
			} else if imported {
				return nil, "skipped", nil
			}
		}
	}

	if task.UserID > 0 && !task.UseViewer {
		data, err := fetchUserDataBootstrap(ctx, client, cfg, task.UserID)
		if err != nil {
			return nil, "", err
		}
		if data.Profile.ID == 0 {
			return nil, "", fmt.Errorf("user lookup returned no id")
		}
		return &fetchedWriteTask{task: task, data: data}, "ready", nil
	}

	profile, err := fetchUserProfile(ctx, client, task)
	if err != nil {
		return nil, "", err
	}

	if profile.ID == 0 {
		return nil, "", fmt.Errorf("user lookup returned no id")
	}

	skip, err := shouldSkipUser(ctx, pool, profile.ID, profile.UpdatedAt, cfg.Force)
	if err != nil {
		logger.Warn("state lookup failed; continuing", "user_id", profile.ID, "error", err)
	}
	if skip {
		if err := markStateSkipped(ctx, pool, profile.ID, profile.UpdatedAt); err != nil {
			logger.Warn("mark skipped failed", "user_id", profile.ID, "error", err)
		}
		logger.Info("skipped unchanged user", "user_id", profile.ID, "name", profile.Name)
		return nil, "skipped", nil
	}

	data, err := fetchUserDataWithProfile(ctx, client, cfg, profile)
	if err != nil {
		return nil, "", err
	}

	return &fetchedWriteTask{task: task, data: data}, "ready", nil
}

func startFetchWorker(
	ctx context.Context,
	fetchWG *sync.WaitGroup,
	pool *pgxpool.Pool,
	worker *proxy.Worker,
	cfg scrapeConfig,
	taskChan <-chan userTask,
	writeChan chan<- fetchedWriteTask,
	pipeline *pipelineStats,
	pgTracker *pageTracker,
	logger *slog.Logger,
	mu *sync.Mutex,
	succeeded *int,
	skipped *int,
	failedCount *int,
) {
	fetchWG.Add(1)
	go func() {
		defer fetchWG.Done()
		client := &graphQLClient{
			worker: worker,
			token:  cfg.Token,
			logger: logger,
		}
		for task := range taskChan {
			startedAt := time.Now()
			writeTask, status, err := fetchTask(ctx, pool, client, cfg, task, client.logger)
			pipeline.fetchCompleted.Add(1)
			pipeline.fetchDurationMS.Add(time.Since(startedAt).Milliseconds())
			mu.Lock()
			if err != nil {
				*failedCount = *failedCount + 1
				client.logger.Error("task failed", "user_id", task.UserID, "username", task.Username, "viewer", task.UseViewer, "error", err)
			} else if status == "skipped" {
				*skipped = *skipped + 1
			}
			mu.Unlock()

			if err == nil && status == "ready" {
				pipeline.fetchReady.Add(1)
				writeChan <- *writeTask
			} else {
				// Skipped or failed — task won't go through the write path,
				// so mark page completion here.
				pgTracker.Complete(task.DiscoveryPage)
			}
		}
	}()
}

func writeFetchedData(ctx context.Context, pool *pgxpool.Pool, cfg scrapeConfig, item fetchedWriteTask, logger *slog.Logger) error {
	if item.data == nil {
		return fmt.Errorf("empty fetched data")
	}
	profile := item.data.Profile
	if profile.ID == 0 {
		return fmt.Errorf("user lookup returned no id")
	}

	if err := upsertUserProfileOnly(ctx, pool, profile); err != nil {
		_ = markStateFailed(ctx, pool, profile.ID, err)
		return err
	}
	if err := markStateRunning(ctx, pool, profile.ID); err != nil {
		logger.Warn("mark running failed", "user_id", profile.ID, "error", err)
	}
	if err := replaceUserData(ctx, pool, item.data, cfg); err != nil {
		_ = markStateFailed(ctx, pool, profile.ID, err)
		return err
	}

	logger.Info("synced user", "user_id", profile.ID, "name", profile.Name, "favorites", len(item.data.Favorites), "media_rows", len(item.data.Media), "follows", len(item.data.Follows))
	return nil
}

func averageDurationMS(total int64, count int64) int64 {
	if count <= 0 {
		return 0
	}
	return total / count
}

// executeBulkQuery sends a single aliased GraphQL query and returns the
// parsed result. It does not process media rows or follows -- callers
// use collectBulkMedia / collectBulkFollows for that.
func executeBulkQuery(
	ctx context.Context, client *graphQLClient,
	userID, perChunk, pageSize int,
	withUser bool,
	animeChunks, mangaChunks, followPages []int,
) (*bulkResult, error) {
	currentAnime := append([]int(nil), animeChunks...)
	currentManga := append([]int(nil), mangaChunks...)
	currentFollows := append([]int(nil), followPages...)

	for attempt := 0; attempt < 5; attempt++ {
		query := buildBulkQuery(userID, perChunk, pageSize, withUser, currentAnime, currentManga, currentFollows)
		var raw map[string]json.RawMessage
		if err := client.query(ctx, query, nil, &raw); err != nil {
			// If any aliased follow page is past the public-API cap, drop
			// over-cap follow pages and retry. This keeps the user's anime/
			// manga/profile data intact when their follow count exceeds the
			// 5000-edge ceiling.
			if anilisterr.IsPageCapError(err) && len(currentFollows) > 0 {
				trimmedFollows := currentFollows[:0]
				for _, p := range currentFollows {
					if p <= anilisterr.MaxPublicAPIPage {
						trimmedFollows = append(trimmedFollows, p)
					}
				}
				if len(trimmedFollows) < len(currentFollows) {
					client.logger.Warn(
						"dropping follow pages past AniList page cap",
						"user_id", userID,
						"follows_before", len(currentFollows),
						"follows_after", len(trimmedFollows),
					)
					currentFollows = trimmedFollows
					if len(currentFollows) == 0 && len(currentAnime) == 0 && len(currentManga) == 0 && !withUser {
						return &bulkResult{Anime: map[int]*mediaListCollection{}, Manga: map[int]*mediaListCollection{}, Follows: map[int]*followsPageResult{}}, nil
					}
					continue
				}
			}
			limit, got, ok := complexityErrorDetails(err)
			if !ok {
				return nil, err
			}
			client.logger.Warn(
				"bulk query rejected for complexity",
				"user_id", userID,
				"attempt", attempt+1,
				"limit", limit,
				"got", got,
				"estimated_cost", estimateBulkCost(withUser, currentAnime, currentManga, currentFollows),
				"with_user", withUser,
				"anime_chunks", currentAnime,
				"manga_chunks", currentManga,
				"follow_pages", currentFollows,
				"query", query,
			)
			nextAnime, nextManga, nextFollows, trimmed := trimBulkPlan(withUser, currentAnime, currentManga, currentFollows, limit, got)
			if !trimmed {
				return nil, err
			}
			client.logger.Warn(
				"trimmed bulk query after complexity rejection",
				"user_id", userID,
				"limit", limit,
				"got", got,
				"anime_before", len(currentAnime),
				"manga_before", len(currentManga),
				"follows_before", len(currentFollows),
				"anime_after", len(nextAnime),
				"manga_after", len(nextManga),
				"follows_after", len(nextFollows),
			)
			currentAnime, currentManga, currentFollows = nextAnime, nextManga, nextFollows
			continue
		}
		return parseBulkResult(raw)
	}
	return nil, fmt.Errorf("bulk query retry budget exhausted for user %d", userID)
}

func executeBulkQueryWithTimeoutFallback(
	ctx context.Context, client *graphQLClient,
	userID, perChunk, pageSize int,
	plan bulkQueryPlan,
) (*bulkResult, error) {
	res, err := executeBulkQuery(ctx, client, userID, perChunk, pageSize, plan.WithUser, plan.AnimeChunks, plan.MangaChunks, plan.FollowPages)
	if err == nil || !isBulkQueryTimeout(err) {
		return res, err
	}

	left, right, ok := splitBulkQueryPlan(plan)
	if !ok {
		return nil, err
	}

	client.logger.Warn(
		"splitting timed out bulk query",
		"user_id", userID,
		"with_user", plan.WithUser,
		"anime_chunks", plan.AnimeChunks,
		"manga_chunks", plan.MangaChunks,
		"follow_pages", plan.FollowPages,
		"left_anime", left.AnimeChunks,
		"left_manga", left.MangaChunks,
		"left_follows", left.FollowPages,
		"right_anime", right.AnimeChunks,
		"right_manga", right.MangaChunks,
		"right_follows", right.FollowPages,
		"error", err,
	)

	leftRes, leftErr := executeBulkQueryWithTimeoutFallback(ctx, client, userID, perChunk, pageSize, left)
	if leftErr != nil {
		return nil, leftErr
	}
	rightRes, rightErr := executeBulkQueryWithTimeoutFallback(ctx, client, userID, perChunk, pageSize, right)
	if rightErr != nil {
		return nil, rightErr
	}
	return mergeBulkResults(leftRes, rightRes), nil
}

// collectBulkMedia extracts media rows from a bulk result and returns the
// next chunk number that still needs fetching (0 = done).
func collectBulkMedia(res map[int]*mediaListCollection, chunks []int, mediaType, scoreFormat string) ([]mediaRow, int) {
	var rows []mediaRow
	next := 0
	for _, chunk := range chunks {
		coll := res[chunk]
		if coll == nil {
			continue
		}
		rows = append(rows, mediaRowsFromCollection(coll, mediaType, scoreFormat)...)
		if coll.HasNextChunk {
			next = chunk + 1
		} else {
			next = 0
		}
	}
	return rows, next
}

// collectBulkFollows extracts follow rows from a bulk result and returns
// the next page number that still needs fetching (0 = done). The next page
// is capped at AniList's public-API page ceiling — if a user has more than
// 5000 follows we stop rather than burn requests against guaranteed 400s.
func collectBulkFollows(res map[int]*followsPageResult, pages []int, pageSize int) ([]followRow, int) {
	var rows []followRow
	next := 0
	for _, page := range pages {
		fp := res[page]
		if fp == nil {
			continue
		}
		for i, node := range fp.Following {
			if node.ID <= 0 {
				continue
			}
			rows = append(rows, followRow{
				DstUserID: node.ID,
				Position:  ((page - 1) * pageSize) + i + 1,
			})
		}
		if fp.PageInfo.HasNextPage && page < anilisterr.MaxPublicAPIPage {
			next = page + 1
		} else {
			next = 0
		}
	}
	return rows, next
}

func dedupeFavoriteRows(rows []favoriteRow) []favoriteRow {
	if len(rows) < 2 {
		return rows
	}
	byKey := make(map[string]favoriteRow, len(rows))
	for _, row := range rows {
		key := row.MediaType + ":" + strconv.Itoa(row.MediaID)
		existing, ok := byKey[key]
		if !ok || row.Position < existing.Position {
			byKey[key] = row
		}
	}
	out := make([]favoriteRow, 0, len(byKey))
	for _, row := range byKey {
		out = append(out, row)
	}
	return out
}

func dedupeMediaRows(rows []mediaRow) []mediaRow {
	if len(rows) < 2 {
		return rows
	}
	byKey := make(map[string]mediaRow, len(rows))
	for _, row := range rows {
		key := row.MediaType + ":" + strconv.Itoa(row.MediaID)
		existing, ok := byKey[key]
		if !ok || shouldReplaceMediaRow(existing, row) {
			byKey[key] = row
		}
	}
	out := make([]mediaRow, 0, len(byKey))
	for _, row := range byKey {
		out = append(out, row)
	}
	return out
}

func dedupeFollowRows(rows []followRow) []followRow {
	if len(rows) < 2 {
		return rows
	}
	byDst := make(map[int]followRow, len(rows))
	for _, row := range rows {
		existing, ok := byDst[row.DstUserID]
		if !ok || row.Position < existing.Position {
			byDst[row.DstUserID] = row
		}
	}
	out := make([]followRow, 0, len(byDst))
	for _, row := range byDst {
		out = append(out, row)
	}
	return out
}

// specAlloc computes how many speculative anime/manga chunks and follow
// pages to request given a complexity budget.
//
// The allocation is skewed based on observed AniList user distributions:
//   - Anime is the main bottleneck (p99=4 chunks, heavy users reach 8-13)
//   - Manga is secondary (p99=2 chunks, rare outliers much higher)
//   - Follows are trivial (p99=1 page, max ~12)
//
// Strategy: cover follows and manga cheaply, then pour remaining budget
// into anime chunks to maximise the 1-call completion rate.
func specAlloc(budget int, withFollows bool) (a, m, f int) {
	// Follows: 2 pages covers well beyond p99 (=1).
	if withFollows {
		f = 2
	}
	// Manga: 3 chunks (1500 entries) covers past p99 (=860 entries).
	m = 3
	// Anime: everything left.
	used := m*qlCostMediaList + f*qlCostFollowPage
	a = (budget - used) / qlCostMediaList
	return a, m, f
}

// fetchUserDataAll fetches a user's complete list data (anime, manga, follows)
// using aliased bulk queries. When profile is nil the User sub-query is
// included in the first call; otherwise the full budget goes to data.
func fetchUserDataAll(ctx context.Context, client *graphQLClient, cfg scrapeConfig, userID int, profile *anilistUser) (*fetchedUserData, error) {
	withUser := profile == nil
	budget := qlBudget
	if withUser {
		budget -= qlCostUser
	}

	specA, specM, specF := specAlloc(budget, cfg.WithFollows)
	animeChunks := makeRange(1, specA)
	mangaChunks := makeRange(1, specM)
	followPages := makeRange(1, specF)

	res, err := executeBulkQueryWithTimeoutFallback(ctx, client, userID, cfg.PerChunk, cfg.PageSize, bulkQueryPlan{
		WithUser:    withUser,
		AnimeChunks: animeChunks,
		MangaChunks: mangaChunks,
		FollowPages: followPages,
	})
	if err != nil {
		return nil, err
	}

	// Resolve profile: either from the response or the caller-provided one.
	if withUser {
		if res.User == nil {
			return nil, fmt.Errorf("user id %d not found", userID)
		}
		profile = res.User
	}
	scoreFormat := profile.MediaListOptions.ScoreFormat

	// Collect first-call results with the correct score format.
	animeRows, nextAnime := collectBulkMedia(res.Anime, animeChunks, mediaTypeAnime, scoreFormat)
	mangaRows, nextManga := collectBulkMedia(res.Manga, mangaChunks, mediaTypeManga, scoreFormat)
	var follows []followRow
	var nextFollow int
	if cfg.WithFollows {
		follows, nextFollow = collectBulkFollows(res.Follows, followPages, cfg.PageSize)
	}

	// Follow-up calls for remaining data (rare for most users).
	for nextAnime > 0 || nextManga > 0 || nextFollow > 0 {
		wantA, wantM, wantF := 0, 0, 0
		if nextAnime > 0 {
			wantA = 19
		}
		if nextManga > 0 {
			wantM = 19
		}
		if nextFollow > 0 {
			// Large follow-only ranges are timing out and occasionally 500ing
			// even below the formal complexity budget, so cap them conservatively.
			wantF = maxFollowPagesPerRequest
		}
		a, m, f := planFetch(qlBudget, wantA, wantM, wantF)
		if a == 0 && m == 0 && f == 0 {
			break
		}
		ac := makeRange(nextAnime, a)
		mc := makeRange(nextManga, m)
		fp := makeRange(nextFollow, f)

		res, err = executeBulkQueryWithTimeoutFallback(ctx, client, profile.ID, cfg.PerChunk, cfg.PageSize, bulkQueryPlan{
			AnimeChunks: ac,
			MangaChunks: mc,
			FollowPages: fp,
		})
		if err != nil {
			return nil, err
		}

		moreAnime, na := collectBulkMedia(res.Anime, ac, mediaTypeAnime, scoreFormat)
		animeRows = append(animeRows, moreAnime...)
		nextAnime = na

		moreManga, nm := collectBulkMedia(res.Manga, mc, mediaTypeManga, scoreFormat)
		mangaRows = append(mangaRows, moreManga...)
		nextManga = nm

		moreFollows, nf := collectBulkFollows(res.Follows, fp, cfg.PageSize)
		follows = append(follows, moreFollows...)
		nextFollow = nf
	}

	return &fetchedUserData{
		Profile:   *profile,
		Favorites: dedupeFavoriteRows(buildFavoriteRows(*profile)),
		Media:     dedupeMediaRows(append(animeRows, mangaRows...)),
		Follows:   dedupeFollowRows(follows),
	}, nil
}

// fetchUserDataWithProfile fetches list data for a user whose profile was
// already retrieved (viewer auth or username lookup).
func fetchUserDataWithProfile(ctx context.Context, client *graphQLClient, cfg scrapeConfig, profile anilistUser) (*fetchedUserData, error) {
	return fetchUserDataAll(ctx, client, cfg, profile.ID, &profile)
}

// fetchUserDataBootstrap fetches the user profile and all list data in as
// few API calls as possible (typically one).
func fetchUserDataBootstrap(ctx context.Context, client *graphQLClient, cfg scrapeConfig, userID int) (*fetchedUserData, error) {
	return fetchUserDataAll(ctx, client, cfg, userID, nil)
}

func buildFavoriteRows(profile anilistUser) []favoriteRow {
	favorites := make([]favoriteRow, 0, len(profile.Favourites.Anime.Nodes)+len(profile.Favourites.Manga.Nodes))
	seen := make(map[string]bool, len(profile.Favourites.Anime.Nodes)+len(profile.Favourites.Manga.Nodes))

	appendNodes := func(nodes []mediaIDNode, mediaType string) {
		for i, node := range nodes {
			if node.ID <= 0 {
				continue
			}
			key := mediaType + ":" + strconv.Itoa(node.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			favorites = append(favorites, favoriteRow{
				MediaID:   node.ID,
				MediaType: mediaType,
				Position:  i + 1,
			})
		}
	}

	appendNodes(profile.Favourites.Anime.Nodes, mediaTypeAnime)
	appendNodes(profile.Favourites.Manga.Nodes, mediaTypeManga)

	return favorites
}

func fetchUserProfile(ctx context.Context, client *graphQLClient, task userTask) (anilistUser, error) {
	if task.UseViewer {
		var resp struct {
			Viewer *anilistUser `json:"Viewer"`
		}
		if err := client.query(ctx, viewerQuery, nil, &resp); err != nil {
			return anilistUser{}, err
		}
		if resp.Viewer == nil {
			return anilistUser{}, errors.New("viewer query returned null")
		}
		return *resp.Viewer, nil
	}

	if task.UserID > 0 {
		var resp struct {
			User *anilistUser `json:"User"`
		}
		if err := client.query(ctx, userByIDQuery, map[string]interface{}{"id": task.UserID}, &resp); err != nil {
			return anilistUser{}, err
		}
		if resp.User == nil {
			return anilistUser{}, fmt.Errorf("user id %d not found", task.UserID)
		}
		return *resp.User, nil
	}

	if task.Username != "" {
		var resp struct {
			User *anilistUser `json:"User"`
		}
		if err := client.query(ctx, userByNameQuery, map[string]interface{}{"name": task.Username}, &resp); err != nil {
			return anilistUser{}, err
		}
		if resp.User == nil {
			return anilistUser{}, fmt.Errorf("username %q not found", task.Username)
		}
		return *resp.User, nil
	}

	return anilistUser{}, errors.New("empty task")
}

func mediaRowsFromCollection(collection *mediaListCollection, mediaType, scoreFormat string) []mediaRow {
	if collection == nil {
		return nil
	}
	rowsByMediaID := make(map[int]mediaRow, 1024)
	for _, group := range collection.Lists {
		for _, entry := range group.Entries {
			if entry.Media.ID <= 0 {
				continue
			}
			scoreRaw, normalized := scorePointers(entry.Score, scoreFormat)
			customListsJSON := mustJSON(entry.CustomLists)
			advancedScoresJSON := mustJSON(entry.AdvancedScores)
			rawEntryJSON := mustJSON(entry)

			row := mediaRow{
				MediaID:               entry.Media.ID,
				MediaType:             mediaType,
				Status:                entry.Status,
				ScoreRaw:              scoreRaw,
				ScoreNormalized100:    normalized,
				Progress:              entry.Progress,
				ProgressVolumes:       entry.ProgressVolumes,
				RepeatCount:           entry.Repeat,
				Priority:              entry.Priority,
				Private:               entry.Private,
				HiddenFromStatusLists: entry.HiddenFromStatusLists,
				Notes:                 sanitizeNullableString(entry.Notes),
				StartedAt:             entry.StartedAt,
				CompletedAt:           entry.CompletedAt,
				CreatedAt:             entry.CreatedAt,
				UpdatedAt:             entry.UpdatedAt,
				ListName:              group.Name,
				IsCustomList:          group.IsCustomList,
				IsSplitCompletedList:  group.IsSplitCompletedList,
				CustomListsJSON:       customListsJSON,
				AdvancedScoresJSON:    advancedScoresJSON,
				RawEntryJSON:          rawEntryJSON,
			}
			if existing, ok := rowsByMediaID[entry.Media.ID]; !ok || shouldReplaceMediaRow(existing, row) {
				rowsByMediaID[entry.Media.ID] = row
			}
		}
	}

	rows := make([]mediaRow, 0, len(rowsByMediaID))
	for _, row := range rowsByMediaID {
		rows = append(rows, row)
	}
	return rows
}

func replaceUserData(ctx context.Context, pool *pgxpool.Pool, data *fetchedUserData, cfg scrapeConfig) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	profile := data.Profile
	animeCustomListsJSON := mustJSON(profile.MediaListOptions.AnimeList.CustomLists)
	animeSectionOrderJSON := mustJSON(profile.MediaListOptions.AnimeList.SectionOrder)
	animeAdvancedScoringJSON := mustJSON(profile.MediaListOptions.AnimeList.AdvancedScoring)
	mangaCustomListsJSON := mustJSON(profile.MediaListOptions.MangaList.CustomLists)
	mangaSectionOrderJSON := mustJSON(profile.MediaListOptions.MangaList.SectionOrder)
	mangaAdvancedScoringJSON := mustJSON(profile.MediaListOptions.MangaList.AdvancedScoring)
	rawProfileJSON := mustJSON(profile)

	_, err = tx.Exec(ctx, `
		INSERT INTO anilist_users (
			anilist_user_id, name, updated_at,
			score_format, row_order, anime_custom_lists, anime_section_order,
			anime_split_completed_section_by_format, anime_advanced_scoring,
			anime_advanced_scoring_enabled, manga_custom_lists, manga_section_order,
			manga_split_completed_section_by_format, manga_advanced_scoring,
			manga_advanced_scoring_enabled, last_scraped_at, raw_profile
		) VALUES (
			$1, $2, $3,
			$4, $5, $6::jsonb, $7::jsonb,
			$8, $9::jsonb, $10, $11::jsonb, $12::jsonb,
			$13, $14::jsonb, $15, CURRENT_TIMESTAMP, $16::jsonb
		)
		ON CONFLICT (anilist_user_id) DO UPDATE SET
			name = EXCLUDED.name,
			updated_at = EXCLUDED.updated_at,
			score_format = EXCLUDED.score_format,
			row_order = EXCLUDED.row_order,
			anime_custom_lists = EXCLUDED.anime_custom_lists,
			anime_section_order = EXCLUDED.anime_section_order,
			anime_split_completed_section_by_format = EXCLUDED.anime_split_completed_section_by_format,
			anime_advanced_scoring = EXCLUDED.anime_advanced_scoring,
			anime_advanced_scoring_enabled = EXCLUDED.anime_advanced_scoring_enabled,
			manga_custom_lists = EXCLUDED.manga_custom_lists,
			manga_section_order = EXCLUDED.manga_section_order,
			manga_split_completed_section_by_format = EXCLUDED.manga_split_completed_section_by_format,
			manga_advanced_scoring = EXCLUDED.manga_advanced_scoring,
			manga_advanced_scoring_enabled = EXCLUDED.manga_advanced_scoring_enabled,
			last_scraped_at = CURRENT_TIMESTAMP,
			raw_profile = EXCLUDED.raw_profile`,
		profile.ID, profile.Name, profile.UpdatedAt, profile.MediaListOptions.ScoreFormat, profile.MediaListOptions.RowOrder,
		animeCustomListsJSON, animeSectionOrderJSON, profile.MediaListOptions.AnimeList.SplitCompletedSectionByFormat,
		animeAdvancedScoringJSON, profile.MediaListOptions.AnimeList.AdvancedScoringEnabled,
		mangaCustomListsJSON, mangaSectionOrderJSON, profile.MediaListOptions.MangaList.SplitCompletedSectionByFormat,
		mangaAdvancedScoringJSON, profile.MediaListOptions.MangaList.AdvancedScoringEnabled, rawProfileJSON,
	)
	if err != nil {
		return fmt.Errorf("upsert anilist_users: %w", err)
	}

	for _, stmt := range []string{
		`DELETE FROM anilist_user_favorites WHERE anilist_user_id = $1`,
		`DELETE FROM anilist_user_media WHERE anilist_user_id = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, profile.ID); err != nil {
			return err
		}
	}
	if cfg.WithFollows {
		if _, err := tx.Exec(ctx, `DELETE FROM anilist_user_follows WHERE src_user_id = $1 AND edge_type = 'following'`, profile.ID); err != nil {
			return err
		}
	}

	if err := insertFavorites(ctx, tx, profile.ID, data.Favorites); err != nil {
		return err
	}
	if err := insertMedia(ctx, tx, profile.ID, data.Media); err != nil {
		return err
	}
	if cfg.WithFollows {
		if err := insertFollows(ctx, tx, profile.ID, data.Follows); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO anilist_user_import_state (anilist_user_id, last_user_updated_at, last_full_sync_at, last_status, last_error)
		VALUES ($1, $2, CURRENT_TIMESTAMP, 'ok', NULL)
		ON CONFLICT (anilist_user_id) DO UPDATE SET
			last_user_updated_at = EXCLUDED.last_user_updated_at,
			last_full_sync_at = EXCLUDED.last_full_sync_at,
			last_status = 'ok',
			last_error = NULL`,
		profile.ID, profile.UpdatedAt,
	); err != nil {
		return fmt.Errorf("update import state: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

func insertFavorites(ctx context.Context, tx pgx.Tx, userID int, rows []favoriteRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, row := range rows {
		batch.Queue(`
			INSERT INTO anilist_user_favorites (anilist_user_id, anilist_media_id, media_type, position)
			VALUES ($1, $2, $3, $4)`,
			userID, row.MediaID, row.MediaType, row.Position,
		)
	}
	results := tx.SendBatch(ctx, batch)
	for range rows {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("insert favorites: %w", err)
		}
	}
	if err := results.Close(); err != nil {
		return fmt.Errorf("close favorites batch: %w", err)
	}
	return nil
}

func insertMedia(ctx context.Context, tx pgx.Tx, userID int, rows []mediaRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, row := range rows {
		batch.Queue(`
			INSERT INTO anilist_user_media (
				anilist_user_id, anilist_media_id, media_type, status, score_raw, score_normalized_100,
				progress, progress_volumes, repeat_count, priority, private,
				hidden_from_status_lists, notes, started_at_year, started_at_month, started_at_day,
				completed_at_year, completed_at_month, completed_at_day, created_at, updated_at,
				list_name, is_custom_list, is_split_completed_list, custom_lists, advanced_scores, raw_entry
			) VALUES (
				$1, $2, $3, $4, $5, $6,
				$7, $8, $9, $10, $11,
				$12, $13, $14, $15, $16,
				$17, $18, $19, $20, $21,
				$22, $23, $24, $25::jsonb, $26::jsonb, $27::jsonb
			)`,
			userID, row.MediaID, row.MediaType, row.Status, row.ScoreRaw, row.ScoreNormalized100,
			row.Progress, row.ProgressVolumes, row.RepeatCount, row.Priority, row.Private,
			row.HiddenFromStatusLists, row.Notes, row.StartedAt.Year, row.StartedAt.Month, row.StartedAt.Day,
			row.CompletedAt.Year, row.CompletedAt.Month, row.CompletedAt.Day, row.CreatedAt, row.UpdatedAt,
			row.ListName, row.IsCustomList, row.IsSplitCompletedList, row.CustomListsJSON, row.AdvancedScoresJSON, row.RawEntryJSON,
		)
	}
	results := tx.SendBatch(ctx, batch)
	for range rows {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("insert media rows: %w", err)
		}
	}
	if err := results.Close(); err != nil {
		return fmt.Errorf("close media batch: %w", err)
	}
	return nil
}

func insertFollows(ctx context.Context, tx pgx.Tx, userID int, rows []followRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, row := range rows {
		batch.Queue(`
			INSERT INTO anilist_user_follows (src_user_id, dst_user_id, edge_type, position)
			VALUES ($1, $2, 'following', $3)`,
			userID, row.DstUserID, row.Position,
		)
	}
	results := tx.SendBatch(ctx, batch)
	for range rows {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("insert follow rows: %w", err)
		}
	}
	if err := results.Close(); err != nil {
		return fmt.Errorf("close follow batch: %w", err)
	}
	return nil
}

// isUserImported returns true if the user has already been successfully imported
// (status 'ok' or 'skipped'). Used to cheaply skip already-imported users when
// resuming a non-incremental discovery run.
func isUserImported(ctx context.Context, pool *pgxpool.Pool, userID int) (bool, error) {
	var exists bool
	err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM anilist_user_import_state WHERE anilist_user_id = $1 AND last_status IN ('ok', 'skipped'))`,
		userID,
	).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// filterUnimportedUsers takes a slice of user IDs and returns the subset that
// have NOT been successfully imported (i.e. no row with status 'ok' or 'skipped').
// One bulk query instead of N individual lookups.
func filterUnimportedUsers(ctx context.Context, pool *pgxpool.Pool, userIDs []int) (map[int]bool, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	rows, err := pool.Query(ctx,
		`SELECT anilist_user_id FROM anilist_user_import_state WHERE anilist_user_id = ANY($1) AND last_status IN ('ok', 'skipped')`,
		userIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	imported := make(map[int]bool, len(userIDs))
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		imported[id] = true
	}
	return imported, rows.Err()
}

func shouldSkipUser(ctx context.Context, pool *pgxpool.Pool, userID int, updatedAt *int, force bool) (bool, error) {
	if force || updatedAt == nil {
		return false, nil
	}
	var previous *int
	err := pool.QueryRow(ctx, `SELECT last_user_updated_at FROM anilist_user_import_state WHERE anilist_user_id = $1`, userID).Scan(&previous)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return previous != nil && *previous == *updatedAt, nil
}

func markStateRunning(ctx context.Context, pool *pgxpool.Pool, userID int) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO anilist_user_import_state (anilist_user_id, last_status)
		VALUES ($1, 'running')
		ON CONFLICT (anilist_user_id) DO UPDATE SET
			last_status = 'running',
			last_error = NULL`,
		userID,
	)
	return err
}

func markStateSkipped(ctx context.Context, pool *pgxpool.Pool, userID int, updatedAt *int) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO anilist_user_import_state (anilist_user_id, last_user_updated_at, last_full_sync_at, last_status, last_error)
		VALUES ($1, $2, CURRENT_TIMESTAMP, 'skipped', NULL)
		ON CONFLICT (anilist_user_id) DO UPDATE SET
			last_user_updated_at = EXCLUDED.last_user_updated_at,
			last_full_sync_at = EXCLUDED.last_full_sync_at,
			last_status = 'skipped',
			last_error = NULL`,
		userID, updatedAt,
	)
	return err
}

func markStateFailed(ctx context.Context, pool *pgxpool.Pool, userID int, failure error) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO anilist_user_import_state (anilist_user_id, last_status, last_error)
		VALUES ($1, 'failed', $2)
		ON CONFLICT (anilist_user_id) DO UPDATE SET
			last_status = 'failed',
			last_error = EXCLUDED.last_error`,
		userID, truncateString(failure.Error(), 4000),
	)
	return err
}

func upsertUserProfileOnly(ctx context.Context, pool *pgxpool.Pool, profile anilistUser) error {
	animeCustomListsJSON := mustJSON(profile.MediaListOptions.AnimeList.CustomLists)
	animeSectionOrderJSON := mustJSON(profile.MediaListOptions.AnimeList.SectionOrder)
	animeAdvancedScoringJSON := mustJSON(profile.MediaListOptions.AnimeList.AdvancedScoring)
	mangaCustomListsJSON := mustJSON(profile.MediaListOptions.MangaList.CustomLists)
	mangaSectionOrderJSON := mustJSON(profile.MediaListOptions.MangaList.SectionOrder)
	mangaAdvancedScoringJSON := mustJSON(profile.MediaListOptions.MangaList.AdvancedScoring)
	rawProfileJSON := mustJSON(profile)

	_, err := pool.Exec(ctx, `
		INSERT INTO anilist_users (
			anilist_user_id, name, updated_at,
			score_format, row_order, anime_custom_lists, anime_section_order,
			anime_split_completed_section_by_format, anime_advanced_scoring,
			anime_advanced_scoring_enabled, manga_custom_lists, manga_section_order,
			manga_split_completed_section_by_format, manga_advanced_scoring,
			manga_advanced_scoring_enabled, last_scraped_at, raw_profile
		) VALUES (
			$1, $2, $3,
			$4, $5, $6::jsonb, $7::jsonb,
			$8, $9::jsonb, $10, $11::jsonb, $12::jsonb,
			$13, $14::jsonb, $15, CURRENT_TIMESTAMP, $16::jsonb
		)
		ON CONFLICT (anilist_user_id) DO UPDATE SET
			name = EXCLUDED.name,
			updated_at = EXCLUDED.updated_at,
			score_format = EXCLUDED.score_format,
			row_order = EXCLUDED.row_order,
			anime_custom_lists = EXCLUDED.anime_custom_lists,
			anime_section_order = EXCLUDED.anime_section_order,
			anime_split_completed_section_by_format = EXCLUDED.anime_split_completed_section_by_format,
			anime_advanced_scoring = EXCLUDED.anime_advanced_scoring,
			anime_advanced_scoring_enabled = EXCLUDED.anime_advanced_scoring_enabled,
			manga_custom_lists = EXCLUDED.manga_custom_lists,
			manga_section_order = EXCLUDED.manga_section_order,
			manga_split_completed_section_by_format = EXCLUDED.manga_split_completed_section_by_format,
			manga_advanced_scoring = EXCLUDED.manga_advanced_scoring,
			manga_advanced_scoring_enabled = EXCLUDED.manga_advanced_scoring_enabled,
			last_scraped_at = CURRENT_TIMESTAMP,
			raw_profile = EXCLUDED.raw_profile`,
		profile.ID, profile.Name, profile.UpdatedAt, profile.MediaListOptions.ScoreFormat, profile.MediaListOptions.RowOrder,
		animeCustomListsJSON, animeSectionOrderJSON, profile.MediaListOptions.AnimeList.SplitCompletedSectionByFormat,
		animeAdvancedScoringJSON, profile.MediaListOptions.AnimeList.AdvancedScoringEnabled,
		mangaCustomListsJSON, mangaSectionOrderJSON, profile.MediaListOptions.MangaList.SplitCompletedSectionByFormat,
		mangaAdvancedScoringJSON, profile.MediaListOptions.MangaList.AdvancedScoringEnabled, rawProfileJSON,
	)
	if err != nil {
		return fmt.Errorf("upsert user profile: %w", err)
	}
	return nil
}

// loadExplicitTasks loads tasks from inline args, files, and OAuth token.
// Returns an empty slice if no explicit sources are provided (caller should use discovery).
func loadExplicitTasks(cfg scrapeConfig) ([]userTask, error) {
	var tasks []userTask

	// Inline comma-separated IDs.
	if cfg.UserIDs != "" {
		for _, raw := range strings.Split(cfg.UserIDs, ",") {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			id, err := strconv.Atoi(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid user id %q: %w", raw, err)
			}
			tasks = append(tasks, userTask{UserID: id})
		}
	}

	// Inline comma-separated usernames.
	if cfg.Usernames != "" {
		for _, raw := range strings.Split(cfg.Usernames, ",") {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			tasks = append(tasks, userTask{Username: raw})
		}
	}

	// File-based IDs.
	if cfg.UserIDsFile != "" {
		lines, err := readLines(cfg.UserIDsFile)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			id, err := strconv.Atoi(line)
			if err != nil {
				return nil, fmt.Errorf("invalid user id %q: %w", line, err)
			}
			tasks = append(tasks, userTask{UserID: id})
		}
	}

	// File-based usernames.
	if cfg.UsernamesFile != "" {
		lines, err := readLines(cfg.UsernamesFile)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			tasks = append(tasks, userTask{Username: line})
		}
	}

	if cfg.Token != "" {
		tasks = append(tasks, userTask{UseViewer: true})
	}

	return dedupeTasks(tasks), nil
}

// discoverUserTasksStreaming pages through AniList's user listing and pushes
// discovered users directly into taskChan so workers can start processing.
// Incremental mode stays single-threaded to preserve the stop_at_id behavior.
func discoverUserTasksStreaming(ctx context.Context, pool *pgxpool.Pool, workers []*proxy.Worker, cfg scrapeConfig, taskChan chan<- userTask, pgTracker *pageTracker, useIDRange bool, logger *slog.Logger) {
	seen := make(map[int]bool)
	queued := 0
	stopAtID := 0
	sort := "ID"

	if cfg.IncrementalPages {
		sort = "ID_DESC"
		var err error
		stopAtID, err = getMaxImportedUserID(ctx, pool, logger)
		if err != nil {
			logger.Error("load incremental cutoff failed", "error", err)
			return
		}
		logger.Info("legacy page-incremental discovery enabled", "stop_at_id", stopAtID, "start_page", cfg.StartPage)
	}

	if len(workers) == 0 {
		workers = []*proxy.Worker{proxy.NewWorker("", cfg.MinInterval, proxy.WithTimeout(defaultTimeout))}
	}

	clients := make([]*graphQLClient, len(workers))
	for i, w := range workers {
		clients[i] = &graphQLClient{
			worker: w,
			token:  cfg.Token,
			logger: logger.With("worker", i, "phase", "discover"),
		}
	}
	// Legacy descending-page incremental: only when explicitly opted in via
	// --incremental-pages. Capped at AniList's public-API page ceiling (100),
	// so practical reachability is the top ~5000 users.
	if cfg.IncrementalPages {
		discoverUsersSequential(ctx, pool, clients[0], cfg, taskChan, logger, seen, &queued, stopAtID)
		return
	}

	if useIDRange {
		discoverUsersByIDRange(ctx, pool, clients, cfg, taskChan, pgTracker, logger, seen, &queued)
		return
	}

	discoverUsersBatched(ctx, pool, clients, cfg, taskChan, pgTracker, logger, seen, &queued, sort)
}

func discoverUsersSequential(ctx context.Context, pool *pgxpool.Pool, client *graphQLClient, cfg scrapeConfig, taskChan chan<- userTask, logger *slog.Logger, seen map[int]bool, queued *int, stopAtID int) {
	sort := []string{"ID"}
	if cfg.IncrementalPages {
		sort = []string{"ID_DESC"}
	}
	for page := cfg.StartPage; cfg.EndPage == 0 || page <= cfg.EndPage; page++ {
		if page > anilisterr.MaxPublicAPIPage {
			logger.Info("discover users reached AniList page cap; stopping", "page", page, "cap", anilisterr.MaxPublicAPIPage)
			break
		}
		var resp usersPageResponse
		err := client.query(ctx, usersPageQuery, map[string]interface{}{
			"page":    page,
			"perPage": cfg.DiscoverPerPage,
			"sort":    sort,
		}, &resp)
		if err != nil {
			if anilisterr.IsPageCapError(err) {
				logger.Info("discover users hit AniList page cap; stopping", "page", page)
				break
			}
			logger.Error("discover users page failed", "page", page, "error", err)
			break
		}

		if len(resp.Page.Users) == 0 {
			logger.Info("user discovery finished", "page", page, "reason", "empty page")
			break
		}

		reachedExisting := false
		for _, user := range resp.Page.Users {
			if user.ID <= 0 || seen[user.ID] {
				continue
			}
			if cfg.IncrementalPages && stopAtID > 0 && user.ID <= stopAtID {
				reachedExisting = true
				break
			}
			seen[user.ID] = true
			task := userTask{UserID: user.ID, Username: user.Name}
			if cfg.IncrementalPages {
				task.KnownUpdatedAt = user.UpdatedAt
			}
			taskChan <- task
			*queued = *queued + 1
			if cfg.MaxUsers > 0 && *queued >= cfg.MaxUsers {
				logger.Info("user discovery capped", "page", page, "max_users", cfg.MaxUsers, "queued", *queued)
				return
			}
		}

		logger.Info("discovered users", "page", page, "page_users", len(resp.Page.Users), "queued", *queued)
		saveScrapeCheckpoint(ctx, pool, "discovery", page+1)
		if reachedExisting {
			logger.Info("incremental discovery reached existing users", "page", page, "stop_at_id", stopAtID, "queued", *queued)
			return
		}

		if !resp.Page.PageInfo.HasNextPage {
			break
		}
	}

	logger.Info("user discovery complete", "total_queued", *queued)
}

func discoverUsersBatched(ctx context.Context, pool *pgxpool.Pool, clients []*graphQLClient, cfg scrapeConfig, taskChan chan<- userTask, pgTracker *pageTracker, logger *slog.Logger, seen map[int]bool, queued *int, sort string) {
	type batchResult struct {
		raw       map[int]*discoveryPageResult
		usedPages []int
		err       error
	}

	page := cfg.StartPage
	batchPages := defaultDiscoveryBatchPages
	reducedSuccesses := 0
	consecutiveErrors := 0
	const maxConsecutiveErrors = 5

	for cfg.EndPage == 0 || page <= cfg.EndPage {
		if page > anilisterr.MaxPublicAPIPage {
			logger.Info("discover users reached AniList page cap; stopping", "page", page, "cap", anilisterr.MaxPublicAPIPage)
			break
		}
		// Build one page range per client, advancing sequentially.
		type batchJob struct {
			pages  []int
			client *graphQLClient
		}
		var jobs []batchJob
		nextPage := page
		for i := 0; i < len(clients); i++ {
			var pages []int
			for j := 0; j < batchPages; j++ {
				p := nextPage + j
				if cfg.EndPage > 0 && p > cfg.EndPage {
					break
				}
				if p > anilisterr.MaxPublicAPIPage {
					break
				}
				pages = append(pages, p)
			}
			if len(pages) == 0 {
				break
			}
			jobs = append(jobs, batchJob{pages: pages, client: clients[i]})
			nextPage = pages[len(pages)-1] + 1
		}
		if len(jobs) == 0 {
			break
		}

		// Fire all batches in parallel.
		results := make([]batchResult, len(jobs))
		var wg sync.WaitGroup
		for i, job := range jobs {
			wg.Add(1)
			go func(idx int, j batchJob) {
				defer wg.Done()
				raw, usedPages, err := executeDiscoveryBatch(ctx, j.client, j.pages, cfg.DiscoverPerPage, sort)
				results[idx] = batchResult{raw: raw, usedPages: usedPages, err: err}
			}(i, job)
		}
		wg.Wait()

		// Process results in page order; stop at first error.
		stop := false
		hadError := false
		for ri, res := range results {
			if res.err != nil {
				if anilisterr.IsPageCapError(res.err) {
					logger.Info("discovery batch hit AniList page cap; stopping",
						"page_start", jobs[ri].pages[0],
						"page_end", jobs[ri].pages[len(jobs[ri].pages)-1])
					stop = true
					break
				}
				hadError = true
				if isDiscoveryBatchTimeout(res.err) && batchPages > 1 {
					nextBatchPages := max(1, batchPages/4)
					if nextBatchPages == batchPages {
						nextBatchPages = batchPages - 1
					}
					logger.Warn("discovery batch timed out; shrinking batch size",
						"page_start", jobs[ri].pages[0],
						"page_end", jobs[ri].pages[len(jobs[ri].pages)-1],
						"pages_before", batchPages,
						"pages_after", nextBatchPages,
						"error", res.err,
					)
					batchPages = nextBatchPages
					reducedSuccesses = 0
				} else {
					consecutiveErrors++
					if consecutiveErrors >= maxConsecutiveErrors {
						logger.Error("discovery giving up after consecutive errors",
							"page_start", jobs[ri].pages[0],
							"page_end", jobs[ri].pages[len(jobs[ri].pages)-1],
							"consecutive_errors", consecutiveErrors, "error", res.err)
						stop = true
					} else {
						backoff := time.Duration(consecutiveErrors) * 10 * time.Second
						logger.Warn("discovery batch failed; retrying after backoff",
							"page_start", jobs[ri].pages[0],
							"page_end", jobs[ri].pages[len(jobs[ri].pages)-1],
							"consecutive_errors", consecutiveErrors, "backoff", backoff, "error", res.err)
						time.Sleep(backoff)
					}
				}
				// Retry from this batch's start page.
				page = jobs[ri].pages[0]
				break
			}

			consecutiveErrors = 0
			// Collect all candidate user IDs across pages for a bulk import check.
			type pageUsers struct {
				page  int
				users []discoveredUser
				last  bool // no more pages after this
			}
			var pages []pageUsers
			for _, batchPage := range res.usedPages {
				resp := res.raw[batchPage]
				if resp == nil || len(resp.Users) == 0 {
					logger.Info("user discovery finished", "page", batchPage, "reason", "empty page")
					stop = true
					break
				}
				pu := pageUsers{page: batchPage, users: resp.Users, last: !resp.PageInfo.HasNextPage}
				pages = append(pages, pu)
				if pu.last {
					break
				}
			}

			// Bulk check which users are already imported.
			var candidateIDs []int
			for _, pu := range pages {
				for _, user := range pu.users {
					if user.ID > 0 && !seen[user.ID] {
						candidateIDs = append(candidateIDs, user.ID)
					}
				}
			}
			imported, bulkErr := filterUnimportedUsers(ctx, pool, candidateIDs)
			if bulkErr != nil {
				logger.Warn("bulk import check failed; enqueuing all candidates", "error", bulkErr)
				imported = nil
			}

			// Enqueue unimported users page-by-page, registering with page tracker.
			for _, pu := range pages {
				enqueued := 0
				for _, user := range pu.users {
					if user.ID <= 0 || seen[user.ID] {
						continue
					}
					if imported != nil && imported[user.ID] {
						continue
					}
					seen[user.ID] = true
					taskChan <- userTask{UserID: user.ID, Username: user.Name, DiscoveryPage: pu.page}
					enqueued++
					*queued = *queued + 1
					if cfg.MaxUsers > 0 && *queued >= cfg.MaxUsers {
						if enqueued > 0 {
							pgTracker.Register(pu.page, enqueued)
						}
						logger.Info("user discovery capped", "max_users", cfg.MaxUsers, "queued", *queued)
						return
					}
				}
				if enqueued > 0 {
					pgTracker.Register(pu.page, enqueued)
				} else {
					// All users on this page were already imported — mark page as
					// instantly complete so the watermark can advance past it.
					pgTracker.Register(pu.page, 1)
					pgTracker.Complete(pu.page)
				}
				logger.Info("discovered users", "page", pu.page, "page_users", len(pu.users), "enqueued", enqueued, "queued", *queued)
				if pu.last {
					stop = true
				}
			}
			if stop {
				break
			}
			// Advance page past this batch's last processed page.
			page = res.usedPages[len(res.usedPages)-1] + 1
		}
		if stop {
			break
		}
		if hadError {
			continue // retry from the failed batch's start page
		}

		// All batches succeeded — try to recover batch size if reduced.
		if batchPages < defaultDiscoveryBatchPages {
			reducedSuccesses++
			if reducedSuccesses >= 4 {
				expandedBatchPages := min(defaultDiscoveryBatchPages, max(batchPages+1, batchPages*4))
				if expandedBatchPages > batchPages {
					logger.Info("discovery batch size recovered after successful reduced batches",
						"pages_before", batchPages,
						"pages_after", expandedBatchPages,
						"successful_batches", reducedSuccesses,
					)
					batchPages = expandedBatchPages
				}
				reducedSuccesses = 0
			}
		}
	}
	logger.Info("user discovery complete", "total_queued", *queued)
}

// ---------------------------------------------------------------------------
// ID-range discovery: sweeps user IDs directly instead of using OFFSET pagination.
// Each query uses aliased User(id: N) lookups — constant time regardless of ID.
// ---------------------------------------------------------------------------

// getMaxAnilistUserID queries AniList for the highest existing user ID.
func getMaxAnilistUserID(ctx context.Context, client *graphQLClient) (int, error) {
	var resp usersPageResponse
	err := client.query(ctx, usersPageQuery, map[string]interface{}{
		"page":    1,
		"perPage": 1,
		"sort":    []string{"ID_DESC"},
	}, &resp)
	if err != nil {
		return 0, fmt.Errorf("query max anilist user id: %w", err)
	}
	if len(resp.Page.Users) == 0 {
		return 0, fmt.Errorf("no users returned from AniList")
	}
	return resp.Page.Users[0].ID, nil
}

// buildIDRangeQuery constructs a GraphQL query with aliased Page(id:N) lookups
// for each ID in the given slice. Using Page instead of User avoids the problem
// where a single deleted user returns HTTP 404 and nulls out all other aliases.
// With Page, deleted users simply return an empty users array.
func buildIDRangeQuery(ids []int) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, id := range ids {
		fmt.Fprintf(&b, "  u%d: Page(page:1,perPage:1) { users(id: %d) { id name updatedAt } }\n", id, id)
	}
	b.WriteString("}")
	return b.String()
}

// executeIDRangeQuery fires a single GraphQL query for the given user IDs and
// returns discovered users. Null/missing users (Not Found) are silently skipped.
// Unlike the standard query method, this tolerates "Not Found" errors since
// deleted/banned users return null data alongside errors for other valid aliases.
func executeIDRangeQuery(ctx context.Context, client *graphQLClient, ids []int) ([]discoveredUser, error) {
	query := buildIDRangeQuery(ids)

	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.MaxDelay = 30 * time.Second
	cfg.Jitter = false

	var users []discoveredUser
	err := retry.Do(cfg, func(_ int) error {
		body, err := client.do(ctx, graphQLRequest{Query: query})
		if err != nil {
			return err
		}

		var envelope graphQLEnvelope[map[string]json.RawMessage]
		if err := json.Unmarshal(body, &envelope); err != nil {
			return retry.Permanent(fmt.Errorf("decode envelope: %w", err))
		}

		// Check for real errors (not just "Not Found" for missing users).
		for _, e := range envelope.Errors {
			lower := strings.ToLower(e.Message)
			if strings.Contains(lower, "not found") || strings.Contains(lower, "private") {
				continue // expected for deleted/banned/private users
			}
			if strings.Contains(lower, "complexity") {
				return retry.Permanent(fmt.Errorf("complexity error: %s", e.Message))
			}
			// Rate limit or other transient error — retry.
			return fmt.Errorf("graphql error: %s", e.Message)
		}

		if envelope.Data == nil {
			return retry.Permanent(fmt.Errorf("AniList returned nil data with no actionable errors"))
		}

		users = nil
		for _, id := range ids {
			key := fmt.Sprintf("u%d", id)
			data := envelope.Data[key]
			if len(data) == 0 || string(data) == "null" {
				continue
			}
			// Each alias returns {"users": [...]}, parse the wrapper.
			var page struct {
				Users []discoveredUser `json:"users"`
			}
			if err := json.Unmarshal(data, &page); err != nil {
				continue
			}
			for _, user := range page.Users {
				if user.ID > 0 {
					users = append(users, user)
				}
			}
		}
		return nil
	})
	return users, err
}

// discoverUsersByIDRange sweeps through AniList user IDs from cfg.StartID to
// cfg.EndID (or max AniList user ID), using aliased User(id:N) queries for
// constant-time lookups regardless of ID magnitude.
func discoverUsersByIDRange(ctx context.Context, pool *pgxpool.Pool, clients []*graphQLClient, cfg scrapeConfig, taskChan chan<- userTask, pgTracker *pageTracker, logger *slog.Logger, seen map[int]bool, queued *int) {
	endID := cfg.EndID
	if endID == 0 {
		maxID, err := getMaxAnilistUserID(ctx, clients[0])
		if err != nil {
			logger.Error("failed to get max AniList user ID", "error", err)
			return
		}
		endID = maxID
		logger.Info("ID-range discovery: queried max user ID", "max_id", maxID)
	}

	startID := cfg.StartID
	if startID <= 0 {
		startID = 1
	}
	batchSize := defaultIDRangeBatchSize
	consecutiveErrors := 0
	const maxConsecutiveErrors = 5

	logger.Info("ID-range discovery starting", "start_id", startID, "end_id", endID, "batch_size", batchSize, "workers", len(clients))

	for currentID := startID; currentID <= endID; {
		// Build one ID range per client, advancing sequentially.
		type rangeJob struct {
			ids     []int
			startID int
			endID   int
			client  *graphQLClient
		}
		var jobs []rangeJob
		nextID := currentID
		for i := 0; i < len(clients) && nextID <= endID; i++ {
			rangeStart := nextID
			rangeEnd := min(nextID+batchSize-1, endID)
			ids := make([]int, 0, rangeEnd-rangeStart+1)
			for id := rangeStart; id <= rangeEnd; id++ {
				ids = append(ids, id)
			}
			jobs = append(jobs, rangeJob{ids: ids, startID: rangeStart, endID: rangeEnd, client: clients[i]})
			nextID = rangeEnd + 1
		}
		if len(jobs) == 0 {
			break
		}

		// Fire all ranges in parallel.
		type rangeResult struct {
			users   []discoveredUser
			startID int
			endID   int
			err     error
		}
		results := make([]rangeResult, len(jobs))
		var wg sync.WaitGroup
		for i, job := range jobs {
			wg.Add(1)
			go func(idx int, j rangeJob) {
				defer wg.Done()
				users, err := executeIDRangeQuery(ctx, j.client, j.ids)
				results[idx] = rangeResult{users: users, startID: j.startID, endID: j.endID, err: err}
			}(i, job)
		}
		wg.Wait()

		// Process results in order; stop at first hard error.
		stop := false
		hadError := false
		for ri, res := range results {
			if res.err != nil {
				hadError = true
				consecutiveErrors++
				if consecutiveErrors >= maxConsecutiveErrors {
					logger.Error("ID-range discovery giving up after consecutive errors",
						"start_id", res.startID, "end_id", res.endID,
						"consecutive_errors", consecutiveErrors, "error", res.err)
					stop = true
				} else {
					backoff := time.Duration(consecutiveErrors) * 10 * time.Second
					logger.Warn("ID-range discovery batch failed; retrying after backoff",
						"start_id", res.startID, "end_id", res.endID,
						"consecutive_errors", consecutiveErrors, "backoff", backoff, "error", res.err)
					time.Sleep(backoff)
				}
				currentID = jobs[ri].startID
				break
			}

			consecutiveErrors = 0

			// Bulk check which users are already imported.
			var candidateIDs []int
			for _, user := range res.users {
				if user.ID > 0 && !seen[user.ID] {
					candidateIDs = append(candidateIDs, user.ID)
				}
			}
			imported, bulkErr := filterUnimportedUsers(ctx, pool, candidateIDs)
			if bulkErr != nil {
				logger.Warn("bulk import check failed; enqueuing all candidates", "error", bulkErr)
				imported = nil
			}

			// Enqueue unimported users. Use startID as the "page" key for the tracker.
			enqueued := 0
			for _, user := range res.users {
				if user.ID <= 0 || seen[user.ID] {
					continue
				}
				if imported != nil && imported[user.ID] {
					continue
				}
				seen[user.ID] = true
				taskChan <- userTask{UserID: user.ID, Username: user.Name, DiscoveryPage: res.startID}
				enqueued++
				*queued = *queued + 1
				if cfg.MaxUsers > 0 && *queued >= cfg.MaxUsers {
					if enqueued > 0 {
						pgTracker.Register(res.startID, enqueued)
					}
					logger.Info("user discovery capped", "max_users", cfg.MaxUsers, "queued", *queued)
					return
				}
			}
			if enqueued > 0 {
				pgTracker.Register(res.startID, enqueued)
			} else {
				// All users in this range were missing or already imported.
				pgTracker.Register(res.startID, 1)
				pgTracker.Complete(res.startID)
			}

			logger.Info("discovered users (ID range)", "start_id", res.startID, "end_id", res.endID,
				"found", len(res.users), "enqueued", enqueued, "queued", *queued)

			// Advance past this range.
			currentID = res.endID + 1
		}
		if stop {
			break
		}
		if hadError {
			continue
		}
	}
	logger.Info("ID-range discovery complete", "total_queued", *queued)
}

func isDiscoveryBatchTimeout(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "context deadline exceeded") ||
		strings.Contains(msg, "client.timeout exceeded while awaiting headers") ||
		strings.Contains(msg, "timeout")
}

func isBulkQueryTimeout(err error) bool {
	return isDiscoveryBatchTimeout(err)
}

func executeDiscoveryBatch(ctx context.Context, client *graphQLClient, pages []int, perPage int, sort string) (map[int]*discoveryPageResult, []int, error) {
	currentPages := append([]int(nil), pages...)
	for attempt := 0; attempt < 6; attempt++ {
		query := buildDiscoveryBatchQuery(currentPages, perPage, sort)
		var raw map[string]json.RawMessage
		if err := client.query(ctx, query, nil, &raw); err != nil {
			limit, got, ok := complexityErrorDetails(err)
			if !ok || len(currentPages) <= 1 {
				return nil, nil, err
			}
			nextCount := len(currentPages) - 1
			if got > 0 && limit > 0 {
				nextCount = max(1, (len(currentPages)*limit)/got)
			}
			if nextCount >= len(currentPages) {
				nextCount = len(currentPages) - 1
			}
			client.logger.Warn("discovery batch rejected for complexity",
				"attempt", attempt+1,
				"limit", limit,
				"got", got,
				"pages_before", len(currentPages),
				"pages_after", nextCount,
				"page_start", currentPages[0],
				"page_end", currentPages[len(currentPages)-1],
			)
			currentPages = currentPages[:nextCount]
			continue
		}

		out := make(map[int]*discoveryPageResult, len(currentPages))
		for _, page := range currentPages {
			key := fmt.Sprintf("p%d", page)
			data := raw[key]
			if len(data) == 0 {
				continue
			}
			var resp discoveryPageResult
			if err := json.Unmarshal(data, &resp); err != nil {
				return nil, nil, fmt.Errorf("parse discovery page %d: %w", page, err)
			}
			out[page] = &resp
		}
		return out, currentPages, nil
	}
	return nil, nil, fmt.Errorf("discovery batch retry budget exhausted for pages %v", pages)
}

func ensureScrapeCheckpointTable(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS scraper_checkpoint (
			key   TEXT PRIMARY KEY,
			value INT  NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`)
	return err
}

func saveScrapeCheckpoint(ctx context.Context, pool *pgxpool.Pool, key string, page int) {
	_, _ = pool.Exec(ctx, `
		INSERT INTO scraper_checkpoint (key, value, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = NOW()`, key, page)
}

func loadScrapeCheckpoint(ctx context.Context, pool *pgxpool.Pool, key string) (int, error) {
	var page int
	err := pool.QueryRow(ctx, `SELECT value FROM scraper_checkpoint WHERE key = $1`, key).Scan(&page)
	if err != nil {
		return 0, err
	}
	return page, nil
}

func getMaxImportedUserID(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) (int, error) {
	var maxID *int
	err := pool.QueryRow(ctx, `SELECT MAX(anilist_user_id) FROM anilist_users`).Scan(&maxID)
	if err != nil {
		return 0, fmt.Errorf("query max imported user id: %w", err)
	}
	if maxID == nil {
		logger.Info("incremental discovery has no local users yet; full descending discovery will run")
		return 0, nil
	}
	return *maxID, nil
}

func splitDiscoveryWorkers(workers []*proxy.Worker, incremental bool) (discovery []*proxy.Worker, scrape []*proxy.Worker) {
	if len(workers) == 0 {
		return []*proxy.Worker{}, []*proxy.Worker{}
	}
	if len(workers) == 1 {
		return workers[:1], workers[:1]
	}
	discoveryCount := defaultDiscoveryWorkers
	if incremental {
		discoveryCount = 1
	}
	if discoveryCount >= len(workers) {
		discoveryCount = len(workers) - 1
	}
	if discoveryCount < 1 {
		discoveryCount = 1
	}
	return workers[:discoveryCount], workers[discoveryCount:]
}

func dedupeTasks(tasks []userTask) []userTask {
	seen := make(map[string]bool, len(tasks))
	out := make([]userTask, 0, len(tasks))
	for _, task := range tasks {
		key := "viewer"
		if task.UserID > 0 {
			key = fmt.Sprintf("id:%d", task.UserID)
		} else if task.Username != "" {
			key = "name:" + strings.ToLower(task.Username)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, task)
	}
	return out
}

func readLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rawLines := strings.Split(string(data), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func (c *graphQLClient) query(ctx context.Context, query string, variables map[string]interface{}, out interface{}) error {
	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.MaxDelay = 30 * time.Second
	cfg.Jitter = false

	var finalErr error
	err := retry.Do(cfg, func(_ int) error {
		body, err := c.do(ctx, graphQLRequest{Query: query, Variables: variables})
		if err != nil {
			finalErr = err
			return err
		}

		var envelope graphQLEnvelope[json.RawMessage]
		if err := json.Unmarshal(body, &envelope); err != nil {
			return retry.Permanent(fmt.Errorf("decode envelope: %w", err))
		}
		if len(envelope.Errors) > 0 {
			msgs := make([]string, 0, len(envelope.Errors))
			for _, item := range envelope.Errors {
				if item.Message != "" {
					msgs = append(msgs, item.Message)
				}
			}
			msg := strings.Join(msgs, "; ")
			if msg == "" {
				msg = "graphql error"
			}
			finalErr = errors.New(msg)
			if strings.Contains(strings.ToLower(msg), "not found") || strings.Contains(strings.ToLower(msg), "private") {
				return retry.Permanent(finalErr)
			}
			return finalErr
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return retry.Permanent(fmt.Errorf("decode payload: %w", err))
		}
		finalErr = nil
		return nil
	})
	if err != nil {
		if finalErr != nil {
			return finalErr
		}
		return err
	}
	return nil
}

func (c *graphQLClient) do(ctx context.Context, payload graphQLRequest) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		globalStats.RecordFailure()
		return nil, retry.Permanent(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, anilistAPIURL, bytes.NewBuffer(body))
	if err != nil {
		globalStats.RecordFailure()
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
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.worker.Do(req)
	if err != nil {
		globalStats.RecordFailure()
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		wait := retry.RetryAfterDelay(resp, 60*time.Second)
		c.logger.Warn("AniList rate limited", "wait", wait.String())
		time.Sleep(wait)
		globalStats.RecordFailure()
		return nil, fmt.Errorf("rate limited (429)")
	}
	if retry.IsRetryableHTTPStatus(resp.StatusCode) || resp.StatusCode == http.StatusForbidden {
		globalStats.RecordFailure()
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		globalStats.RecordFailure()
		return nil, retry.Permanent(fmt.Errorf("status %d", resp.StatusCode))
	}
	// AniList returns HTTP 404 when ANY alias in a batched query targets a
	// deleted/nonexistent user, even if other aliases succeed. The response
	// body still contains valid data for existing users, so we read it
	// instead of bailing out.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		globalStats.RecordFailure()
		return nil, retry.Permanent(fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data))))
	}

	globalStats.RecordSuccess()
	reader, derr := decompressedReader(resp)
	if derr != nil {
		return nil, retry.Permanent(derr)
	}
	defer func() { _ = reader.Close() }()
	return io.ReadAll(reader)
}

// decompressedReader wraps resp.Body based on Content-Encoding.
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

func mustJSON(v interface{}) []byte {
	if v == nil {
		return []byte("null")
	}
	data, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return data
}

func scorePointers(raw float64, format string) (*float64, *float64) {
	if raw <= 0 {
		return nil, nil
	}
	rawCopy := raw
	normalized := normalizeScore(raw, format)
	return &rawCopy, normalized
}

func normalizeScore(raw float64, format string) *float64 {
	if raw <= 0 {
		return nil
	}
	var v float64
	switch format {
	case "POINT_100":
		v = raw
	case "POINT_10_DECIMAL", "POINT_10":
		v = raw * 10
	case "POINT_5":
		v = raw * 20
	case "POINT_3":
		switch {
		case raw <= 1:
			v = 33
		case raw <= 2:
			v = 67
		default:
			v = 100
		}
	default:
		return nil
	}
	return &v
}

func sanitizeNullableString(s *string) *string {
	if s == nil {
		return nil
	}
	trimmed := strings.TrimSpace(strings.ReplaceAll(*s, "\x00", ""))
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func shouldReplaceMediaRow(existing, incoming mediaRow) bool {
	switch {
	case existing.UpdatedAt == nil && incoming.UpdatedAt != nil:
		return true
	case existing.UpdatedAt != nil && incoming.UpdatedAt == nil:
		return false
	case existing.UpdatedAt != nil && incoming.UpdatedAt != nil && *incoming.UpdatedAt > *existing.UpdatedAt:
		return true
	}
	return existing.ListName == "" && incoming.ListName != ""
}
