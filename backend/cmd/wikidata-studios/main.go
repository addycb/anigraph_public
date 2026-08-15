package main

// Wikidata QID enrichment scraper for animation studios.
//
// Reads studio rows from stdin as CSV (exported from PostgreSQL) and resolves
// each entry to a Wikidata QID by name search:
//
//  1. wbsearchentities + MediaWiki full-text search (merged)
//  2. P31 property gate (company/studio types only)
//  3. Exact label match for disambiguation
//
// After QID resolution, Phase 2 fetches extra properties for all resolved
// studios: English/Japanese Wikipedia links, official website, and Twitter handle.
//
// Writes results CSV to stdout:
//   studio_id, wikidata_qid, method,
//   wikipedia_en, wikipedia_ja, website_url, twitter_handle, youtube_channel_id
//
// Writes ambiguous candidates to -ambiguous file for manual review.
//
// Usage:
//
//	psql "$DATABASE_URL" -t -A -F',' \
//	  -c "SELECT id, COALESCE(name,'') FROM studio WHERE wikidata_qid IS NULL ORDER BY id" \
//	  | ./wikidata_studios [flags] > results.csv

import (
	"bufio"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/wikidata"
)

func perProxyUA(i int) string {
	return fmt.Sprintf("AniGraph-WikidataEnricher-w%03d/1.0 (https://anigraph.xyz; addisonbaum@gmail.com)", i)
}

var globalStats = proxy.NewStats()

// studioP31Set is the set of Wikidata P31 (instance-of) QIDs that qualify a
// Wikidata item as a company, studio, or organisation. Used to filter search
// hits so we don't accidentally match anime titles or characters with the same
// name as a studio.
var studioP31Set = map[string]bool{
	"Q495996":   true, // animation studio (old/variant QID)
	"Q1107679":  true, // animation studio (primary — 790 items)
	"Q2085381":  true, // publishing house
	"Q11396960": true, // production company
	"Q1137655":  true, // company
	"Q4830453":  true, // business
	"Q891723":   true, // public company
	"Q783794":   true, // company (UK QID variant)
	"Q2736883":  true, // studio (film/media)
	"Q375336":   true, // film studio
	"Q17149669": true, // audiovisual production company
	"Q10296194": true, // film and television production company
	"Q1616075":  true, // television studio
	"Q10689397": true, // television production company
	"Q43229":    true, // organization (broad fallback)
	"Q1762059":  true, // film production company (old QID)
	"Q18388277": true, // film production company
	"Q161524":   true, // subsidiary
	"Q658255":   true, // subsidiary company
	"Q167037":   true, // corporation
	"Q15265344": true, // broadcaster
	"Q1194970":  true, // video game developer (old QID)
	"Q210167":   true, // video game developer
	"Q6881511":  true, // enterprise
	"Q1480166":  true, // kabushiki gaisha
}

// preferredStudioP31Set is a narrower set of media/studio types we trust for
// automatic studio resolution. Broad company/business hits remain visible for
// manual review but should not auto-resolve generic names like "Sunrise".
var preferredStudioP31Set = map[string]bool{
	"Q495996":   true, // animation studio (old/variant QID)
	"Q1107679":  true, // animation studio
	"Q2736883":  true, // studio (film/media)
	"Q375336":   true, // film studio
	"Q11396960": true, // production company
	"Q17149669": true, // audiovisual production company
	"Q10296194": true, // film and television production company
	"Q1616075":  true, // television studio
	"Q10689397": true, // television production company
	"Q1762059":  true, // film production company (old QID)
	"Q18388277": true, // film production company
}

// ---------------------------------------------------------------------------
// Data types
// ---------------------------------------------------------------------------

type studioRow struct {
	id   string
	name string
}

type studioResult struct {
	id          string
	wikidataQID string
	method      string // "name" | "not_found"
}

type ambiguousEntry struct {
	studio     studioRow
	candidates []wikidata.SearchHit
}

// extraStudioProps holds additional Wikidata-sourced fields fetched in Phase 2.
type extraStudioProps struct {
	wikipediaEn      string // full URL e.g. https://en.wikipedia.org/wiki/Kyoto_Animation
	wikipediaJa      string // full URL e.g. https://ja.wikipedia.org/wiki/…
	websiteURL       string // P856 official website URL
	twitterHandle    string // P2002 Twitter username (without @)
	youtubeChannelID string // P2397 YouTube channel ID
}

