package main

// Wikidata QID enrichment scraper.
//
// Reads anime rows from stdin as CSV (exported from PostgreSQL) and resolves
// each entry to a Wikidata QID using three methods in priority order:
//
//  1. MAL ID     → batch SPARQL via property P4086
//  2. AniList ID → batch SPARQL via property P8729
//  3. Title search → wbsearchentities + MediaWiki full-text search (merged),
//                    then P31 property gate (format-specific)
//
// After QID resolution, Phase 4 fetches extra properties for all resolved
// entries: English/Japanese Wikipedia links, livechart, notify, TheTVDB,
// TMDB (movie + TV), TVmaze, MyWaifuList, and Unconsenting Media IDs.
//
// Writes results CSV to stdout:
//   anilist_id, wikidata_qid, method,
//   wikipedia_en, wikipedia_ja,
//   livechart_id, notify_id, tvdb_id, tmdb_movie_id, tmdb_tv_id,
//   tvmaze_id, mywaifulist_id, unconsenting_media_id
//
// Writes ambiguous candidates to -ambiguous file for manual review.
//
// Usage:
//
//	psql "$DATABASE_URL" -t -A -F',' \
//	  -c "SELECT anilist_id, COALESCE(mal_id::text,''), COALESCE(title_english,''),
//	            COALESCE(title_romaji,''), COALESCE(season_year::text,''),
//	            COALESCE(type,''), COALESCE(format,'')
//	     FROM anime WHERE wikidata_qid IS NULL ORDER BY anilist_id" \
//	  | ./wikidata_qid [flags] > results.csv

import (
	"bufio"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"anigraph/backend/pkg/proxy"
	"anigraph/backend/pkg/wikidata"
)

const (
	userAgent   = "AniGraph-WikidataEnricher/1.0 (https://anigraph.xyz; addisonbaum@gmail.com)"
	sparqlBatch = 50 // IDs per SPARQL VALUES block
)

var globalStats = proxy.NewStats()

// perProxyUA returns the User-Agent for worker index i. Stable across runs and
// distinct per worker so that any per-UA throttling buckets upstream are spread
// across the pool. Stays compliant with Wikimedia's UA policy (descriptive
// product token + contact info).
func perProxyUA(i int) string {
	return fmt.Sprintf("AniGraph-WikidataEnricher-w%03d/1.0 (https://anigraph.xyz; addisonbaum@gmail.com)", i)
}

// outputCols is the canonical CSV header used by both streaming and batch modes.
var outputCols = []string{
	"anilist_id", "wikidata_qid", "method",
	"wikipedia_en", "wikipedia_ja",
	"livechart_id", "notify_id", "tvdb_id", "tmdb_movie_id", "tmdb_tv_id",
	"tvmaze_id", "mywaifulist_id", "unconsenting_media_id", "mal_id",
	"ann_id", "animeplanet_slug",
}

// emitter serializes CSV writes to stdout. In streaming mode each call flushes
// so the parent process sees per-row progress and can checkpoint to the DB.
// In batch mode the per-phase emit calls are no-ops; main writes everything at
// the end as before.
type emitter struct {
	mu        sync.Mutex
	w         *csv.Writer
	streaming bool
}

func newEmitter(streaming bool) *emitter {
	e := &emitter{w: csv.NewWriter(os.Stdout), streaming: streaming}
	if streaming {
		e.mu.Lock()
		_ = e.w.Write(outputCols)
		e.w.Flush()
		e.mu.Unlock()
	}
	return e
}

