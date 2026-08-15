package sakugabooru

// Polite downloader for sakugabooru post media + ffprobe metadata
// extraction, persisting into the `sakugabooru_local` cache table.
// Owned by the daily-rabbithole pipeline (see internal/daily) but kept
// in this package so other features can reuse the cache without a new
// dependency.
//
// Storage layout (lazy, GC'd by internal/daily/gc.go):
//   <root>/<post_id % 100>/<post_id>.<ext>
// where <root> defaults to /var/lib/anigraph/sakuga and is overridable
// via SAKUGA_LOCAL_ROOT for dev/test.
//
// Rate limit: cooperative 1 req/s ceiling enforced by a package-level
// mutex+last-call timestamp. The whole feature only downloads a
// handful of clips per day, so a global gate is simpler than a token
// bucket and impossible to misuse from concurrent goroutines.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"anigraph/backend/internal/logging"
	"anigraph/backend/pkg/retry"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var dlLogger = logging.Component("sakugabooru_download")

const (
	defaultRootDir = "/var/lib/anigraph/sakuga"
	userAgent      = "anigraph.xyz/daily-feature/1.0 (contact: addisonbaum@gmail.com)"
	maxFileBytes   = 20 * 1024 * 1024 // 20MB hard cap
	httpTimeout    = 30 * time.Second
)

// LocalClip is the row written to sakugabooru_local plus the on-disk
// path. Caller can use this directly for ffmpeg reel assembly.
type LocalClip struct {
	PostID       int
	LocalPath    string
	DurationMs   int
	Width        int
	Height       int
	FPS          float64
	DownloadedAt time.Time
}

// Downloader fetches sakugabooru media, ffprobes it, and persists the
// metadata row. Construct one and reuse — it's stateless apart from
// the rate-limit mutex.
type Downloader struct {
	pool       *pgxpool.Pool
	httpClient *http.Client
	rootDir    string

	rateMu   sync.Mutex
	lastCall time.Time
}

// NewDownloader wires a Downloader. rootDir falls back to env then to
// the default constant.
func NewDownloader(pool *pgxpool.Pool) *Downloader {
	root := os.Getenv("SAKUGA_LOCAL_ROOT")
	if root == "" {
		root = defaultRootDir
	}
	return &Downloader{
		pool:       pool,
		httpClient: &http.Client{Timeout: httpTimeout},
		rootDir:    root,
	}
}

// EnsureLocal returns a cached clip if local_path is still present on
// disk; otherwise downloads + ffprobes + persists. Idempotent.
func (d *Downloader) EnsureLocal(ctx context.Context, postID int) (*LocalClip, error) {
	// Fast path: row exists and file still on disk.
	if clip, err := d.loadLocal(ctx, postID); err == nil && clip != nil {
		if _, statErr := os.Stat(clip.LocalPath); statErr == nil {
			return clip, nil
		}
		// Row says cached but file is gone (post-GC). Re-download.
		dlLogger.Info("local row present but file missing; re-downloading", "post_id", postID)
	}

	fileURL, fileExt, err := d.lookupPostURL(ctx, postID)
	if err != nil {
		return nil, fmt.Errorf("lookup post %d: %w", postID, err)
	}
	if fileExt == "" {
		fileExt = extFromURL(fileURL)
	}

	localPath := d.pathFor(postID, fileExt)
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir: %w", err)
	}

	if err := d.fetchFile(ctx, fileURL, localPath); err != nil {
		// Best-effort cleanup of partial writes; ignore unlink errors.
		_ = os.Remove(localPath)
		return nil, fmt.Errorf("fetch %s: %w", fileURL, err)
	}

	probe, err := ffprobe(ctx, localPath)
	if err != nil {
		// Keep the file — even unprobed it might be playable — but log loudly.
		dlLogger.Warn("ffprobe failed", "post_id", postID, "path", localPath, "error", err)
	}

	clip := &LocalClip{
		PostID:       postID,
		LocalPath:    localPath,
		DurationMs:   probe.DurationMs,
		Width:        probe.Width,
		Height:       probe.Height,
		FPS:          probe.FPS,
		DownloadedAt: time.Now().UTC(),
	}

	if err := d.upsertLocal(ctx, clip); err != nil {
		return nil, fmt.Errorf("persist sakugabooru_local: %w", err)
	}
	return clip, nil
}

