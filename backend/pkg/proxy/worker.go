package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

const (
	DefaultPortStart = 10001
	DefaultPortEnd   = 10100
	DefaultTemplate  = "dc.decodo.com:10001:REDACTED_USER:REDACTED_PASSWORD"
)

// BrowserPreset selects which TLS fingerprint to mimic.
type BrowserPreset int

const (
	BrowserNone     BrowserPreset = iota // Go default (no spoofing)
	BrowserChrome                        // Chrome 133
	BrowserFirefox                       // Firefox 120
	BrowserSafari                        // Safari (iOS 18)
	BrowserRotating                      // Distribute Chrome/Firefox/Safari across workers
)

// Worker is a rate-limited HTTP client, optionally routing through a proxy
// with TLS fingerprint spoofing.
type Worker struct {
	client      *http.Client
	lastUsed    time.Time
	mu          sync.Mutex
	minInterval time.Duration
	jitter      time.Duration
	Preset      BrowserPreset
	// UserAgent, if non-empty, overrides the request's User-Agent header in Do().
	// Used to give each proxy a stable, distinct UA so per-UA throttling buckets
	// upstream are spread across the worker pool instead of stacking.
	UserAgent string
}

// BrowserHeaders returns the User-Agent and sec-ch-ua headers that match
// this worker's TLS fingerprint preset. Callers should set these on requests
// to avoid UA/TLS mismatches that WAFs can detect.
func (w *Worker) BrowserHeaders() (userAgent, secChUa, secChUaPlatform string) {
	switch w.Preset {
	case BrowserFirefox:
		return "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:120.0) Gecko/20100101 Firefox/120.0",
			"", // Firefox doesn't send sec-ch-ua
			""
	case BrowserSafari:
		return "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1",
			"", // Safari doesn't send sec-ch-ua
			""
	default: // Chrome or None
		return "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36",
			`"Chromium";v="133", "Not(A:Brand";v="99", "Google Chrome";v="133"`,
			`"Windows"`
	}
}

// WorkerOption configures a Worker.
type WorkerOption func(*workerConfig)

type workerConfig struct {
	timeout      time.Duration
	maxIdleConns int
	preset       BrowserPreset
	jitter       time.Duration
	userAgent    string
	perProxyUA   func(idx int) string
}

// WithTimeout sets the HTTP client timeout (default 30s).
func WithTimeout(d time.Duration) WorkerOption {
	return func(c *workerConfig) { c.timeout = d }
}

// WithMaxIdleConns sets MaxIdleConnsPerHost on the transport (default 10).
func WithMaxIdleConns(n int) WorkerOption {
	return func(c *workerConfig) { c.maxIdleConns = n }
}

// WithBrowserPreset configures TLS fingerprint spoofing via utls.
func WithBrowserPreset(p BrowserPreset) WorkerOption {
	return func(c *workerConfig) { c.preset = p }
}

// WithJitter adds random jitter to the per-worker rate limit interval.
// The actual delay will be minInterval + rand(0, jitter).
func WithJitter(d time.Duration) WorkerOption {
	return func(c *workerConfig) { c.jitter = d }
}

// WithUserAgent sets a fixed User-Agent that overrides the request's UA in Do().
// Applies to all workers built with this option.
func WithUserAgent(ua string) WorkerOption {
	return func(c *workerConfig) { c.userAgent = ua }
}

// WithPerProxyUserAgent installs a generator that produces a distinct UA per
// worker index. Only honored by BuildWorkers. The generator is called with the
// 0-based index of each worker and should be deterministic so the assignment
// stays stable across runs.
func WithPerProxyUserAgent(fn func(idx int) string) WorkerOption {
	return func(c *workerConfig) { c.perProxyUA = fn }
}

func presetToHelloID(p BrowserPreset) utls.ClientHelloID {
	switch p {
	case BrowserChrome:
		return utls.HelloChrome_Auto
	case BrowserFirefox:
		return utls.HelloFirefox_Auto
	case BrowserSafari:
		return utls.HelloIOS_Auto
	default:
		return utls.HelloGolang
	}
}

