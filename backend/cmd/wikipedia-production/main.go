package main

// wikipedia_production.go
//
// Scrapes the "Production" section from English Wikipedia articles for anime
// that have a wikipedia_en URL in the database.
//
// Input:  CSV with columns: anilist_id, wikipedia_en
//         (export from DB: SELECT anilist_id, wikipedia_en FROM anime WHERE wikipedia_en IS NOT NULL)
//
// Output: CSV with columns: anilist_id, wikipedia_url, production_html
//
// Uses the MediaWiki Parse API:
//   1. GET action=parse&page=TITLE&prop=sections  → find "Production" section index
//   2. GET action=parse&page=TITLE&section=N&prop=text → get section HTML
//
// Build & run:
//   go build -o wikipedia_production wikipedia_production.go
//   ./wikipedia_production -in anime_wikipedia.csv -out wikipedia_production_notes.csv

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"
)

const (
	wikiAPIBase      = "https://en.wikipedia.org/w/api.php"
	wikiDefaultDelay = 0.5
)

// perProxyUA returns a distinct User-Agent per proxy worker index, so each
// upstream Wikimedia throttle bucket sees a unique identifier.
func perProxyUA(i int) string {
	return fmt.Sprintf("AniGraph-WikidataEnricher-w%03d/1.0 (https://anigraph.xyz; addisonbaum@gmail.com)", i)
}

// wikiGet performs a GET request via a proxy worker. The worker's UserAgent
// field (set via WithPerProxyUserAgent) overrides any UA header set here.
func wikiGet(worker *proxy.Worker, rawURL string) (*http.Response, error) {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return nil, err
	}
	return worker.Do(req)
}

// ---------------------------------------------------------------------------
// MediaWiki API response types
// ---------------------------------------------------------------------------

type mwSectionsResponse struct {
	Parse struct {
		Sections []struct {
			Index  string `json:"index"`
			Line   string `json:"line"`
			Level  string `json:"level"`
			Number string `json:"number"`
		} `json:"sections"`
	} `json:"parse"`
	Error *struct {
		Code string `json:"code"`
		Info string `json:"info"`
	} `json:"error"`
}

type mwTextResponse struct {
	Parse struct {
		Title string `json:"title"`
		Text  struct {
			Content string `json:"*"`
		} `json:"text"`
	} `json:"parse"`
	Error *struct {
		Code string `json:"code"`
		Info string `json:"info"`
	} `json:"error"`
}

// ---------------------------------------------------------------------------
// Input row
// ---------------------------------------------------------------------------

type wikiJob struct {
	anilistID    string
	wikipediaURL string
	pageTitle    string // extracted from URL
}

// Extract page title from a Wikipedia URL like https://en.wikipedia.org/wiki/One_Piece
var wikiURLRe = regexp.MustCompile(`/wiki/(.+)$`)

func extractPageTitle(wikiURL string) string {
	m := wikiURLRe.FindStringSubmatch(wikiURL)
	if len(m) < 2 {
		return ""
	}
	decoded, err := url.PathUnescape(m[1])
	if err != nil {
		return m[1]
	}
	return decoded
}

// ---------------------------------------------------------------------------
// Section name matching
// ---------------------------------------------------------------------------

// productionSectionNames lists the section titles we consider as "production notes".
// Checked case-insensitively. Order matters — first match wins.
var productionSectionNames = []string{
	// High-frequency exact matches
	"production",
	"development",
	"production and development",
	"production notes",
	"development and production",
	"production and release",
	"development and release",
	"creation and conception",
	"publication and conception",
	"production and broadcasting",
	"production and publication",
	"concept and creation",
	"background and release",
	"background and development",
	"background and production",
	"conception and development",
	"creation and development",
	"creation and release",
	"concept and development",
	"concept and design",
	"conception and creation",
	"creation and design",
	"production and style",
	"production and themes",
	"writing and production",
	"airing and production",
	"production background",
	"production and filming",
	"production and broadcast",
	"production overview and history",
	"inspiration and concept",
	"background and writing",
	"creation and publication history",

	// Lower-frequency exact matches
	"background and creation",
	"background and inspiration",
	"background and premise",
	"background and promotion",
	"background, publication and influences",
	"production and distribution",
	"production history",
	"production and reception",
	"release and production",
	"recording and production",
	"production and cult status",
	"production and promotion",
	"production and main cast",
	"production and media",
	"episodes and production details",
	"production and release notes",
	"staff and production notes",
	"staff & production notes",
	"historical background and production",
	"extra production information",
	"conception and design",
	"conception and voice",
	"preproduction",
	"post production",
	"origin and development",
	"development and publication",
	"development and releases",
	"creation and history",
	"publication and creation",
	"design and development",
	"history and publication",
	"production note",
	"conception",
}