// ---------------------------------------------------------------------------
// Phase 1 — name search pipeline (1a→1b→1c)
// ---------------------------------------------------------------------------

// pendingSearch holds search results for one studio before SPARQL filtering.
type pendingSearch struct {
	studio studioRow
	hits   []wikidata.SearchHit // from wikidata.SearchDual
}

// p31FilterHits applies P31 type filtering locally using a pre-fetched p31Map.
// Returns only hits whose P31 types match studioP31Set.
func p31FilterHits(hits []wikidata.SearchHit, p31Map map[string][]string) []wikidata.SearchHit {
	var matched []wikidata.SearchHit
	for _, h := range hits {
		for _, t := range p31Map[h.QID] {
			if studioP31Set[t] {
				matched = append(matched, h)
				break
			}
		}
	}
	return matched
}

func preferredStudioHits(hits []wikidata.SearchHit, p31Map map[string][]string) []wikidata.SearchHit {
	var matched []wikidata.SearchHit
	for _, h := range hits {
		for _, t := range p31Map[h.QID] {
			if preferredStudioP31Set[t] {
				matched = append(matched, h)
				break
			}
		}
	}
	return matched
}

func exactLabelHits(hits []wikidata.SearchHit, name string) []wikidata.SearchHit {
	nameLower := strings.ToLower(strings.TrimSpace(name))
	var exact []wikidata.SearchHit
	for _, h := range hits {
		if strings.ToLower(strings.TrimSpace(h.Label)) == nameLower {
			exact = append(exact, h)
		}
	}
	return exact
}

// ---------------------------------------------------------------------------
// Phase 2 — fetch extra properties for all resolved QIDs
// ---------------------------------------------------------------------------