// NewWorker creates a rate-limited HTTP client. If proxyURL is empty, requests
// go direct (no proxy). When a BrowserPreset is set, TLS connections use utls
// to mimic the chosen browser's TLS fingerprint.
func NewWorker(proxyURL string, minInterval time.Duration, opts ...WorkerOption) *Worker {
	cfg := workerConfig{timeout: 30 * time.Second, maxIdleConns: 10}
	for _, o := range opts {
		o(&cfg)
	}

	var transport http.RoundTripper
	if cfg.preset != BrowserNone {
		transport = newUTLSTransport(proxyURL, presetToHelloID(cfg.preset), cfg.timeout, cfg.maxIdleConns)
	} else {
		var t *http.Transport
		if proxyURL != "" {
			p, _ := url.Parse(proxyURL)
			t = &http.Transport{
				Proxy:               http.ProxyURL(p),
				MaxIdleConnsPerHost: cfg.maxIdleConns,
			}
		} else {
			t = &http.Transport{MaxIdleConnsPerHost: cfg.maxIdleConns}
		}
		transport = t
	}

	return &Worker{
		client:      &http.Client{Transport: transport, Timeout: cfg.timeout},
		minInterval: minInterval,
		jitter:      cfg.jitter,
		Preset:      cfg.preset,
		UserAgent:   cfg.userAgent,
	}
}

// Do executes an HTTP request, blocking until the per-worker rate limit allows it.
func (w *Worker) Do(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	delay := w.minInterval
	if w.jitter > 0 {
		delay += time.Duration(rand.Int64N(int64(w.jitter)))
	}
	if elapsed := time.Since(w.lastUsed); elapsed < delay {
		time.Sleep(delay - elapsed)
	}
	w.lastUsed = time.Now()
	w.mu.Unlock()
	if w.UserAgent != "" {
		req.Header.Set("User-Agent", w.UserAgent)
	}
	return w.client.Do(req)
}

// BuildURLs parses a "host:port:user:pass" template and returns one proxy URL
// per port in [portStart, portEnd].
func BuildURLs(template string, portStart, portEnd int) []string {
	parts := strings.SplitN(template, ":", 4)
	if len(parts) < 4 {
		fmt.Fprintln(os.Stderr, "Proxy format must be host:port:username:password")
		return nil
	}
	host, user, pass := parts[0], parts[2], parts[3]
	urls := make([]string, 0, portEnd-portStart+1)
	for port := portStart; port <= portEnd; port++ {
		urls = append(urls, fmt.Sprintf("http://%s:%s@%s:%d", user, pass, host, port))
	}
	return urls
}

// rotatingPresets are cycled across workers when BrowserRotating is used.
var rotatingPresets = []BrowserPreset{BrowserChrome, BrowserFirefox, BrowserSafari}

// BuildWorkers parses a "host:port:user:pass" template and returns one Worker
// per port in [portStart, portEnd].
func BuildWorkers(template string, portStart, portEnd int, minInterval time.Duration, opts ...WorkerOption) []*Worker {
	// Probe opts once to detect rotating preset and per-proxy UA generator,
	// both of which require per-worker option overrides below.
	rotating := false
	var perProxyUA func(idx int) string
	for _, o := range opts {
		var probe workerConfig
		o(&probe)
		if probe.preset == BrowserRotating {
			rotating = true
		}
		if probe.perProxyUA != nil {
			perProxyUA = probe.perProxyUA
		}
	}

	urls := BuildURLs(template, portStart, portEnd)
	if urls == nil {
		return []*Worker{NewWorker("", minInterval, opts...)}
	}
	workers := make([]*Worker, len(urls))
	for i, u := range urls {
		if !rotating && perProxyUA == nil {
			workers[i] = NewWorker(u, minInterval, opts...)
			continue
		}
		workerOpts := make([]WorkerOption, 0, len(opts)+2)
		for _, o := range opts {
			var probe workerConfig
			o(&probe)
			// Drop the rotating-preset and per-proxy-UA opts; we replace
			// them with per-worker concrete values below.
			if probe.preset == BrowserRotating || probe.perProxyUA != nil {
				continue
			}
			workerOpts = append(workerOpts, o)
		}
		if rotating {
			workerOpts = append(workerOpts, WithBrowserPreset(rotatingPresets[i%len(rotatingPresets)]))
		}
		if perProxyUA != nil {
			workerOpts = append(workerOpts, WithUserAgent(perProxyUA(i)))
		}
		workers[i] = NewWorker(u, minInterval, workerOpts...)
	}
	return workers
}