var htmlTagRe = regexp.MustCompile(`<[^>]*>`)

// Patterns for non-content elements to strip from Wikipedia HTML before storage.
var (
	figureRe  = regexp.MustCompile(`(?s)<figure[^>]*>.*?</figure>`)
	galleryRe = regexp.MustCompile(`(?s)<ul class="gallery[^>]*>.*?</ul>`)
	hatnoteRe = regexp.MustCompile(`(?s)<div[^>]*class="[^"]*hatnote[^"]*"[^>]*>.*?</div>`)
	navboxRe  = regexp.MustCompile(`(?s)<div[^>]*class="[^"]*navbox[^"]*"[^>]*>.*?</div>`)
	amboxRe   = regexp.MustCompile(`(?s)<table[^>]*class="[^"]*ambox[^"]*"[^>]*>.*?</table>`)
)

// cleanWikipediaHTML strips figures, galleries, hatnotes, navboxes, and amboxes
// from Wikipedia section HTML so only prose and headings are stored.
func cleanWikipediaHTML(html string) string {
	html = figureRe.ReplaceAllString(html, "")
	html = galleryRe.ReplaceAllString(html, "")
	html = hatnoteRe.ReplaceAllString(html, "")
	html = navboxRe.ReplaceAllString(html, "")
	html = amboxRe.ReplaceAllString(html, "")
	return html
}

// productionKeywords are checked as a fallback when no exact section name matches.
// If the section title contains any of these keywords, it's considered a match.
var productionKeywords = []string{
	"production",
	"development",
	"conception",
	"pre-production",
	"preproduction",
	"post-production",
}

func isProductionSection(sectionLine string) bool {
	lower := strings.ToLower(strings.TrimSpace(sectionLine))
	// Strip any HTML tags that MediaWiki might include in the line field
	lower = htmlTagRe.ReplaceAllString(lower, "")
	lower = strings.TrimSpace(lower)

	// First: try exact match against known section names
	for _, name := range productionSectionNames {
		if lower == name {
			return true
		}
	}
	return false
}

// fallbackExcludedSections are section names that contain a production keyword
// but are NOT about the production process (e.g. staff credits, trivia, biology).
var fallbackExcludedSections = []string{
	"production staff",
	"production credits",
	"production team",
	"production studio",
	"production crew",
	"production company",
	"commercial production",
	"ova production staff",
	"last years of film production",
	"japanese film production",
	"development in humans",
	"product development",
}

// isProductionSectionFallback uses keyword-based matching as a fallback.
// Only call this when isProductionSection returns false for ALL sections on a page.
func isProductionSectionFallback(sectionLine string) bool {
	lower := strings.ToLower(strings.TrimSpace(sectionLine))
	lower = htmlTagRe.ReplaceAllString(lower, "")
	lower = strings.TrimSpace(lower)

	for _, excluded := range fallbackExcludedSections {
		if lower == excluded {
			return false
		}
	}
	for _, kw := range productionKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Fetch logic
// ---------------------------------------------------------------------------

type matchedSection struct {
	index       string
	title       string
	number      string // MediaWiki section number (e.g. "1", "1.1", "1.2")
	level       string // MediaWiki heading level (e.g. "2" for h2, "3" for h3)
	parentTitle string // Title of the parent section (for context when nested)
}

type productionResult struct {
	anilistID    string
	wikipediaURL string
	sectionTitle string // comma-separated if multiple
	html         string // concatenated HTML of all matched sections
	err          error
}

func fetchWithRetry(worker *proxy.Worker, rawURL string, maxAttempts int) (*http.Response, error) {
	var result *http.Response

	cfg := retry.DefaultConfig(maxAttempts)
	cfg.BaseDelay = 3 * time.Second
	cfg.Jitter = false
	cfg.LogFunc = func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "  "+format+"\n", args...)
	}

	err := retry.Do(cfg, func(_ int) error {
		resp, err := wikiGet(worker, rawURL)
		if err != nil {
			return err
		}

		if resp.StatusCode == 429 {
			wait := retry.RetryAfterDelay(resp, 60*time.Second)
			_ = resp.Body.Close()
			fmt.Fprintf(os.Stderr, "  rate limited (429), waiting %v...\n", wait)
			time.Sleep(wait)
			return fmt.Errorf("rate limited (429)")
		}
		if retry.IsRetryableHTTPStatus(resp.StatusCode) {
			_ = resp.Body.Close()
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			return retry.Permanent(fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body[:min(len(body), 200)])))
		}

		result = resp
		return nil
	})

	return result, err
}

