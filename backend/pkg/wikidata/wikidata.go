package wikidata

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/retry"
)

const (
	DefaultSPARQLEndpoint = "https://query.wikidata.org/sparql"
	DefaultAPIEndpoint    = "https://www.wikidata.org/w/api.php"
	DefaultBatchSize      = 50
)

// SearchHit is a Wikidata item from a search result.
type SearchHit struct {
	QID         string
	Label       string
	Description string
}

// ExtractQID extracts a QID (e.g. "Q12345") from a Wikidata URI or bare QID.
func ExtractQID(uri string) string {
	if idx := strings.LastIndex(uri, "/"); idx >= 0 {
		s := uri[idx+1:]
		if strings.HasPrefix(s, "Q") {
			return s
		}
	}
	if strings.HasPrefix(uri, "Q") {
		return uri
	}
	return ""
}

// SPARQLQuery executes a SPARQL query against the Wikidata endpoint with retries.
func SPARQLQuery(worker *proxy.Worker, stats *proxy.Stats, query, userAgent string) ([]map[string]string, error) {
	var rows []map[string]string

	cfg := retry.DefaultConfig(6)
	cfg.BaseDelay = 2 * time.Second
	cfg.LogFunc = func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "  SPARQL "+format+"\n", args...)
	}

	err := retry.Do(cfg, func(attempt int) error {
		body := url.Values{"query": {query}, "format": {"json"}}.Encode()
		req, err := http.NewRequest("POST", DefaultSPARQLEndpoint, strings.NewReader(body))
		if err != nil {
			stats.RecordFailure()
			return retry.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "application/sparql-results+json")

		resp, err := worker.Do(req)
		if err != nil {
			stats.RecordFailure()
			return fmt.Errorf("request error: %w", err)
		}

		if resp.StatusCode == 429 || resp.StatusCode == 503 {
			wait := retry.RetryAfterDelay(resp, 120*time.Second)
			_ = resp.Body.Close()
			stats.RecordFailure()
			fmt.Fprintf(os.Stderr, "  Rate limited (%d), waiting %v...\n", resp.StatusCode, wait)
			time.Sleep(wait) // honor server's Retry-After
			return fmt.Errorf("rate limited (%d)", resp.StatusCode)
		}
		if resp.StatusCode == 502 || resp.StatusCode == 504 {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode != 200 {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return retry.Permanent(fmt.Errorf("HTTP %d", resp.StatusCode))
		}

		var data struct {
			Results struct {
				Bindings []map[string]struct {
					Value string `json:"value"`
				} `json:"bindings"`
			} `json:"results"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return retry.Permanent(err)
		}
		_ = resp.Body.Close()
		stats.RecordSuccess()

		rows = make([]map[string]string, len(data.Results.Bindings))
		for i, b := range data.Results.Bindings {
			rows[i] = make(map[string]string)
			for k, v := range b {
				rows[i][k] = v.Value
			}
		}
		return nil
	})

	return rows, err
}

// SearchWB calls wbsearchentities and returns all hits with labels.
func SearchWB(worker *proxy.Worker, stats *proxy.Stats, title, userAgent string) ([]SearchHit, error) {
	params := url.Values{
		"action":   {"wbsearchentities"},
		"search":   {title},
		"language": {"en"},
		"limit":    {"10"},
		"format":   {"json"},
		"type":     {"item"},
	}
	apiURL := DefaultAPIEndpoint + "?" + params.Encode()

	var hits []SearchHit
	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.LogFunc = func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "  wbsearch "+format+"\n", args...)
	}

	err := retry.Do(cfg, func(_ int) error {
		req, err := http.NewRequest("GET", apiURL, nil)
		if err != nil {
			return retry.Permanent(err)
		}
		req.Header.Set("User-Agent", userAgent)

		resp, err := worker.Do(req)
		if err != nil {
			stats.RecordFailure()
			return fmt.Errorf("request error: %w", err)
		}

		if resp.StatusCode == 429 {
			wait := retry.RetryAfterDelay(resp, 120*time.Second)
			_ = resp.Body.Close()
			stats.RecordFailure()
			fmt.Fprintf(os.Stderr, "  wbsearch rate limited (429), waiting %v...\n", wait)
			time.Sleep(wait)
			return fmt.Errorf("rate limited (429)")
		}
		if retry.IsRetryableHTTPStatus(resp.StatusCode) {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode != 200 {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return retry.Permanent(fmt.Errorf("HTTP %d", resp.StatusCode))
		}

		var data struct {
			Search []struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"search"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return retry.Permanent(err)
		}
		_ = resp.Body.Close()
		stats.RecordSuccess()

		hits = nil
		for _, item := range data.Search {
			hits = append(hits, SearchHit{
				QID:         item.ID,
				Label:       item.Label,
				Description: item.Description,
			})
		}
		return nil
	})

	return hits, err
}

// MediawikiSearch calls action=query&list=search (MediaWiki full-text search).
// Returns hits with QID only — no label.
func MediawikiSearch(worker *proxy.Worker, stats *proxy.Stats, title, userAgent string) ([]SearchHit, error) {
	params := url.Values{
		"action":      {"query"},
		"list":        {"search"},
		"srsearch":    {title},
		"srnamespace": {"0"},
		"srlimit":     {"10"},
		"srprop":      {""},
		"format":      {"json"},
	}
	apiURL := DefaultAPIEndpoint + "?" + params.Encode()

	var hits []SearchHit
	cfg := retry.DefaultConfig(4)
	cfg.BaseDelay = 2 * time.Second
	cfg.LogFunc = func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "  mwsearch "+format+"\n", args...)
	}

	err := retry.Do(cfg, func(_ int) error {
		req, err := http.NewRequest("GET", apiURL, nil)
		if err != nil {
			return retry.Permanent(err)
		}
		req.Header.Set("User-Agent", userAgent)

		resp, err := worker.Do(req)
		if err != nil {
			stats.RecordFailure()
			return fmt.Errorf("request error: %w", err)
		}

		if resp.StatusCode == 429 {
			wait := retry.RetryAfterDelay(resp, 120*time.Second)
			_ = resp.Body.Close()
			stats.RecordFailure()
			fmt.Fprintf(os.Stderr, "  mwsearch rate limited (429), waiting %v...\n", wait)
			time.Sleep(wait)
			return fmt.Errorf("rate limited (429)")
		}
		if retry.IsRetryableHTTPStatus(resp.StatusCode) {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode != 200 {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return retry.Permanent(fmt.Errorf("HTTP %d", resp.StatusCode))
		}

		var data struct {
			Query struct {
				Search []struct {
					Title string `json:"title"`
				} `json:"search"`
			} `json:"query"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			_ = resp.Body.Close()
			stats.RecordFailure()
			return retry.Permanent(err)
		}
		_ = resp.Body.Close()
		stats.RecordSuccess()

		hits = nil
		for _, item := range data.Query.Search {
			if strings.HasPrefix(item.Title, "Q") {
				hits = append(hits, SearchHit{QID: item.Title})
			}
		}
		return nil
	})

	return hits, err
}