func (e *emitter) emitQID(anilistID, qid, method string) {
	if !e.streaming {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.w.Write([]string{anilistID, qid, method, "", "", "", "", "", "", "", "", "", "", "", "", ""})
	e.w.Flush()
}

func (e *emitter) emitNotFound(anilistID string) {
	if !e.streaming {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.w.Write([]string{anilistID, "", "not_found", "", "", "", "", "", "", "", "", "", "", "", "", ""})
	e.w.Flush()
}

func (e *emitter) emitExtras(anilistID string, res result, ep extraProps) {
	if !e.streaming {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.w.Write([]string{
		anilistID, res.wikidataQID, res.method,
		ep.wikipediaEn, ep.wikipediaJa,
		ep.livechartID, ep.notifyID, ep.tvdbID, ep.tmdbMovieID, ep.tmdbTvID,
		ep.tvmazeID, ep.mywaifulistID, ep.unconsentingID, ep.malID,
		ep.annID, ep.animeplanetSlug,
	})
	e.w.Flush()
}

// ---------------------------------------------------------------------------
// Data types
// ---------------------------------------------------------------------------

type animeRow struct {
	anilistID    string
	malID        string
	titleEnglish string
	titleRomaji  string
	year         string
	mediaType    string // "ANIME" or "MANGA"
	format       string // "TV", "TV_SHORT", "MOVIE", "OVA", "ONA", "SPECIAL", "MUSIC", "MANGA", "NOVEL", "ONE_SHOT", "MANHWA", "MANHUA"
}

type result struct {
	anilistID   string
	wikidataQID string
	method      string // "mal" | "anilist" | "title" | "not_found"
}

type ambiguousEntry struct {
	anime      animeRow
	candidates []wikidata.SearchHit
}

// extraProps holds all additional Wikidata-sourced identifiers fetched in Phase 4.
type extraProps struct {
	wikipediaEn     string // full URL e.g. https://en.wikipedia.org/wiki/One_Piece
	wikipediaJa     string // full URL e.g. https://ja.wikipedia.org/wiki/…
	livechartID     string // P12489
	notifyID        string // P12427
	tvdbID          string // P4835
	tmdbMovieID     string // P4947
	tmdbTvID        string // P4983
	tvmazeID        string // P8600
	mywaifulistID   string // P14051
	unconsentingID  string // P9821
	malID           string // P4086
	annID           string // P1985
	animeplanetSlug string // P11349
}

// ---------------------------------------------------------------------------
// P31 type sets (format-specific)
// ---------------------------------------------------------------------------

// formatP31Set returns the Wikidata P31 QIDs that match the given AniList format.
// Falls back to broad type sets when format is unknown/empty.
// Returns nil when both format and mediaType are unrecognised (P31 skipped).
func formatP31Set(format, mediaType string) map[string]bool {
	switch strings.ToUpper(format) {
	case "TV", "TV_SHORT":
		return map[string]bool{
			"Q63952888": true, // anime television series
			"Q1107":     true, // anime
			"Q5398426":  true, // television series
			"Q24856":    true, // animated series
			"Q15416":    true, // television program
		}
	case "MOVIE":
		return map[string]bool{
			"Q63952273": true, // anime film
			"Q1107":     true, // anime
			"Q11424":    true, // film
			"Q581714":   true, // animated film
			"Q229390":   true, // 3D computer-animated film
		}
	case "OVA":
		return map[string]bool{
			"Q220898":  true, // original video animation
			"Q1107":    true, // anime
			"Q11424":   true, // film (some OVAs classified as film)
			"Q581714":  true, // animated film
			"Q5398426": true, // television series (OVA series)
			"Q24856":   true, // animated series
		}
	case "ONA":
		return map[string]bool{
			"Q1066454": true, // original net animation
			"Q1107":    true, // anime
			"Q5398426": true, // television series
			"Q24856":   true, // animated series
			"Q15416":   true, // television program
		}
	case "SPECIAL":
		return map[string]bool{
			"Q1070307":  true, // television special
			"Q63952888": true, // anime television series
			"Q1107":     true, // anime
			"Q5398426":  true, // television series
			"Q15416":    true, // television program
			"Q21191270": true, // television series episode
			"Q11424":    true, // film
		}
	case "MUSIC":
		return map[string]bool{
			"Q63952888": true, // anime television series
			"Q1107":     true, // anime
			"Q134556":   true, // music video
		}
	case "MANGA", "ONE_SHOT":
		return map[string]bool{"Q21198342": true}
	case "NOVEL":
		return map[string]bool{"Q747381": true}
	case "MANHWA":
		return map[string]bool{"Q1105937": true}
	case "MANHUA":
		return map[string]bool{"Q2389636": true}
	}
	switch strings.ToUpper(mediaType) {
	case "ANIME":
		return map[string]bool{
			"Q63952888": true, // anime television series
			"Q1107":     true, // anime
			"Q220898":   true, // OVA
			"Q63952273": true, // anime film
			"Q1070307":  true, // television special
			"Q1066454":  true, // ONA
			"Q11424":    true, // film
			"Q581714":   true, // animated film
			"Q5398426":  true, // television series
			"Q24856":    true, // animated series
			"Q15416":    true, // television program
			"Q229390":   true, // 3D computer-animated film
			"Q21191270": true, // television series episode
		}
	case "MANGA":
		return map[string]bool{
			"Q21198342": true, "Q747381": true, "Q693285": true,
			"Q1105937": true, "Q2389636": true,
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Phase 1 & 2 — concurrent batch SPARQL
// ---------------------------------------------------------------------------

// batchSPARQLPass runs one batched SPARQL pass over items. Items belonging to
// batches that exhausted retries are returned in failed so the caller can
// re-attempt them later.
func batchSPARQLPass(items []animeRow, property string, getID func(animeRow) string, workers []*proxy.Worker) (results map[string]string, failed []animeRow) {
	if len(items) == 0 {
		return map[string]string{}, nil
	}

	type batch struct {
		items []animeRow
		index int
	}
	var batches []batch
	for i := 0; i < len(items); i += sparqlBatch {
		end := min(i+sparqlBatch, len(items))
		batches = append(batches, batch{items[i:end], i / sparqlBatch})
	}

	batchCh := make(chan batch, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var mu sync.Mutex
	out := make(map[string]string)
	var failedItems []animeRow
	var wg sync.WaitGroup

	for _, w := range workers {
		wg.Add(1)
		go func(worker *proxy.Worker) {
			defer wg.Done()
			for b := range batchCh {
				vals := make([]string, len(b.items))
				for i, a := range b.items {
					vals[i] = `"` + getID(a) + `"`
				}
				query := `SELECT ?item ?extId WHERE {
  VALUES ?extId { ` + strings.Join(vals, " ") + ` }
  ?item wdt:` + property + ` ?extId .
} LIMIT 200`

				rows, err := wikidata.SPARQLQuery(worker, globalStats, query, userAgent)
				if err != nil {
					fmt.Fprintf(os.Stderr, "  batch %d SPARQL error: %v\n", b.index, err)
					mu.Lock()
					failedItems = append(failedItems, b.items...)
					mu.Unlock()
					continue
				}
				mu.Lock()
				for _, row := range rows {
					qid := wikidata.ExtractQID(row["item"])
					extID := row["extId"]
					if qid != "" && extID != "" {
						if _, exists := out[extID]; !exists {
							out[extID] = qid
						}
					}
				}
				mu.Unlock()

				if (b.index+1)%10 == 0 {
					fmt.Fprintf(os.Stderr, "  %s: batch %d/%d done\n", property, b.index+1, len(batches))
				}
			}
		}(w)
	}
	wg.Wait()
	return out, failedItems
}

// batchSPARQL filters items with a non-empty external ID, batches them, and
// runs Phase 1.5: up to 3 passes, where each subsequent pass re-attempts only
// the items whose batch exhausted retries on the prior pass. This converts a
// transient Wikimedia SPARQL outage from "permanently degraded resolution" to
// "delayed but recovered." Backoff between passes (30s, 60s) gives the
// endpoint time to recover from a brief 5xx storm without burning worker time.
func batchSPARQL(items []animeRow, property string, getID func(animeRow) string, workers []*proxy.Worker) map[string]string {
	var withID []animeRow
	for _, a := range items {
		if getID(a) != "" {
			withID = append(withID, a)
		}
	}
	if len(withID) == 0 {
		return map[string]string{}
	}

	out := make(map[string]string)
	remaining := withID
	const maxPasses = 3
	for pass := 0; pass < maxPasses; pass++ {
		if len(remaining) == 0 {
			break
		}
		if pass > 0 {
			wait := time.Duration(pass) * 30 * time.Second
			fmt.Fprintf(os.Stderr, "  %s: retry pass %d for %d items from failed batches (sleeping %v first)\n",
				property, pass, len(remaining), wait)
			time.Sleep(wait)
		}
		passOut, failed := batchSPARQLPass(remaining, property, getID, workers)
		for k, v := range passOut {
			if _, exists := out[k]; !exists {
				out[k] = v
			}
		}
		remaining = failed
	}
	if len(remaining) > 0 {
		fmt.Fprintf(os.Stderr, "  %s: %d items remained in failed batches after %d passes (fall through to title search)\n",
			property, len(remaining), maxPasses)
	}
	return out
}

// ---------------------------------------------------------------------------
// Phase 3 — title search + P31 gate + disambiguation
// ---------------------------------------------------------------------------

// pendingSearch holds title-search results for one anime before SPARQL filtering.
type pendingSearch struct {
	anime       animeRow
	englishHits []wikidata.SearchHit // from wikidata.SearchDual on titleEnglish
	romajiHits  []wikidata.SearchHit // from wikidata.SearchDual on titleRomaji
}

// batchFetchYears fetches P577/P580 years for all given QIDs using batched SPARQL.
// Returns map[QID]→[]years.
func batchFetchYears(qids []string, workers []*proxy.Worker) map[string][]string {
	if len(qids) == 0 {
		return map[string][]string{}
	}

	type batch struct {
		qids  []string
		index int
	}
	var batches []batch
	for i := 0; i < len(qids); i += sparqlBatch {
		end := min(i+sparqlBatch, len(qids))
		batches = append(batches, batch{qids[i:end], i / sparqlBatch})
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
				query := `SELECT ?item (YEAR(?date) AS ?year) WHERE {
  VALUES ?item { ` + strings.Join(vals, " ") + ` }
  { ?item wdt:P577 ?date . } UNION { ?item wdt:P580 ?date . }
}`
				rows, err := wikidata.SPARQLQuery(worker, globalStats, query, userAgent)
				if err != nil {
					fmt.Fprintf(os.Stderr, "  year batch %d SPARQL error: %v\n", b.index, err)
					continue
				}
				mu.Lock()
				for _, row := range rows {
					item := wikidata.ExtractQID(row["item"])
					year := row["year"]
					if item != "" && year != "" {
						out[item] = append(out[item], year)
					}
				}
				mu.Unlock()

				if (b.index+1)%50 == 0 {
					fmt.Fprintf(os.Stderr, "  year-batch: %d/%d done\n", b.index+1, len(batches))
				}
			}
		}(w)
	}
	wg.Wait()
	fmt.Fprintf(os.Stderr, "  year-batch: all %d batches done (%d unique QIDs)\n", len(batches), len(qids))
	return out
}

// p31FilterHits applies P31 type filtering locally using a pre-fetched p31Map.
// Returns only hits whose P31 types match the format/mediaType set.
// Returns nil when the format/mediaType is unknown: without a type gate, any
// hit could match (e.g. an anime title colliding with an unrelated company or
// concept article) — better to surface as unresolved than auto-accept.
func p31FilterHits(hits []wikidata.SearchHit, format, mediaType string, p31Map map[string][]string) []wikidata.SearchHit {
	p31Set := formatP31Set(format, mediaType)
	if p31Set == nil {
		return nil
	}
	var matched []wikidata.SearchHit
	for _, h := range hits {
		for _, t := range p31Map[h.QID] {
			if p31Set[t] {
				matched = append(matched, h)
				break
			}
		}
	}
	return matched
}

// yearFilterHits applies year filtering locally using a pre-fetched yearMap.
// When year data exists for at least one candidate but none match the target
// year, returns empty (caller treats as unresolved → ambiguous). This prevents
// short-title collisions like "Switch" / "Hatsukoi" from arbitrarily picking a
// known-wrong-year hit.
// Falls back to the original list only when no candidate has any date data
// at all, since many Wikidata items (esp. manga) legitimately lack P577/P580.
func yearFilterHits(hits []wikidata.SearchHit, year string, yearMap map[string][]string) []wikidata.SearchHit {
	if year == "" || len(hits) == 0 {
		return hits
	}
	anyData := false
	for _, h := range hits {
		if len(yearMap[h.QID]) > 0 {
			anyData = true
			break
		}
	}
	if !anyData {
		return hits
	}

	var matched []wikidata.SearchHit
	for _, h := range hits {
		if slices.Contains(yearMap[h.QID], year) {
			matched = append(matched, h)
		}
	}
	return matched
}

// ---------------------------------------------------------------------------
// Phase 4 — fetch extra properties for all resolved QIDs
// ---------------------------------------------------------------------------

// fetchExtraProps fetches extra Wikidata properties for all resolved entries.
// When onBatch is non-nil, it is invoked once per completed SPARQL batch with the
// per-anilistID extras for that batch — used by streaming mode to flush extras
// progressively. The full per-anilistID map is also returned for end-of-run use.
func fetchExtraProps(resolved map[string]result, workers []*proxy.Worker, onBatch func(map[string]extraProps)) map[string]extraProps {
	// Build slice of (anilistID, QID) pairs and reverse lookup.
	type pair struct{ anilistID, qid string }
	var pairs []pair
	qidToAnilist := make(map[string]string)
	for anilistID, res := range resolved {
		if res.wikidataQID == "" {
			continue
		}
		pairs = append(pairs, pair{anilistID, res.wikidataQID})
		qidToAnilist[res.wikidataQID] = anilistID
	}
	if len(pairs) == 0 {
		return map[string]extraProps{}
	}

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
	out := make(map[string]extraProps)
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
				query := `SELECT ?item
  ?enwiki ?jawiki
  ?livechart ?notify ?tvdb ?tmdb_movie ?tmdb_tv ?tvmaze ?mwl ?unconsenting ?mal
  ?ann ?animeplanet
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
  OPTIONAL { ?item wdt:P4086  ?mal . }
  OPTIONAL { ?item wdt:P1985  ?ann . }
  OPTIONAL { ?item wdt:P11349 ?animeplanet . }
}`

				rows, err := wikidata.SPARQLQuery(worker, globalStats, query, userAgent)
				if err != nil {
					fmt.Fprintf(os.Stderr, "  extra-props batch %d SPARQL error: %v\n", b.index, err)
					continue
				}

				batchOut := make(map[string]extraProps)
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
					if v := row["mal"]; v != "" {
						ep.malID = v
					}
					if v := row["ann"]; v != "" {
						ep.annID = v
					}
					if v := row["animeplanet"]; v != "" {
						ep.animeplanetSlug = v
					}
					out[anilistID] = ep
					batchOut[anilistID] = ep
				}
				mu.Unlock()

				if onBatch != nil && len(batchOut) > 0 {
					onBatch(batchOut)
				}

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
// Phase 3 chunk runner — title search + filters + within-chunk collision check.
// ---------------------------------------------------------------------------

type phase3ChunkStats struct {
	found, ambiguous, demoted int
}

// runPhase3Chunk processes one chunk through Phase 3a (title search) → 3b
// (P31) → 3c (year) → 3d (exact label) → 3e (within-chunk collision demotion).
// Newly-resolved entries are merged into `resolved`. Ambiguous entries are
// appended to `*globalAmbig`. When `emit.streaming` is on, this function emits
// the final per-anime row (qid or not_found) for every anime in the chunk
// after all five sub-phases settle, so a downstream consumer can checkpoint
// the chunk's results to durable storage.
//
// Cross-chunk collision detection is intentionally dropped in streaming mode
// (chunks emit final state before the next chunk starts), so two anime in
// different chunks that title-collide on the same QID will both be kept.
// Cross-chunk authoritative QIDs (resolved via mal/anilist in any prior phase)
// are still honored when deciding whether to demote within-chunk title hits.
func runPhase3Chunk(
	chunk []animeRow,
	titleWorkers, sparqlWorkers []*proxy.Worker,
	resolved map[string]result,
	globalAmbig *[]ambiguousEntry,
	emit *emitter,
) phase3ChunkStats {
	stats := phase3ChunkStats{}
	if len(chunk) == 0 {
		return stats
	}

	// ---- Phase 3a: Title search ----
	type indexedPending struct {
		idx int
		ps  pendingSearch
	}
	jobs := make(chan indexedPending, len(chunk))
	for i, a := range chunk {
		jobs <- indexedPending{i, pendingSearch{anime: a}}
	}
	close(jobs)

	pending := make([]pendingSearch, len(chunk))
	var wg sync.WaitGroup
	for i, w := range titleWorkers {
		if i >= len(chunk) {
			break
		}
		wg.Add(1)
		go func(worker *proxy.Worker) {
			defer wg.Done()
			for job := range jobs {
				a := job.ps.anime
				if a.titleEnglish != "" {
					job.ps.englishHits = wikidata.SearchDual(worker, globalStats, a.titleEnglish, userAgent)
				}
				if a.titleRomaji != "" && a.titleRomaji != a.titleEnglish {
					job.ps.romajiHits = wikidata.SearchDual(worker, globalStats, a.titleRomaji, userAgent)
				}
				pending[job.idx] = job.ps
			}
		}(w)
	}
	wg.Wait()

	// ---- Phase 3b: Batch P31 filter on chunk's candidate QIDs ----
	uniqueQIDs := make(map[string]bool)
	for _, ps := range pending {
		for _, h := range ps.englishHits {
			uniqueQIDs[h.QID] = true
		}
		for _, h := range ps.romajiHits {
			uniqueQIDs[h.QID] = true
		}
	}
	allQIDs := make([]string, 0, len(uniqueQIDs))
	for q := range uniqueQIDs {
		allQIDs = append(allQIDs, q)
	}
	p31Map := wikidata.BatchFetchP31(allQIDs, sparqlWorkers, globalStats, userAgent)

	// Apply P31 filter; track survivors needing year disambiguation.
	chunkResolved := make(map[string]result)
	chunkAmbig := make([]ambiguousEntry, 0)
	type needsYear struct {
		idx  int
		hits []wikidata.SearchHit
	}
	var needYearFilter []needsYear

	for i, ps := range pending {
		a := ps.anime
		engFiltered := p31FilterHits(ps.englishHits, a.format, a.mediaType, p31Map)
		if len(engFiltered) == 1 {
			chunkResolved[a.anilistID] = result{a.anilistID, engFiltered[0].QID, "title"}
			continue
		}
		if len(engFiltered) == 0 {
			romFiltered := p31FilterHits(ps.romajiHits, a.format, a.mediaType, p31Map)
			if len(romFiltered) == 1 {
				chunkResolved[a.anilistID] = result{a.anilistID, romFiltered[0].QID, "title"}
				continue
			}
			if len(romFiltered) == 0 {
				continue
			}
			needYearFilter = append(needYearFilter, needsYear{i, romFiltered})
			continue
		}
		needYearFilter = append(needYearFilter, needsYear{i, engFiltered})
	}

	// ---- Phase 3c: Batch year filter on chunk's surviving candidates ----
	if len(needYearFilter) > 0 {
		yearQIDSet := make(map[string]bool)
		for _, ny := range needYearFilter {
			for _, h := range ny.hits {
				yearQIDSet[h.QID] = true
			}
		}
		yearQIDs := make([]string, 0, len(yearQIDSet))
		for q := range yearQIDSet {
			yearQIDs = append(yearQIDs, q)
		}
		yearMap := batchFetchYears(yearQIDs, sparqlWorkers)

		var stillAmbig []needsYear
		for _, ny := range needYearFilter {
			a := pending[ny.idx].anime
			filtered := yearFilterHits(ny.hits, a.year, yearMap)
			if len(filtered) == 1 {
				chunkResolved[a.anilistID] = result{a.anilistID, filtered[0].QID, "title"}
				continue
			}
			stillAmbig = append(stillAmbig, needsYear{ny.idx, filtered})
		}

		// ---- Phase 3d: Exact label match (no network) ----
		for _, ny := range stillAmbig {
			a := pending[ny.idx].anime
			searchTitles := []string{a.titleEnglish, a.titleRomaji}
			var exactMatches []wikidata.SearchHit
			for _, h := range ny.hits {
				label := strings.ToLower(strings.TrimSpace(h.Label))
				for _, t := range searchTitles {
					if t != "" && label == strings.ToLower(strings.TrimSpace(t)) {
						exactMatches = append(exactMatches, h)
						break
					}
				}
			}
			if len(exactMatches) == 1 {
				chunkResolved[a.anilistID] = result{a.anilistID, exactMatches[0].QID, "title"}
			} else {
				chunkAmbig = append(chunkAmbig, ambiguousEntry{a, ny.hits})
			}
		}
	}

	// ---- Phase 3e: within-chunk collision demotion ----
	// A QID is authoritative if any prior phase (across the run) resolved an
	// anime to it via mal/anilist. Within this chunk, if 2+ title-method
	// resolutions collide on the same non-authoritative QID, demote them.
	chunkByID := make(map[string]animeRow, len(chunk))
	for _, a := range chunk {
		chunkByID[a.anilistID] = a
	}
	qidAuthoritative := make(map[string]bool)
	for _, r := range resolved {
		if r.method == "mal" || r.method == "anilist" {
			qidAuthoritative[r.wikidataQID] = true
		}
	}
	qidClaimants := make(map[string][]string)
	for aid, r := range chunkResolved {
		if r.wikidataQID == "" {
			continue
		}
		qidClaimants[r.wikidataQID] = append(qidClaimants[r.wikidataQID], aid)
		if r.method == "mal" || r.method == "anilist" {
			qidAuthoritative[r.wikidataQID] = true
		}
	}
	for qid, aids := range qidClaimants {
		if len(aids) < 2 || qidAuthoritative[qid] {
			continue
		}
		for _, aid := range aids {
			r := chunkResolved[aid]
			if r.method != "title" {
				continue
			}
			delete(chunkResolved, aid)
			stats.demoted++
			if a, ok := chunkByID[aid]; ok {
				chunkAmbig = append(chunkAmbig, ambiguousEntry{
					anime:      a,
					candidates: []wikidata.SearchHit{{QID: qid, Label: "(demoted: title-search collision)"}},
				})
			}
		}
	}

	// ---- Merge chunk results into shared state and emit ----
	for aid, r := range chunkResolved {
		resolved[aid] = r
	}
	*globalAmbig = append(*globalAmbig, chunkAmbig...)
	stats.found = len(chunkResolved)
	stats.ambiguous = len(chunkAmbig)

	for _, a := range chunk {
		if r, ok := chunkResolved[a.anilistID]; ok {
			emit.emitQID(a.anilistID, r.wikidataQID, r.method)
		} else {
			// Both genuinely-not-found and chunk-ambiguous emit as "not_found"
			// so the parent stamps wikidata_searched_at and won't reprocess
			// for 30 days. Ambiguous candidates are still recorded in the
			// side ambig CSV for manual review.
			emit.emitNotFound(a.anilistID)
		}
	}
	return stats
}

// ---------------------------------------------------------------------------
// Main
// ---------------------------------------------------------------------------

func main() {
	proxyStr := flag.String("proxy", "", "Proxy template host:port:user:pass (overrides hardcoded Decodo creds)")
	proxyStart := flag.Int("proxy-start", proxy.DefaultPortStart, "First proxy port")
	proxyEnd := flag.Int("proxy-end", proxy.DefaultPortEnd, "Last proxy port")
	minInterval := flag.Float64("min-interval", 3.8, "Minimum seconds between requests per proxy")
	sparqlWorkerCount := flag.Int("sparql-workers", 8, "Concurrent workers for SPARQL batch phases")
	titleWorkerCount := flag.Int("workers", 100, "Concurrent workers for title search API phase (no SPARQL)")
	ambigFile := flag.String("ambiguous", "wikidata_ambiguous.csv", "File for ambiguous candidates")
	stream := flag.Bool("stream", false, "Emit per-anime CSV rows incrementally so the parent can checkpoint to DB")
	chunkSize := flag.Int("chunk-size", 2000, "Anime per Phase 3 chunk when streaming (smaller = finer resume granularity, slightly more SPARQL overhead)")
	perProxy := flag.Bool("per-proxy-ua", false, "Assign each proxy a distinct stable User-Agent to spread per-UA throttling buckets")
	flag.Parse()

	interval := time.Duration(*minInterval * float64(time.Second))

	template := proxy.DefaultTemplate
	if *proxyStr != "" {
		template = *proxyStr
	}
	workerOpts := []proxy.WorkerOption{proxy.WithTimeout(60 * time.Second)}
	if *perProxy {
		workerOpts = append(workerOpts, proxy.WithPerProxyUserAgent(perProxyUA))
		fmt.Fprintln(os.Stderr, "Per-proxy UA enabled (each worker gets a distinct stable User-Agent)")
	} else {
		workerOpts = append(workerOpts, proxy.WithUserAgent(userAgent))
	}
	allWorkers := proxy.BuildWorkers(template, *proxyStart, *proxyEnd, interval, workerOpts...)
	fmt.Fprintf(os.Stderr, "Using %d proxies (min interval %.1fs each)\n", len(allWorkers), *minInterval)

	emit := newEmitter(*stream)
	if *stream {
		fmt.Fprintf(os.Stderr, "Streaming mode: per-anime rows flushed to stdout (chunk-size=%d)\n", *chunkSize)
	}

	sparqlWorkers := allWorkers
	if *sparqlWorkerCount < len(allWorkers) {
		sparqlWorkers = allWorkers[:*sparqlWorkerCount]
	}
	titleWorkers := allWorkers
	if *titleWorkerCount < len(allWorkers) {
		titleWorkers = allWorkers[:*titleWorkerCount]
	}

	// ---- Read stdin CSV ----
	// Columns: anilist_id, mal_id, title_english, title_romaji, season_year, type, format
	r := csv.NewReader(bufio.NewReader(os.Stdin))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	var all []animeRow
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "CSV error: %v\n", err)
			continue
		}
		if len(row) < 1 || strings.TrimSpace(row[0]) == "" {
			continue
		}
		a := animeRow{anilistID: strings.TrimSpace(row[0])}
		if len(row) > 1 {
			a.malID = strings.TrimSpace(row[1])
		}
		if len(row) > 2 {
			a.titleEnglish = strings.TrimSpace(row[2])
		}
		if len(row) > 3 {
			a.titleRomaji = strings.TrimSpace(row[3])
		}
		if len(row) > 4 {
			a.year = strings.TrimSpace(row[4])
		}
		if len(row) > 5 {
			a.mediaType = strings.TrimSpace(row[5])
		}
		if len(row) > 6 {
			a.format = strings.TrimSpace(row[6])
		}
		all = append(all, a)
	}
	fmt.Fprintf(os.Stderr, "Loaded %d anime to resolve\n\n", len(all))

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

	resolved := make(map[string]result)

	// ---- Phase 1: MAL ID ----
	fmt.Fprintf(os.Stderr, "Phase 1: MAL ID SPARQL (P4086) — %d workers...\n", len(sparqlWorkers))
	malMap := batchSPARQL(all, "P4086", func(a animeRow) string { return a.malID }, sparqlWorkers)
	for _, a := range all {
		if qid, ok := malMap[a.malID]; ok {
			resolved[a.anilistID] = result{a.anilistID, qid, "mal"}
			emit.emitQID(a.anilistID, qid, "mal")
		}
	}
	fmt.Fprintf(os.Stderr, "  -> %d found via MAL ID\n\n", len(resolved))

	// ---- Phase 2: AniList ID ----
	var rem2 []animeRow
	for _, a := range all {
		if _, done := resolved[a.anilistID]; !done {
			rem2 = append(rem2, a)
		}
	}
	fmt.Fprintf(os.Stderr, "Phase 2: AniList ID SPARQL (P8729) — %d workers, %d remaining...\n", len(sparqlWorkers), len(rem2))
	phase2start := len(resolved)
	anilistMap := batchSPARQL(rem2, "P8729", func(a animeRow) string { return a.anilistID }, sparqlWorkers)
	for _, a := range rem2 {
		if qid, ok := anilistMap[a.anilistID]; ok {
			resolved[a.anilistID] = result{a.anilistID, qid, "anilist"}
			emit.emitQID(a.anilistID, qid, "anilist")
		}
	}
	fmt.Fprintf(os.Stderr, "  -> %d found via AniList ID\n\n", len(resolved)-phase2start)

	// ---- Phase 3: chunked title search + filters ----
	// In streaming mode each chunk is processed end-to-end (3a→3e) and emitted
	// before the next chunk begins, so a crash mid-Phase-3 only loses one
	// chunk's worth of work. In batch mode the whole remainder is one chunk
	// (cross-chunk collision detection still runs over the full set).
	var rem3 []animeRow
	for _, a := range all {
		if _, done := resolved[a.anilistID]; !done {
			rem3 = append(rem3, a)
		}
	}

	var ambiguous []ambiguousEntry
	chunkSz := *chunkSize
	if !*stream || chunkSz <= 0 || chunkSz > len(rem3) {
		chunkSz = len(rem3)
	}
	if chunkSz == 0 {
		chunkSz = 1 // avoid div-by-zero on empty rem3
	}
	fmt.Fprintf(os.Stderr, "Phase 3: title pipeline — %d remaining, chunk-size=%d\n", len(rem3), chunkSz)

	totalFound, totalAmbig, totalDemoted := 0, 0, 0
	for start := 0; start < len(rem3); start += chunkSz {
		end := min(start+chunkSz, len(rem3))
		fmt.Fprintf(os.Stderr, "  Phase 3 chunk %d-%d / %d\n", start, end, len(rem3))
		s := runPhase3Chunk(rem3[start:end], titleWorkers, sparqlWorkers, resolved, &ambiguous, emit)
		totalFound += s.found
		totalAmbig += s.ambiguous
		totalDemoted += s.demoted
	}
	fmt.Fprintf(os.Stderr, "Phase 3 total: %d found, %d ambiguous, %d demoted (-> %s)\n\n",
		totalFound, totalAmbig, totalDemoted, *ambigFile)

	// ---- Phase 4: Extra properties for all resolved QIDs ----
	fmt.Fprintf(os.Stderr, "Phase 4: Extra properties — %d resolved QIDs, %d workers...\n", len(resolved), len(sparqlWorkers))
	var onBatch func(map[string]extraProps)
	if *stream {
		onBatch = func(batchOut map[string]extraProps) {
			for aid, ep := range batchOut {
				r, ok := resolved[aid]
				if !ok {
					continue
				}
				emit.emitExtras(aid, r, ep)
			}
		}
	}
	extraMap := fetchExtraProps(resolved, sparqlWorkers, onBatch)
	fmt.Fprintf(os.Stderr, "  -> extra-props fetched for %d entries\n\n", len(extraMap))

	// In streaming mode, anime resolved with a QID but no extra-props row from
	// SPARQL never get a final emit from onBatch — emit a final extras row for
	// them now (zero-value extras) so the parent has a definitive last state.
	if *stream {
		for aid, r := range resolved {
			if _, hasExtras := extraMap[aid]; hasExtras {
				continue
			}
			emit.emitExtras(aid, r, extraProps{})
		}
	}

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
			_ = aw.Write([]string{"anilist_id", "title_english", "title_romaji", "year", "type", "format", "candidate_qid", "candidate_label"})
			totalRows := 0
			for _, e := range ambiguous {
				for _, c := range e.candidates {
					_ = aw.Write([]string{
						e.anime.anilistID, e.anime.titleEnglish, e.anime.titleRomaji,
						e.anime.year, e.anime.mediaType, e.anime.format,
						c.QID, c.Label,
					})
					totalRows++
				}
			}
			aw.Flush()
			_ = af.Close()
			fmt.Fprintf(os.Stderr, "Wrote %d ambiguous anime (%d candidate rows) to %s\n",
				len(ambiguous), totalRows, *ambigFile)
		}
	}

	// ---- Write main results CSV (batch mode only) ----
	if *stream {
		return
	}
	w := csv.NewWriter(os.Stdout)
	_ = w.Write(outputCols)
	for _, a := range all {
		ep := extraMap[a.anilistID]
		if res, ok := resolved[a.anilistID]; ok {
			_ = w.Write([]string{
				res.anilistID, res.wikidataQID, res.method,
				ep.wikipediaEn, ep.wikipediaJa,
				ep.livechartID, ep.notifyID, ep.tvdbID, ep.tmdbMovieID, ep.tmdbTvID,
				ep.tvmazeID, ep.mywaifulistID, ep.unconsentingID, ep.malID,
				ep.annID, ep.animeplanetSlug,
			})
		} else {
			_ = w.Write([]string{
				a.anilistID, "", "not_found",
				"", "", "", "", "", "", "", "", "", "", "", "", "",
			})
		}
	}
	w.Flush()
}