func fetchProductionSection(worker *proxy.Worker, job wikiJob, requestCount *int64) productionResult {
	result := productionResult{
		anilistID:    job.anilistID,
		wikipediaURL: job.wikipediaURL,
	}

	// Step 1: Get sections list
	params := url.Values{}
	params.Set("action", "parse")
	params.Set("page", job.pageTitle)
	params.Set("prop", "sections")
	params.Set("format", "json")
	sectionsURL := wikiAPIBase + "?" + params.Encode()

	resp, err := fetchWithRetry(worker, sectionsURL, 4)
	atomic.AddInt64(requestCount, 1)
	if err != nil {
		result.err = fmt.Errorf("sections request: %w", err)
		return result
	}

	var sectionsResp mwSectionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&sectionsResp); err != nil {
		_ = resp.Body.Close()
		result.err = fmt.Errorf("sections decode: %w", err)
		return result
	}
	_ = resp.Body.Close()

	if sectionsResp.Error != nil {
		result.err = fmt.Errorf("API error: %s — %s", sectionsResp.Error.Code, sectionsResp.Error.Info)
		return result
	}

	// Step 2: Find ALL matching production sections (exact match first, then keyword fallback)
	//
	// For subsections (level 3+), find their parent section title so we can
	// inject context headings. E.g. a "Production" subsection under "Anime film"
	// gets parentTitle="Anime film" so the reader knows which adaptation it covers.
	allSections := sectionsResp.Parse.Sections

	findParentTitle := func(sec struct {
		Index  string `json:"index"`
		Line   string `json:"line"`
		Level  string `json:"level"`
		Number string `json:"number"`
	}) string {
		if sec.Level <= "2" {
			return ""
		}
		// Walk backwards to find the nearest section with a lower level
		dotIdx := strings.LastIndex(sec.Number, ".")
		if dotIdx < 0 {
			return ""
		}
		parentNumber := sec.Number[:dotIdx]
		for _, s := range allSections {
			if s.Number == parentNumber {
				return s.Line
			}
		}
		return ""
	}

	var matched []matchedSection
	for _, sec := range allSections {
		if isProductionSection(sec.Line) {
			matched = append(matched, matchedSection{
				index: sec.Index, title: sec.Line, number: sec.Number,
				level: sec.Level, parentTitle: findParentTitle(sec),
			})
		}
	}

	// Fallback: keyword-based matching if no exact matches found
	if len(matched) == 0 {
		for _, sec := range allSections {
			if isProductionSectionFallback(sec.Line) {
				matched = append(matched, matchedSection{
					index: sec.Index, title: sec.Line, number: sec.Number,
					level: sec.Level, parentTitle: findParentTitle(sec),
				})
			}
		}
	}

	// Remove subsections that are children of another matched section.
	// MediaWiki returns a parent section's HTML including all its subsections,
	// so fetching both parent "Production" (number "1") and child "Development"
	// (number "1.1") would duplicate the child content.
	if len(matched) > 1 {
		var deduplicated []matchedSection
		for _, sec := range matched {
			isChild := false
			for _, other := range matched {
				if other.number == sec.number {
					continue
				}
				// sec is a child of other if sec.number starts with other.number + "."
				if strings.HasPrefix(sec.number, other.number+".") {
					isChild = true
					break
				}
			}
			if !isChild {
				deduplicated = append(deduplicated, sec)
			}
		}
		matched = deduplicated
	}

	if len(matched) == 0 {
		result.err = fmt.Errorf("no production section found")
		return result
	}

	// Step 3: Fetch HTML for each matched section
	var htmlParts []string
	var titles []string
	for _, m := range matched {
		params2 := url.Values{}
		params2.Set("action", "parse")
		params2.Set("page", job.pageTitle)
		params2.Set("section", m.index)
		params2.Set("prop", "text")
		params2.Set("format", "json")
		params2.Set("disabletoc", "true")
		textURL := wikiAPIBase + "?" + params2.Encode()

		resp2, err := fetchWithRetry(worker, textURL, 4)
		atomic.AddInt64(requestCount, 1)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  warning: failed to fetch section %q (index %s): %v\n", m.title, m.index, err)
			continue
		}

		var textResp mwTextResponse
		if err := json.NewDecoder(resp2.Body).Decode(&textResp); err != nil {
			_ = resp2.Body.Close()
			fmt.Fprintf(os.Stderr, "  warning: failed to decode section %q (index %s): %v\n", m.title, m.index, err)
			continue
		}
		_ = resp2.Body.Close()

		if textResp.Error != nil {
			fmt.Fprintf(os.Stderr, "  warning: API error for section %q: %s — %s\n", m.title, textResp.Error.Code, textResp.Error.Info)
			continue
		}

		content := cleanWikipediaHTML(textResp.Parse.Text.Content)
		// When multiple sections are matched and this one is nested under an
		// unmatched parent (e.g. "Production" under "Anime film"), prepend
		// a context heading so the reader knows which part of the article it's from.
		if len(matched) > 1 && m.parentTitle != "" {
			content = fmt.Sprintf(`<div class="mw-heading mw-heading2"><h2>%s</h2></div>`+"\n", m.parentTitle) + content
		}
		htmlParts = append(htmlParts, content)
		titles = append(titles, m.title)
	}

	if len(htmlParts) == 0 {
		result.err = fmt.Errorf("matched %d sections but failed to fetch all", len(matched))
		return result
	}

	result.sectionTitle = strings.Join(titles, ", ")
	result.html = strings.Join(htmlParts, "\n")
	return result
}

