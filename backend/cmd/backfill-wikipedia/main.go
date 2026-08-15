package main

import (
	"bufio"
	"encoding/csv"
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
	bfBatch = 50
)

func perProxyUA(i int) string {
	return fmt.Sprintf("AniGraph-WikidataEnricher-w%03d/1.0 (https://anigraph.xyz; addisonbaum@gmail.com)", i)
}

var bfStats = proxy.NewStats()

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

func main() {
	interval := time.Duration(3.8 * float64(time.Second))
	workers := proxy.BuildWorkers(proxy.DefaultTemplate, proxy.DefaultPortStart, proxy.DefaultPortEnd, interval,
		proxy.WithTimeout(60*time.Second),
		proxy.WithPerProxyUserAgent(perProxyUA))
	fmt.Fprintf(os.Stderr, "Using %d proxies (min interval %.1fs each)\n", len(workers), 3.8)

	// Read stdin CSV: anilist_id,wikidata_qid
	r := csv.NewReader(bufio.NewReader(os.Stdin))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	type inputRow struct {
		anilistID string
		qid       string
	}
	var all []inputRow
	// QID → []anilistIDs (many-to-one)
	qidToAnilist := make(map[string][]string)

	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "CSV error: %v\n", err)
			continue
		}
		if len(row) < 2 || strings.TrimSpace(row[0]) == "" || strings.TrimSpace(row[1]) == "" {
			continue
		}
		aid := strings.TrimSpace(row[0])
		qid := strings.TrimSpace(row[1])
		all = append(all, inputRow{aid, qid})
		qidToAnilist[qid] = append(qidToAnilist[qid], aid)
	}
	fmt.Fprintf(os.Stderr, "Loaded %d anime (%d unique QIDs) to backfill\n", len(all), len(qidToAnilist))

	if len(qidToAnilist) == 0 {
		fmt.Fprintf(os.Stderr, "Nothing to do.\n")
		return
	}

	// Collect unique QIDs
	uniqueQIDs := make([]string, 0, len(qidToAnilist))
	for qid := range qidToAnilist {
		uniqueQIDs = append(uniqueQIDs, qid)
	}

	// Batch SPARQL for Wikipedia sitelinks
	type batch struct {
		qids  []string
		index int
	}
	var batches []batch
	for i := 0; i < len(uniqueQIDs); i += bfBatch {
		end := min(i+bfBatch, len(uniqueQIDs))
		batches = append(batches, batch{uniqueQIDs[i:end], i / bfBatch})
	}

	batchCh := make(chan batch, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	// Results: QID → {en, ja}
	type wikiURLs struct{ en, ja string }
	var mu sync.Mutex
	results := make(map[string]wikiURLs)
	var wg sync.WaitGroup

	// Stats ticker
	statsDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				bfStats.Report()
			case <-statsDone:
				return
			}
		}
	}()

	workerCount := len(workers)
	if workerCount > 100 {
		workerCount = 100
	}
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func(w *proxy.Worker) {
			defer wg.Done()
			for b := range batchCh {
				vals := make([]string, len(b.qids))
				for i, q := range b.qids {
					vals[i] = "wd:" + q
				}
				query := `SELECT ?item ?enwiki ?jawiki WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  OPTIONAL { ?enwiki schema:about ?item ; schema:inLanguage "en" ;
                     schema:isPartOf <https://en.wikipedia.org/> . }
  OPTIONAL { ?jawiki schema:about ?item ; schema:inLanguage "ja" ;
                     schema:isPartOf <https://ja.wikipedia.org/> . }
}`
				rows, err := wikidata.SPARQLQuery(w, bfStats, query, "")
				if err != nil {
					fmt.Fprintf(os.Stderr, "  batch %d SPARQL error: %v\n", b.index, err)
					continue
				}

				mu.Lock()
				for _, row := range rows {
					qid := wikidata.ExtractQID(row["item"])
					if qid == "" {
						continue
					}
					cur := results[qid]
					if v := row["enwiki"]; v != "" {
						cur.en = v
					}
					if v := row["jawiki"]; v != "" {
						cur.ja = v
					}
					results[qid] = cur
				}
				mu.Unlock()

				if (b.index+1)%50 == 0 || b.index+1 == len(batches) {
					fmt.Fprintf(os.Stderr, "  batch %d/%d done\n", b.index+1, len(batches))
				}
			}
		}(workers[i%len(workers)])
	}
	wg.Wait()
	close(statsDone)
	bfStats.Report()

	// Write results CSV to stdout: anilist_id,wikipedia_en,wikipedia_ja
	w := csv.NewWriter(os.Stdout)
	_ = w.Write([]string{"anilist_id", "wikipedia_en", "wikipedia_ja"})
	written := 0
	for _, row := range all {
		urls, ok := results[row.qid]
		if !ok || (urls.en == "" && urls.ja == "") {
			continue
		}
		_ = w.Write([]string{row.anilistID, urls.en, urls.ja})
		written++
	}
	w.Flush()
	fmt.Fprintf(os.Stderr, "Done: %d anime with Wikipedia URLs (out of %d)\n", written, len(all))
}
