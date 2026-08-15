package main

// Wikidata extra-properties backfill scraper.
//
// Reads anime rows from stdin as CSV with columns: anilist_id, wikidata_qid
// and fetches extra properties (Wikipedia links, livechart, notify, TheTVDB,
// TMDB, TVmaze, MyWaifuList, Unconsenting Media) for each QID via batched
// SPARQL queries.
//
// This is a lightweight alternative to re-running the full wikidata_qid
// pipeline — it skips QID resolution entirely and only does the Phase 4
// extra-props fetch.
//
// Writes results CSV to stdout:
//   anilist_id, wikidata_qid, wikipedia_en, wikipedia_ja,
//   livechart_id, notify_id, tvdb_id, tmdb_movie_id, tmdb_tv_id,
//   tvmaze_id, mywaifulist_id, unconsenting_media_id
//
// Usage:
//
//	psql "$DATABASE_URL" -t -A -F',' \
//	  -c "SELECT anilist_id, wikidata_qid FROM anime
//	      WHERE wikidata_qid IS NOT NULL AND wikipedia_en IS NULL
//	      ORDER BY anilist_id" \
//	  | ./wikidata_backfill_props [flags] > results.csv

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

const (
	bpSparqlBatch = 50
)

func perProxyUA(i int) string {
	return fmt.Sprintf("AniGraph-WikidataEnricher-w%03d/1.0 (https://anigraph.xyz; addisonbaum@gmail.com)", i)
}

var bpStats = proxy.NewStats()

// ---------------------------------------------------------------------------
// Extra props types
// ---------------------------------------------------------------------------

type bpExtraProps struct {
	wikipediaEn    string
	wikipediaJa    string
	livechartID    string
	notifyID       string
	tvdbID         string
	tmdbMovieID    string
	tmdbTvID       string
	tvmazeID       string
	mywaifulistID  string
	unconsentingID string
}

// ---------------------------------------------------------------------------
// Fetch extra properties via batched SPARQL
// ---------------------------------------------------------------------------

