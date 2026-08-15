// Command gradient-ratelimit-probe characterizes DigitalOcean Gradient's
// rate limits for the review-summarization workload and tests whether
// extra API keys or proxy IP rotation raise sustained throughput.
//
// Two modes:
//
//	-mode=budget   (default) Read the live x-ratelimit-* headers for each
//	               configured key. Cheap (one tiny call per key). Use this
//	               to see remaining per-day token budget and to confirm
//	               whether keys share one account-wide bucket (identical
//	               remaining across keys ⇒ shared) or have independent
//	               buckets (fresh keys near the per-day limit).
//
//	-mode=load     Fire a timed, fixed-concurrency load of summary-sized
//	               requests and report completions/min, p50/p95 latency,
//	               and 429 counts. Compare configs by varying -keys and
//	               -proxies. WARNING: consumes real per-day token budget;
//	               only run when the daily bucket has headroom.
//
// Keys are read from ~/.config/digitalocean/gradient-keys.env
// (DO_GRADIENT_KEY_A1..A5) or the comma-separated -keys flag.
//
// Findings (2026-05-20, this account): all five keys share ONE
// account-wide bucket — 6,000,000 tokens/day, 500,000 tokens/min,
// 120 requests/min. Extra keys and proxies do NOT increase throughput.
// The binding constraint for bulk summarization is tokens/day. Lower
// it by sending fewer/shorter reviews per anime, or request a higher
// account limit from DO.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	baseURL = "https://inference.do-ai.run/v1/chat/completions"
	model   = "llama3.3-70b-instruct" // same model review summarization uses
)

func main() {
	mode := flag.String("mode", "budget", "budget | load")
	keysFlag := flag.String("keys", "", "comma-separated keys (default: load A1..A5 from env file)")
	proxyTmpl := flag.String("proxy-template", "", "host:port:user:pass; empty = direct")
	proxyStart := flag.Int("proxy-start", 10001, "proxy port range start")
	proxyEnd := flag.Int("proxy-end", 10010, "proxy port range end")
	conc := flag.Int("concurrency", 4, "load mode: concurrent in-flight requests")
	dur := flag.Duration("duration", 60*time.Second, "load mode: test duration")
	promptTokens := flag.Int("prompt-tokens", 2500, "load mode: approx prompt size (words) to mimic a real summary call")
	maxTokens := flag.Int("max-tokens", 700, "load mode: max completion tokens")
	flag.Parse()

	keys := loadKeys(*keysFlag)
	if len(keys) == 0 {
		fmt.Fprintln(os.Stderr, "no keys found; set -keys or ~/.config/digitalocean/gradient-keys.env")
		os.Exit(1)
	}

	var proxies []string
	if *proxyTmpl != "" {
		proxies = buildProxyURLs(*proxyTmpl, *proxyStart, *proxyEnd)
	}

	switch *mode {
	case "budget":
		runBudget(keys)
	case "load":
		runLoad(keys, proxies, *conc, *dur, *promptTokens, *maxTokens)
	default:
		fmt.Fprintf(os.Stderr, "unknown -mode %q\n", *mode)
		os.Exit(1)
	}
}

// ---- key / proxy setup -----------------------------------------------------

func loadKeys(flagVal string) []string {
	if flagVal != "" {
		var out []string
		for _, k := range strings.Split(flagVal, ",") {
			if k = strings.TrimSpace(k); k != "" {
				out = append(out, k)
			}
		}
		return out
	}
	path := os.ExpandEnv("$HOME/.config/digitalocean/gradient-keys.env")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, v, ok := strings.Cut(line, "="); ok {
			if v = strings.TrimSpace(v); strings.HasPrefix(v, "doo_") {
				out = append(out, v)
			}
		}
	}
	return out
}

// buildProxyURLs mirrors pkg/proxy.BuildURLs: one URL per port in the range.
func buildProxyURLs(tmpl string, start, end int) []string {
	parts := strings.SplitN(tmpl, ":", 4)
	if len(parts) < 4 {
		fmt.Fprintln(os.Stderr, "proxy template must be host:port:user:pass")
		return nil
	}
	host, user, pass := parts[0], parts[2], parts[3]
	var urls []string
	for p := start; p <= end; p++ {
		urls = append(urls, fmt.Sprintf("http://%s:%s@%s:%d", user, pass, host, p))
	}
	return urls
}