// ---------------------------------------------------------------------------
// CSV loading
// ---------------------------------------------------------------------------

func loadWikiCSV(filename string) ([]wikiJob, error) {
	var reader io.Reader
	if filename == "" || filename == "-" {
		reader = os.Stdin
	} else {
		f, err := os.Open(filename)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		reader = f
	}

	r := csv.NewReader(bufio.NewReader(reader))
	r.LazyQuotes = true
	r.FieldsPerRecord = -1

	header, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	colIdx := make(map[string]int)
	for i, h := range header {
		colIdx[strings.TrimSpace(h)] = i
	}
	for _, need := range []string{"anilist_id", "wikipedia_en"} {
		if _, ok := colIdx[need]; !ok {
			return nil, fmt.Errorf("column %q not found (columns: %v)", need, header)
		}
	}

	get := func(row []string, col string) string {
		i := colIdx[col]
		if i >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[i])
	}

	var jobs []wikiJob
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "CSV read error: %v\n", err)
			continue
		}
		anilistID := get(row, "anilist_id")
		wikiURL := get(row, "wikipedia_en")
		if anilistID == "" || wikiURL == "" {
			continue
		}
		title := extractPageTitle(wikiURL)
		if title == "" {
			fmt.Fprintf(os.Stderr, "Could not extract page title from %q (anilist_id=%s)\n", wikiURL, anilistID)
			continue
		}
		jobs = append(jobs, wikiJob{
			anilistID:    anilistID,
			wikipediaURL: wikiURL,
			pageTitle:    title,
		})
	}
	return jobs, nil
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