func fetchAllExtraProps(pairs []inputRow, workers []*proxy.Worker) map[string]bpExtraProps {
	if len(pairs) == 0 {
		return map[string]bpExtraProps{}
	}

	// Build reverse lookup: QID → anilistID
	qidToAnilist := make(map[string]string)
	for _, p := range pairs {
		qidToAnilist[p.qid] = p.anilistID
	}

	type batch struct {
		items []inputRow
		index int
	}
	var batches []batch
	for i := 0; i < len(pairs); i += bpSparqlBatch {
		end := min(i+bpSparqlBatch, len(pairs))
		batches = append(batches, batch{pairs[i:end], i / bpSparqlBatch})
	}

	batchCh := make(chan batch, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var mu sync.Mutex
	out := make(map[string]bpExtraProps)
	var wg sync.WaitGroup

	for _, w := range workers {
		wg.Add(1)
		go func(worker *proxy.Worker) {
			defer wg.Done()
			for b := range batchCh {
				vals := make([]string, len(b.items))
				for i, p := range b.items {
					vals[i] = "wd:" + p.qid
				}
				query := `SELECT ?item
  ?enwiki ?jawiki
  ?livechart ?notify ?tvdb ?tmdb_movie ?tmdb_tv ?tvmaze ?mwl ?unconsenting
WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  OPTIONAL { ?enwiki schema:about ?item ; schema:inLanguage "en" ;
                     schema:isPartOf <https://en.wikipedia.org/> . }
  OPTIONAL { ?jawiki schema:about ?item ; schema:inLanguage "ja" ;
                     schema:isPartOf <https://ja.wikipedia.org/> . }
  OPTIONAL { ?item wdt:P12489 ?livechart . }
  OPTIONAL { ?item wdt:P12427 ?notify . }
  OPTIONAL { ?item wdt:P4835  ?tvdb . }
  OPTIONAL { ?item wdt:P4947  ?tmdb_movie . }
  OPTIONAL { ?item wdt:P4983  ?tmdb_tv . }
  OPTIONAL { ?item wdt:P8600  ?tvmaze . }
  OPTIONAL { ?item wdt:P14051 ?mwl . }
  OPTIONAL { ?item wdt:P9821  ?unconsenting . }
}`

				rows, err := wikidata.SPARQLQuery(worker, bpStats, query, "")
				if err != nil {
					fmt.Fprintf(os.Stderr, "  extra-props batch %d/%d SPARQL error: %v\n", b.index+1, len(batches), err)
					continue
				}

				mu.Lock()
				for _, row := range rows {
					qid := wikidata.ExtractQID(row["item"])
					anilistID, ok := qidToAnilist[qid]
					if !ok {
						continue
					}
					ep := out[anilistID]
					if v := row["enwiki"]; v != "" {
						ep.wikipediaEn = v
					}
					if v := row["jawiki"]; v != "" {
						ep.wikipediaJa = v
					}
					if v := row["livechart"]; v != "" {
						ep.livechartID = v
					}
					if v := row["notify"]; v != "" {
						ep.notifyID = v
					}
					if v := row["tvdb"]; v != "" {
						ep.tvdbID = v
					}
					if v := row["tmdb_movie"]; v != "" {
						ep.tmdbMovieID = v
					}
					if v := row["tmdb_tv"]; v != "" {
						ep.tmdbTvID = v
					}
					if v := row["tvmaze"]; v != "" {
						ep.tvmazeID = v
					}
					if v := row["mwl"]; v != "" {
						ep.mywaifulistID = v
					}
					if v := row["unconsenting"]; v != "" {
						ep.unconsentingID = v
					}
					out[anilistID] = ep
				}
				mu.Unlock()

				fmt.Fprintf(os.Stderr, "  extra-props: batch %d/%d done (%d results)\n", b.index+1, len(batches), len(rows))
			}
		}(w)
	}
	wg.Wait()
	return out
}

// ---------------------------------------------------------------------------
// Input row
// ---------------------------------------------------------------------------

type inputRow struct {
	anilistID string
	qid       string
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

func main() {
	sparqlWorkerCount := flag.Int("sparql-workers", 8, "Concurrent workers for SPARQL batch queries")
	minInterval := flag.Float64("min-interval", 3.8, "Minimum seconds between requests per proxy")
	noProxy := flag.Bool("no-proxy", false, "Run without proxies (direct connections)")
	flag.Parse()

	interval := time.Duration(*minInterval * float64(time.Second))

	var workers []*proxy.Worker
	if *noProxy {
		fmt.Fprintln(os.Stderr, "Running without proxies (direct connection)")
		workers = []*proxy.Worker{proxy.NewWorker("", interval, proxy.WithTimeout(60*time.Second))}
	} else {
		workers = proxy.BuildWorkers(proxy.DefaultTemplate, proxy.DefaultPortStart, proxy.DefaultPortEnd, interval, proxy.WithTimeout(60*time.Second), proxy.WithPerProxyUserAgent(perProxyUA))
	}
	fmt.Fprintf(os.Stderr, "Using %d proxies (min interval %.1fs each)\n", len(workers), *minInterval)

	// Limit to requested worker count.
	if *sparqlWorkerCount < len(workers) {
		workers = workers[:*sparqlWorkerCount]
	}
	fmt.Fprintf(os.Stderr, "Using %d SPARQL workers\n", len(workers))

	// ---- Read stdin CSV ----
	// Columns: anilist_id, wikidata_qid
	r := csv.NewReader(bufio.NewReader(os.Stdin))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	var all []inputRow
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "CSV error: %v\n", err)
			continue
		}
		if len(row) < 2 {
			continue
		}
		anilistID := strings.TrimSpace(row[0])
		qid := strings.TrimSpace(row[1])
		if anilistID == "" || qid == "" {
			continue
		}
		all = append(all, inputRow{anilistID: anilistID, qid: qid})
	}
	fmt.Fprintf(os.Stderr, "Loaded %d anime with QIDs to backfill\n\n", len(all))

	if len(all) == 0 {
		fmt.Fprintln(os.Stderr, "Nothing to do.")
		os.Exit(0)
	}

	// Periodic stats ticker.
	statsDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				bpStats.Report()
			case <-statsDone:
				return
			}
		}
	}()
	defer close(statsDone)

	// ---- Fetch extra properties ----
	fmt.Fprintf(os.Stderr, "Fetching extra properties for %d QIDs in batches of %d...\n", len(all), bpSparqlBatch)
	extraMap := fetchAllExtraProps(all, workers)
	fmt.Fprintf(os.Stderr, "\nDone: fetched extra props for %d / %d entries\n", len(extraMap), len(all))
	bpStats.Report()

	// ---- Write output CSV ----
	w := csv.NewWriter(os.Stdout)
	_ = w.Write([]string{
		"anilist_id", "wikidata_qid",
		"wikipedia_en", "wikipedia_ja",
		"livechart_id", "notify_id", "tvdb_id", "tmdb_movie_id", "tmdb_tv_id",
		"tvmaze_id", "mywaifulist_id", "unconsenting_media_id",
	})
	for _, row := range all {
		ep := extraMap[row.anilistID]
		_ = w.Write([]string{
			row.anilistID, row.qid,
			ep.wikipediaEn, ep.wikipediaJa,
			ep.livechartID, ep.notifyID, ep.tvdbID, ep.tmdbMovieID, ep.tmdbTvID,
			ep.tvmazeID, ep.mywaifulistID, ep.unconsentingID,
		})
	}
	w.Flush()
}