// SearchDual fires both search APIs sequentially and merges results.
// wbsearchentities results take priority since they carry labels.
func SearchDual(worker *proxy.Worker, stats *proxy.Stats, title, userAgent string) []SearchHit {
	hits1, err1 := SearchWB(worker, stats, title, userAgent)
	if err1 != nil {
		fmt.Fprintf(os.Stderr, "  wbsearch error for %q: %v\n", title, err1)
	}
	hits2, err2 := MediawikiSearch(worker, stats, title, userAgent)
	if err2 != nil {
		fmt.Fprintf(os.Stderr, "  mwsearch error for %q: %v\n", title, err2)
	}

	seen := make(map[string]bool)
	var merged []SearchHit
	for _, h := range hits1 {
		if !seen[h.QID] {
			seen[h.QID] = true
			merged = append(merged, h)
		}
	}
	for _, h := range hits2 {
		if !seen[h.QID] {
			seen[h.QID] = true
			merged = append(merged, h)
		}
	}
	return merged
}

// BatchFetchP31 fetches P31 types for all given QIDs using batched SPARQL.
// Returns map[QID]→[]P31_QIDs.
func BatchFetchP31(qids []string, workers []*proxy.Worker, stats *proxy.Stats, userAgent string) map[string][]string {
	if len(qids) == 0 {
		return map[string][]string{}
	}

	type batch struct {
		qids  []string
		index int
	}
	var batches []batch
	for i := 0; i < len(qids); i += DefaultBatchSize {
		end := min(i+DefaultBatchSize, len(qids))
		batches = append(batches, batch{qids[i:end], i / DefaultBatchSize})
	}

	batchCh := make(chan batch, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var mu sync.Mutex
	out := make(map[string][]string)
	var wg sync.WaitGroup

	for _, w := range workers {
		wg.Add(1)
		go func(worker *proxy.Worker) {
			defer wg.Done()
			for b := range batchCh {
				vals := make([]string, len(b.qids))
				for i, q := range b.qids {
					vals[i] = "wd:" + q
				}
				query := `SELECT ?item ?type WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  ?item wdt:P31 ?type .
}`
				rows, err := SPARQLQuery(worker, stats, query, userAgent)
				if err != nil {
					fmt.Fprintf(os.Stderr, "  P31 batch %d SPARQL error: %v\n", b.index, err)
					continue
				}
				mu.Lock()
				for _, row := range rows {
					item := ExtractQID(row["item"])
					typ := ExtractQID(row["type"])
					if item != "" && typ != "" {
						out[item] = append(out[item], typ)
					}
				}
				mu.Unlock()

				if (b.index+1)%50 == 0 {
					fmt.Fprintf(os.Stderr, "  P31-batch: %d/%d done\n", b.index+1, len(batches))
				}
			}
		}(w)
	}
	wg.Wait()
	fmt.Fprintf(os.Stderr, "  P31-batch: all %d batches done (%d unique QIDs)\n", len(batches), len(qids))
	return out
}