func main() {
	inFile := flag.String("in", "", "Input CSV (omit or '-' for stdin)")
	outFile := flag.String("out", "", "Output CSV (omit or '-' for stdout)")
	delay := flag.Float64("delay", wikiDefaultDelay, "Min seconds between requests PER PROXY")
	numWorkers := flag.Int("workers", 0, "Number of proxy workers (0 = all available)")
	noProxy := flag.Bool("no-proxy", false, "Use direct connections (no proxy pool)")
	flag.Parse()

	// Load input
	jobs, err := loadWikiCSV(*inFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading CSV: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "Loaded %d anime with Wikipedia URLs\n", len(jobs))

	// Build proxy pool (or direct workers)
	interval := time.Duration(*delay * float64(time.Second))
	var proxyPool []*proxy.Worker
	if *noProxy {
		proxyPool = []*proxy.Worker{proxy.NewWorker("", interval)}
	} else {
		proxyPool = proxy.BuildWorkers(proxy.DefaultTemplate, proxy.DefaultPortStart, proxy.DefaultPortEnd, interval,
			proxy.WithMaxIdleConns(4),
			proxy.WithPerProxyUserAgent(perProxyUA))
	}

	poolSize := len(proxyPool)
	if *numWorkers > 0 && *numWorkers < poolSize {
		poolSize = *numWorkers
	}
	proxyPool = proxyPool[:poolSize]

	fmt.Fprintf(os.Stderr, "%d workers, %.1fs delay → ~%.0f req/s max\n\n",
		poolSize, *delay, float64(poolSize) / *delay)

	startTime := time.Now()

	// Job channel
	jobCh := make(chan wikiJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	// Results
	var mu sync.Mutex
	var results []productionResult
	var totalRequests int64
	var completedJobs int64
	totalJobs := int64(len(jobs))

	// Stats reporter
	stopStats := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				done := atomic.LoadInt64(&completedJobs)
				reqs := atomic.LoadInt64(&totalRequests)
				elapsed := time.Since(startTime).Seconds()
				rate := float64(reqs) / elapsed

				mu.Lock()
				found := 0
				for _, r := range results {
					if r.err == nil {
						found++
					}
				}
				mu.Unlock()

				fmt.Fprintf(os.Stderr, "[STATS] %d/%d anime (%.0f%%) | %d found | %d reqs (%.1f req/s) | %.0fs elapsed\n",
					done, totalJobs, float64(done)/float64(totalJobs)*100,
					found, reqs, rate, elapsed)
			case <-stopStats:
				return
			}
		}
	}()

	// Worker pool
	var wg sync.WaitGroup
	for i := 0; i < poolSize; i++ {
		wg.Add(1)
		go func(workerID int, pw *proxy.Worker) {
			defer wg.Done()
			for job := range jobCh {
				result := fetchProductionSection(pw, job, &totalRequests)

				mu.Lock()
				results = append(results, result)
				mu.Unlock()

				done := atomic.AddInt64(&completedJobs, 1)

				if result.err != nil {
					fmt.Fprintf(os.Stderr, "[w%d] (%d/%d) %s → %v\n",
						workerID, done, totalJobs, job.pageTitle, result.err)
				} else {
					htmlLen := len(result.html)
					fmt.Fprintf(os.Stderr, "[w%d] (%d/%d) %s → %q (%d chars)\n",
						workerID, done, totalJobs, job.pageTitle, result.sectionTitle, htmlLen)
				}
			}
		}(i, proxyPool[i])
	}
	wg.Wait()
	close(stopStats)

	elapsed := time.Since(startTime)
	reqs := atomic.LoadInt64(&totalRequests)

	// Count successes
	found := 0
	notFound := 0
	errored := 0
	for _, r := range results {
		if r.err == nil {
			found++
		} else if strings.Contains(r.err.Error(), "no production section") {
			notFound++
		} else {
			errored++
		}
	}

	fmt.Fprintf(os.Stderr, "\nDone: %d found, %d no section, %d errors | %d reqs in %.1fs (%.1f req/s)\n",
		found, notFound, errored, reqs, elapsed.Seconds(), float64(reqs)/elapsed.Seconds())

	// Sort results by anilist_id for deterministic output
	sort.Slice(results, func(i, j int) bool {
		return results[i].anilistID < results[j].anilistID
	})

	// Write output CSV
	var outWriter io.Writer
	if *outFile == "" || *outFile == "-" {
		outWriter = os.Stdout
	} else {
		outF, err := os.Create(*outFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Cannot create output file: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = outF.Close() }()
		outWriter = outF
	}
	w := csv.NewWriter(outWriter)
	_ = w.Write([]string{"anilist_id", "wikipedia_url", "production_html"})

	written := 0
	for _, r := range results {
		if r.err != nil {
			continue
		}
		_ = w.Write([]string{r.anilistID, r.wikipediaURL, r.html})
		written++
	}
	w.Flush()

	dest := *outFile
	if dest == "" || dest == "-" {
		dest = "stdout"
	}
	fmt.Fprintf(os.Stderr, "Wrote %d rows → %s\n", written, dest)
}
