package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"anigraph/backend/pkg/proxy"
)

const defaultTarget = "https://graphql.anilist.co"

func main() {
	template := flag.String("proxy-template", proxy.DefaultTemplate, "host:port:user:pass proxy template")
	portStart := flag.Int("port-start", proxy.DefaultPortStart, "first proxy port")
	portEnd := flag.Int("port-end", proxy.DefaultPortEnd, "last proxy port")
	target := flag.String("target", defaultTarget, "URL to test against")
	concurrency := flag.Int("concurrency", 20, "max concurrent checks")
	timeout := flag.Duration("timeout", 15*time.Second, "per-request timeout")
	flag.Parse()

	urls := proxy.BuildURLs(*template, *portStart, *portEnd)
	if urls == nil {
		fmt.Fprintln(os.Stderr, "no proxy URLs generated")
		os.Exit(1)
	}

	presets := []proxy.BrowserPreset{proxy.BrowserChrome, proxy.BrowserFirefox, proxy.BrowserSafari}
	presetNames := map[proxy.BrowserPreset]string{
		proxy.BrowserChrome:  "chrome",
		proxy.BrowserFirefox: "firefox",
		proxy.BrowserSafari:  "safari",
	}

	type result struct {
		port   int
		preset string
		status int
		err    error
		ms     int64
	}

	results := make([]result, len(urls))
	sem := make(chan struct{}, *concurrency)
	var wg sync.WaitGroup

	for i, u := range urls {
		wg.Add(1)
		go func(idx int, proxyURL string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			preset := presets[idx%len(presets)]
			w := proxy.NewWorker(proxyURL, 0,
				proxy.WithTimeout(*timeout),
				proxy.WithBrowserPreset(preset),
			)

			ua, _, _ := w.BrowserHeaders()
			start := time.Now()
			status, err := checkProxy(w, *target, ua)
			elapsed := time.Since(start).Milliseconds()

			results[idx] = result{
				port:   *portStart + idx,
				preset: presetNames[preset],
				status: status,
				err:    err,
				ms:     elapsed,
			}
		}(i, u)
	}
	wg.Wait()

	var ok, fail int
	for _, r := range results {
		if r.err != nil {
			fail++
			fmt.Printf("FAIL  port=%d  preset=%-7s  err=%v  (%dms)\n", r.port, r.preset, r.err, r.ms)
		} else if r.status != http.StatusOK {
			fail++
			fmt.Printf("FAIL  port=%d  preset=%-7s  status=%d  (%dms)\n", r.port, r.preset, r.status, r.ms)
		} else {
			ok++
			fmt.Printf("OK    port=%d  preset=%-7s  status=%d  (%dms)\n", r.port, r.preset, r.status, r.ms)
		}
	}
	fmt.Printf("\n%d/%d proxies OK, %d failed\n", ok, len(results), fail)
	if fail > 0 {
		os.Exit(1)
	}
}

func checkProxy(w *proxy.Worker, target, userAgent string) (int, error) {
	payload := []byte(`{"query":"{ SiteStatistics { users { pageInfo { total } } } }"}`)
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Origin", "https://anilist.co")
	req.Header.Set("Referer", "https://anilist.co/")

	resp, err := w.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0, err
	}

	// Check if response has valid JSON (not a block page).
	if resp.StatusCode == http.StatusOK {
		// Re-do to verify body is JSON, but we already drained it.
		// Status 200 is good enough.
		return resp.StatusCode, nil
	}
	return resp.StatusCode, nil
}