// LookupCaption returns the cached VLM caption + motion tags for a
// post, or empty values if not yet captioned. Used by the agent loop
// to short-circuit describe_clip when a prior run already paid the cost.
func (d *Downloader) LookupCaption(ctx context.Context, postID int) (caption string, motionTags []string, ok bool, err error) {
	row := d.pool.QueryRow(ctx, `
		SELECT vlm_caption, vlm_motion_tags
		FROM sakugabooru_local
		WHERE post_id = $1 AND vlm_caption IS NOT NULL
	`, postID)
	if err := row.Scan(&caption, &motionTags); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, false, nil
		}
		return "", nil, false, err
	}
	return caption, motionTags, true, nil
}

// SaveCaption persists VLM output to sakugabooru_local. Caption is
// permanent — even after GC nukes the file, this row stays.
func (d *Downloader) SaveCaption(ctx context.Context, postID int, caption string, motionTags []string, model string) error {
	_, err := d.pool.Exec(ctx, `
		UPDATE sakugabooru_local
		SET vlm_caption = $2,
		    vlm_motion_tags = $3,
		    vlm_model = $4,
		    captioned_at = NOW()
		WHERE post_id = $1
	`, postID, caption, motionTags, model)
	return err
}

// MarkUsed bumps last_used_at — called when a clip lands in a
// committed daily artifact. Used by GC to break ties / inform future
// cache policies.
func (d *Downloader) MarkUsed(ctx context.Context, postIDs []int) error {
	if len(postIDs) == 0 {
		return nil
	}
	_, err := d.pool.Exec(ctx, `
		UPDATE sakugabooru_local
		SET last_used_at = NOW()
		WHERE post_id = ANY($1)
	`, postIDs)
	return err
}

// ---------------------------------------------------------------------------
// Internals
// ---------------------------------------------------------------------------

func (d *Downloader) loadLocal(ctx context.Context, postID int) (*LocalClip, error) {
	var clip LocalClip
	var localPath *string
	var downloadedAt *time.Time
	err := d.pool.QueryRow(ctx, `
		SELECT post_id, local_path, COALESCE(duration_ms, 0),
		       COALESCE(width, 0), COALESCE(height, 0), COALESCE(fps, 0),
		       downloaded_at
		FROM sakugabooru_local
		WHERE post_id = $1
	`, postID).Scan(&clip.PostID, &localPath, &clip.DurationMs, &clip.Width, &clip.Height, &clip.FPS, &downloadedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if localPath != nil {
		clip.LocalPath = *localPath
	}
	if downloadedAt != nil {
		clip.DownloadedAt = *downloadedAt
	}
	if clip.LocalPath == "" {
		// Row exists (likely from a prior captioning run that's been GC'd) but
		// has no file. Treat as cache miss.
		return nil, nil
	}
	return &clip, nil
}

func (d *Downloader) lookupPostURL(ctx context.Context, postID int) (fileURL string, fileExt string, err error) {
	var ext *string
	row := d.pool.QueryRow(ctx, `
		SELECT file_url, file_ext FROM sakugabooru_post WHERE post_id = $1
	`, postID)
	if err := row.Scan(&fileURL, &ext); err != nil {
		return "", "", err
	}
	if ext != nil {
		fileExt = *ext
	}
	return fileURL, fileExt, nil
}

func (d *Downloader) upsertLocal(ctx context.Context, clip *LocalClip) error {
	_, err := d.pool.Exec(ctx, `
		INSERT INTO sakugabooru_local
			(post_id, local_path, duration_ms, width, height, fps, downloaded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (post_id) DO UPDATE SET
			local_path = EXCLUDED.local_path,
			duration_ms = COALESCE(EXCLUDED.duration_ms, sakugabooru_local.duration_ms),
			width = COALESCE(EXCLUDED.width, sakugabooru_local.width),
			height = COALESCE(EXCLUDED.height, sakugabooru_local.height),
			fps = COALESCE(EXCLUDED.fps, sakugabooru_local.fps),
			downloaded_at = EXCLUDED.downloaded_at
	`, clip.PostID, clip.LocalPath, clip.DurationMs, clip.Width, clip.Height, clip.FPS, clip.DownloadedAt)
	return err
}

// allowedExts is the closed set of file extensions we'll write to disk.
// Anything else collapses to "bin". Defense in depth — extensions come
// from sakugabooru-controlled URLs and could otherwise contain "/" or
// "..", letting an attacker land bytes outside the bucket dir.
var allowedExts = map[string]bool{
	"webm": true, "mp4": true, "mov": true, "gif": true,
	"jpg": true, "jpeg": true, "png": true,
}

func (d *Downloader) pathFor(postID int, ext string) string {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if !allowedExts[ext] {
		ext = "bin"
	}
	bucket := strconv.Itoa(postID % 100)
	return filepath.Join(d.rootDir, bucket, fmt.Sprintf("%d.%s", postID, ext))
}

// fetchFile downloads with the polite UA, rate limit, retries, and a
// hard size ceiling. Writes through io.Copy so we never buffer the
// whole file in memory.
func (d *Downloader) fetchFile(ctx context.Context, url, dest string) error {
	cfg := retry.DefaultConfig(3)
	cfg.LogFunc = func(format string, args ...any) {
		dlLogger.Info(fmt.Sprintf(format, args...))
	}
	return retry.Do(cfg, func(_ int) error {
		d.gate()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return retry.Permanent(err)
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "*/*")

		resp, err := d.httpClient.Do(req)
		if err != nil {
			return err // retryable
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return fmt.Errorf("sakugabooru http %d", resp.StatusCode)
		}
		if resp.StatusCode != http.StatusOK {
			return retry.Permanent(fmt.Errorf("sakugabooru http %d", resp.StatusCode))
		}

		f, err := os.Create(dest)
		if err != nil {
			return retry.Permanent(err)
		}
		defer func() { _ = f.Close() }()

		// LimitReader caps disk usage even if Content-Length lies. We
		// want a clean error rather than a half-written 1GB file.
		n, err := io.Copy(f, io.LimitReader(resp.Body, maxFileBytes+1))
		if err != nil {
			return err // retryable
		}
		if n > maxFileBytes {
			return retry.Permanent(fmt.Errorf("file exceeds %d bytes", maxFileBytes))
		}
		if n == 0 {
			return retry.Permanent(errors.New("empty file"))
		}
		return nil
	})
}