func fetchExtraStudioProps(resolved map[string]studioResult, workers []*proxy.Worker) map[string]extraStudioProps {
	type pair struct{ studioID, qid string }
	var pairs []pair
	qidToStudio := make(map[string]string)
	for studioID, res := range resolved {
		if res.wikidataQID == "" {
			continue
		}
		pairs = append(pairs, pair{studioID, res.wikidataQID})
		qidToStudio[res.wikidataQID] = studioID
	}
	if len(pairs) == 0 {
		return map[string]extraStudioProps{}
	}

	const sparqlBatch = 50
	type batch struct {
		pairs []pair
		index int
	}
	var batches []batch
	for i := 0; i < len(pairs); i += sparqlBatch {
		end := min(i+sparqlBatch, len(pairs))
		batches = append(batches, batch{pairs[i:end], i / sparqlBatch})
	}

	batchCh := make(chan batch, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var mu sync.Mutex
	out := make(map[string]extraStudioProps)
	var wg sync.WaitGroup

	for _, w := range workers {
		wg.Add(1)
		go func(worker *proxy.Worker) {
			defer wg.Done()
			for b := range batchCh {
				vals := make([]string, len(b.pairs))
				for i, p := range b.pairs {
					vals[i] = "wd:" + p.qid
				}
				query := `SELECT ?item ?enwiki ?jawiki ?website ?twitter ?youtube WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  OPTIONAL { ?enwiki schema:about ?item ; schema:inLanguage "en" ;
                     schema:isPartOf <https://en.wikipedia.org/> . }
  OPTIONAL { ?jawiki schema:about ?item ; schema:inLanguage "ja" ;
                     schema:isPartOf <https://ja.wikipedia.org/> . }
  OPTIONAL { ?item wdt:P856  ?website . }
  OPTIONAL { ?item wdt:P2002 ?twitter . }
  OPTIONAL { ?item wdt:P2397 ?youtube . }
}`

				rows, err := wikidata.SPARQLQuery(worker, globalStats, query, "")
				if err != nil {
					fmt.Fprintf(os.Stderr, "  extra-props batch %d SPARQL error: %v\n", b.index, err)
					continue
				}

				mu.Lock()
				for _, row := range rows {
					qid := wikidata.ExtractQID(row["item"])
					studioID, ok := qidToStudio[qid]
					if !ok {
						continue
					}
					ep := out[studioID]
					if v := row["enwiki"]; v != "" {
						ep.wikipediaEn = v
					}
					if v := row["jawiki"]; v != "" {
						ep.wikipediaJa = v
					}
					if v := row["website"]; v != "" {
						ep.websiteURL = v
					}
					if v := row["twitter"]; v != "" {
						ep.twitterHandle = v
					}
					if v := row["youtube"]; v != "" {
						ep.youtubeChannelID = v
					}
					out[studioID] = ep
				}
				mu.Unlock()

				if (b.index+1)%10 == 0 {
					fmt.Fprintf(os.Stderr, "  extra-props: batch %d/%d done\n", b.index+1, len(batches))
				}
			}
		}(w)
	}
	wg.Wait()
	return out
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

func main() {
	proxyStr := flag.String("proxy", "", "Proxy template host:port:user:pass (overrides hardcoded Decodo creds)")
	proxyStart := flag.Int("proxy-start", proxy.DefaultPortStart, "First proxy port")
	proxyEnd := flag.Int("proxy-end", proxy.DefaultPortEnd, "Last proxy port")
	minInterval := flag.Float64("min-interval", 3.8, "Minimum seconds between requests per proxy")
	workerCount := flag.Int("workers", proxy.DefaultPortEnd-proxy.DefaultPortStart+1, "Concurrent workers for name search phase")
	sparqlWorkerCount := flag.Int("sparql-workers", 8, "Concurrent workers for extra-props SPARQL phase")
	ambigFile := flag.String("ambiguous", "studio_ambiguous.csv", "File for ambiguous candidates")
	flag.Parse()

	interval := time.Duration(*minInterval * float64(time.Second))

	template := proxy.DefaultTemplate
	if *proxyStr != "" {
		template = *proxyStr
	}
	allWorkers := proxy.BuildWorkers(template, *proxyStart, *proxyEnd, interval, proxy.WithTimeout(60*time.Second), proxy.WithPerProxyUserAgent(perProxyUA))
	fmt.Fprintf(os.Stderr, "Using %d proxies (min interval %.1fs each)\n", len(allWorkers), *minInterval)

	nameWorkers := allWorkers
	if *workerCount < len(allWorkers) {
		nameWorkers = allWorkers[:*workerCount]
	}
	sparqlWorkers := allWorkers
	if *sparqlWorkerCount < len(allWorkers) {
		sparqlWorkers = allWorkers[:*sparqlWorkerCount]
	}

	// ---- Read stdin CSV ----
	// Columns: id, name
	r := csv.NewReader(bufio.NewReader(os.Stdin))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	var all []studioRow
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "CSV error: %v\n", err)
			continue
		}
		if len(row) < 2 || strings.TrimSpace(row[0]) == "" {
			continue
		}
		s := studioRow{
			id:   strings.TrimSpace(row[0]),
			name: strings.TrimSpace(row[1]),
		}
		if s.name == "" {
			continue
		}
		all = append(all, s)
	}
	fmt.Fprintf(os.Stderr, "Loaded %d studios to resolve\n\n", len(all))

	// Periodic stats ticker.
	statsDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				globalStats.Report()
			case <-statsDone:
				return
			}
		}
	}()
	defer close(statsDone)

	resolved := make(map[string]studioResult)

	// ---- Phase 1a: Name search (API only, no SPARQL) ----
	fmt.Fprintf(os.Stderr, "Phase 1a: Name search (dual-API) — %d workers, %d studios...\n", len(nameWorkers), len(all))

	type indexedPending struct {
		idx int
		ps  pendingSearch
	}
	jobs := make(chan indexedPending, len(all))
	for i, s := range all {
		jobs <- indexedPending{i, pendingSearch{studio: s}}
	}
	close(jobs)

	pending := make([]pendingSearch, len(all))
	var wg sync.WaitGroup

	for i, w := range nameWorkers {
		if i >= len(all) {
			break
		}
		wg.Add(1)
		go func(worker *proxy.Worker) {
			defer wg.Done()
			for job := range jobs {
				s := job.ps.studio
				if s.name != "" {
					job.ps.hits = wikidata.SearchDual(worker, globalStats, s.name, "")
				}
				pending[job.idx] = job.ps
			}
		}(w)
	}
	wg.Wait()
	fmt.Fprintf(os.Stderr, "  -> Phase 1a done: %d studios searched\n\n", len(all))

	// ---- Phase 1b: Batch P31 filter ----
	// Collect all unique candidate QIDs.
	uniqueQIDs := make(map[string]bool)
	for _, ps := range pending {
		for _, h := range ps.hits {
			uniqueQIDs[h.QID] = true
		}
	}
	allQIDs := make([]string, 0, len(uniqueQIDs))
	for q := range uniqueQIDs {
		allQIDs = append(allQIDs, q)
	}
	fmt.Fprintf(os.Stderr, "Phase 1b: Batch P31 filter — %d unique QIDs, %d workers...\n", len(allQIDs), len(sparqlWorkers))

	p31Map := wikidata.BatchFetchP31(allQIDs, sparqlWorkers, globalStats, "")

	// Apply P31 filter locally per studio + exact label disambiguation.
	var mu sync.Mutex
	var ambiguous []ambiguousEntry
	phase1found, phase1ambiguous := 0, 0

	for _, ps := range pending {
		s := ps.studio
		filtered := p31FilterHits(ps.hits, p31Map)
		if len(filtered) == 0 {
			continue // not found
		}

		preferred := preferredStudioHits(filtered, p31Map)
		if len(preferred) == 1 {
			resolved[s.id] = studioResult{s.id, preferred[0].QID, "name"}
			phase1found++
			continue
		}

		// ---- Phase 1c: Exact label match tiebreaker (pure local, no network) ----
		exactPool := preferred
		if len(exactPool) == 0 {
			exactPool = filtered
		}
		exact := exactLabelHits(exactPool, s.name)
		if len(exact) == 1 {
			resolved[s.id] = studioResult{s.id, exact[0].QID, "name"}
			phase1found++
		} else if len(exact) > 1 {
			// Multiple items share the exact name — return only those for review.
			mu.Lock()
			ambiguous = append(ambiguous, ambiguousEntry{s, exact})
			phase1ambiguous++
			mu.Unlock()
		} else if len(preferred) > 0 {
			// Prefer a review set limited to studio/media-specific candidates.
			mu.Lock()
			ambiguous = append(ambiguous, ambiguousEntry{s, preferred})
			phase1ambiguous++
			mu.Unlock()
		} else {
			// Broad company/business matches alone are too weak to auto-resolve.
			// Keep them for manual review instead of assigning a likely wrong entity.
			mu.Lock()
			ambiguous = append(ambiguous, ambiguousEntry{s, filtered})
			phase1ambiguous++
			mu.Unlock()
		}
	}
	fmt.Fprintf(os.Stderr, "  -> Phase 1: %d found, %d ambiguous (-> %s)\n\n", phase1found, phase1ambiguous, *ambigFile)

	// ---- Phase 2: Extra properties ----
	fmt.Fprintf(os.Stderr, "Phase 2: Extra properties — %d resolved studios, %d workers...\n", len(resolved), len(sparqlWorkers))
	extraMap := fetchExtraStudioProps(resolved, sparqlWorkers)
	fmt.Fprintf(os.Stderr, "  -> extra-props fetched for %d studios\n\n", len(extraMap))

	// ---- Summary ----
	notFound := len(all) - len(resolved) - len(ambiguous)
	fmt.Fprintf(os.Stderr, "Done: %d resolved, %d ambiguous, %d not found (out of %d)\n",
		len(resolved), len(ambiguous), notFound, len(all))

	// ---- Write ambiguous review CSV ----
	if len(ambiguous) > 0 {
		af, err := os.Create(*ambigFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Could not create %s: %v\n", *ambigFile, err)
		} else {
			aw := csv.NewWriter(af)
			_ = aw.Write([]string{"studio_id", "studio_name", "candidate_qid", "candidate_label"})
			totalRows := 0
			for _, e := range ambiguous {
				for _, c := range e.candidates {
					_ = aw.Write([]string{e.studio.id, e.studio.name, c.QID, c.Label})
					totalRows++
				}
			}
			aw.Flush()
			_ = af.Close()
			fmt.Fprintf(os.Stderr, "Wrote %d ambiguous studios (%d candidate rows) to %s\n",
				len(ambiguous), totalRows, *ambigFile)
		}
	}

	// ---- Write main results CSV ----
	w := csv.NewWriter(os.Stdout)
	_ = w.Write([]string{
		"studio_id", "wikidata_qid", "method",
		"wikipedia_en", "wikipedia_ja", "website_url", "twitter_handle", "youtube_channel_id",
	})
	for _, s := range all {
		ep := extraMap[s.id]
		if res, ok := resolved[s.id]; ok {
			_ = w.Write([]string{
				res.id, res.wikidataQID, res.method,
				ep.wikipediaEn, ep.wikipediaJa, ep.websiteURL, ep.twitterHandle, ep.youtubeChannelID,
			})
		} else {
			_ = w.Write([]string{s.id, "", "not_found", "", "", "", "", ""})
		}
	}
	w.Flush()
}