// ---------------------------------------------------------------------------
// utlsTransport: custom RoundTripper using utls for TLS fingerprint spoofing
// ---------------------------------------------------------------------------

type utlsTransport struct {
	proxyURL     *url.URL // nil means direct
	helloID      utls.ClientHelloID
	timeout      time.Duration
	maxIdleConns int

	mu    sync.Mutex
	conns map[string]*persistConn // key: host:port
}

type persistConn struct {
	rawConn  net.Conn
	tlsConn  *utls.UConn
	h2Client *http2.ClientConn
	usedAt   time.Time
}

func newUTLSTransport(proxyURL string, helloID utls.ClientHelloID, timeout time.Duration, maxIdleConns int) *utlsTransport {
	t := &utlsTransport{
		helloID:      helloID,
		timeout:      timeout,
		maxIdleConns: maxIdleConns,
		conns:        make(map[string]*persistConn),
	}
	if proxyURL != "" {
		t.proxyURL, _ = url.Parse(proxyURL)
	}
	return t
}

func (t *utlsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	port := req.URL.Port()
	if port == "" {
		if req.URL.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)

	// For non-TLS requests, fall back to standard transport.
	if req.URL.Scheme != "https" {
		return http.DefaultTransport.RoundTrip(req)
	}

	// Try to reuse an existing h2 connection.
	t.mu.Lock()
	pc := t.conns[addr]
	if pc != nil && pc.h2Client != nil && pc.h2Client.CanTakeNewRequest() {
		pc.usedAt = time.Now()
		t.mu.Unlock()
		resp, err := pc.h2Client.RoundTrip(req)
		if err == nil {
			return resp, nil
		}
		// Connection went bad, remove and reconnect.
		t.mu.Lock()
		delete(t.conns, addr)
		t.mu.Unlock()
		_ = pc.rawConn.Close()
	} else {
		if pc != nil {
			delete(t.conns, addr)
			_ = pc.rawConn.Close()
		}
		t.mu.Unlock()
	}

	// Establish new connection.
	ctx := req.Context()
	rawConn, err := t.dialRaw(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}

	tlsConn := utls.UClient(rawConn, &utls.Config{ServerName: host}, t.helloID)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("utls handshake %s: %w", addr, err)
	}

	alpn := tlsConn.ConnectionState().NegotiatedProtocol

	switch alpn {
	case "h2":
		h2t := &http2.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // already verified by utls
			},
		}
		h2c, err := h2t.NewClientConn(tlsConn)
		if err != nil {
			_ = rawConn.Close()
			return nil, fmt.Errorf("h2 client conn: %w", err)
		}
		pc = &persistConn{
			rawConn:  rawConn,
			tlsConn:  tlsConn,
			h2Client: h2c,
			usedAt:   time.Now(),
		}
		t.mu.Lock()
		t.conns[addr] = pc
		t.mu.Unlock()
		return h2c.RoundTrip(req)

	default: // http/1.1
		// Write request, read response over the TLS conn.
		if err := req.Write(tlsConn); err != nil {
			_ = rawConn.Close()
			return nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(tlsConn), req)
		if err != nil {
			_ = rawConn.Close()
			return nil, err
		}
		// For h1, we don't pool connections (simplicity).
		// The caller closes resp.Body which closes the conn.
		return resp, nil
	}
}

// dialRaw establishes a TCP connection, optionally through an HTTP CONNECT proxy.
func (t *utlsTransport) dialRaw(ctx context.Context, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: t.timeout}

	if t.proxyURL == nil {
		return dialer.DialContext(ctx, "tcp", addr)
	}

	// Connect to the proxy.
	proxyAddr := t.proxyURL.Host
	if !strings.Contains(proxyAddr, ":") {
		proxyAddr += ":80"
	}
	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("proxy dial %s: %w", proxyAddr, err)
	}

	// Send CONNECT request.
	connectReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
	if t.proxyURL.User != nil {
		creds := t.proxyURL.User.String()
		encoded := base64.StdEncoding.EncodeToString([]byte(creds))
		connectReq += fmt.Sprintf("Proxy-Authorization: Basic %s\r\n", encoded)
	}
	connectReq += "\r\n"

	if _, err := conn.Write([]byte(connectReq)); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT write: %w", err)
	}

	// Read CONNECT response.
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT response: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT failed: %s", resp.Status)
	}

	return conn, nil
}