// gate enforces a cooperative 1 req/s floor across all callers.
func (d *Downloader) gate() {
	d.rateMu.Lock()
	defer d.rateMu.Unlock()
	const minGap = time.Second
	if !d.lastCall.IsZero() {
		gap := time.Since(d.lastCall)
		if gap < minGap {
			time.Sleep(minGap - gap)
		}
	}
	d.lastCall = time.Now()
}

func extFromURL(url string) string {
	if idx := strings.LastIndex(url, "."); idx > -1 && idx > strings.LastIndex(url, "/") {
		ext := url[idx+1:]
		if q := strings.IndexAny(ext, "?#"); q >= 0 {
			ext = ext[:q]
		}
		return strings.ToLower(ext)
	}
	return ""
}

// ---------------------------------------------------------------------------
// ffprobe wrapper
// ---------------------------------------------------------------------------

type probeResult struct {
	DurationMs int
	Width      int
	Height     int
	FPS        float64
}

// ffprobe shells out to ffprobe for duration + first-video-stream
// dimensions. Returns a zero-value probeResult on parse failure rather
// than erroring — the calling pipeline can still proceed without
// metadata, just with worse reel layout heuristics.
func ffprobe(ctx context.Context, path string) (probeResult, error) {
	cmd := exec.CommandContext(ctx,
		"ffprobe",
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-select_streams", "v:0",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return probeResult{}, err
	}

	var raw struct {
		Streams []struct {
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			RFrameRate  string `json:"r_frame_rate"`
			AvgRate     string `json:"avg_frame_rate"`
			DurationStr string `json:"duration"`
		} `json:"streams"`
		Format struct {
			DurationStr string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return probeResult{}, fmt.Errorf("parse ffprobe json: %w", err)
	}

	res := probeResult{}
	if len(raw.Streams) > 0 {
		s := raw.Streams[0]
		res.Width = s.Width
		res.Height = s.Height
		res.FPS = parseFrameRate(s.RFrameRate)
		if res.FPS == 0 {
			res.FPS = parseFrameRate(s.AvgRate)
		}
		if d, ok := parseSeconds(s.DurationStr); ok {
			res.DurationMs = d
		}
	}
	if res.DurationMs == 0 {
		if d, ok := parseSeconds(raw.Format.DurationStr); ok {
			res.DurationMs = d
		}
	}
	return res, nil
}

// parseFrameRate handles ffprobe's "num/den" notation.
func parseFrameRate(s string) float64 {
	if s == "" || s == "0/0" {
		return 0
	}
	if i := strings.Index(s, "/"); i > 0 {
		num, errN := strconv.ParseFloat(s[:i], 64)
		den, errD := strconv.ParseFloat(s[i+1:], 64)
		if errN != nil || errD != nil || den == 0 {
			return 0
		}
		return num / den
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func parseSeconds(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return int(v * 1000), true
}