func clientFor(proxyURL string) *http.Client {
	t := &http.Transport{MaxIdleConnsPerHost: 32}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil {
			t.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: t, Timeout: 5 * time.Minute}
}

// ---- budget mode -----------------------------------------------------------

func runBudget(keys []string) {
	fmt.Printf("%-3s %-6s %-9s %-13s %-15s %-15s %-9s\n",
		"#", "http", "req_rem", "tokmin_rem", "tokday_lim", "tokday_rem", "reset_d")
	cl := clientFor("")
	for i, k := range keys {
		hdr, code := probe(cl, k)
		fmt.Printf("%-3d %-6d %-9s %-13s %-15s %-15s %-9s\n",
			i+1, code,
			hdr.Get("x-ratelimit-remaining-requests"),
			hdr.Get("x-ratelimit-remaining-tokens-per-minute"),
			hdr.Get("x-ratelimit-limit-tokens-per-day"),
			hdr.Get("x-ratelimit-remaining-tokens-per-day"),
			hdr.Get("x-ratelimit-reset-tokens-per-day"),
		)
	}
	fmt.Println("\nIf tokday_rem is ~identical across keys → ONE shared account-wide bucket.")
	fmt.Println("If unused keys show tokday_rem near tokday_lim → independent per-key buckets.")
}

func probe(cl *http.Client, key string) (http.Header, int) {
	body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"max_tokens":1}`)
	req, _ := http.NewRequest("POST", baseURL, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return http.Header{}, -1
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Header, resp.StatusCode
}

// ---- load mode -------------------------------------------------------------

type result struct {
	status  int
	latency time.Duration
}

func runLoad(keys, proxies []string, conc int, dur time.Duration, promptTokens, maxTokens int) {
	fmt.Printf("load test: keys=%d proxies=%d concurrency=%d duration=%s prompt~%dw max_tokens=%d\n",
		len(keys), len(proxies), conc, dur, promptTokens, maxTokens)

	// One client per proxy (round-robined) or one direct client.
	clients := []*http.Client{}
	if len(proxies) == 0 {
		clients = append(clients, clientFor(""))
	} else {
		for _, p := range proxies {
			clients = append(clients, clientFor(p))
		}
	}

	filler := strings.TrimSpace(strings.Repeat("review ", promptTokens))
	payload, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": "Summarize these anime reviews in 3 bullets:\n" + filler},
		},
		"max_tokens":  maxTokens,
		"temperature": 0.2,
	})

	ctx, cancel := context.WithTimeout(context.Background(), dur)
	defer cancel()

	var (
		mu      sync.Mutex
		results []result
		reqN    atomic.Int64
	)
	var wg sync.WaitGroup
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for ctx.Err() == nil {
				n := reqN.Add(1)
				key := keys[(int(n)-1)%len(keys)]
				cl := clients[(int(n)-1)%len(clients)]
				start := time.Now()
				code := fire(ctx, cl, key, payload)
				lat := time.Since(start)
				mu.Lock()
				results = append(results, result{status: code, latency: lat})
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	report(results, dur)
}

func fire(ctx context.Context, cl *http.Client, key string, payload []byte) int {
	req, _ := http.NewRequestWithContext(ctx, "POST", baseURL, bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return -1
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func report(results []result, dur time.Duration) {
	var ok, rl, other int
	lats := make([]time.Duration, 0, len(results))
	for _, r := range results {
		switch r.status {
		case 200:
			ok++
			lats = append(lats, r.latency)
		case 429:
			rl++
		default:
			other++
		}
	}
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	pct := func(p float64) time.Duration {
		if len(lats) == 0 {
			return 0
		}
		return lats[int(float64(len(lats)-1)*p)]
	}
	mins := dur.Minutes()
	fmt.Printf("\n--- results over %s ---\n", dur)
	fmt.Printf("total=%d  ok=%d  429=%d  other_err=%d\n", len(results), ok, rl, other)
	fmt.Printf("successful throughput: %.1f ok/min\n", float64(ok)/mins)
	fmt.Printf("latency (ok only): p50=%s p95=%s\n", pct(0.50).Round(time.Millisecond), pct(0.95).Round(time.Millisecond))
}
