package daily

// Reel assembly. Takes a FinishedArtifact + the local clip files and
// produces:
//   <daily_root>/<YYYY-MM-DD>.mp4   (h264 / yuv420p / visual-only)
//   <daily_root>/<YYYY-MM-DD>.jpg   (poster, frame at ~1s into the title card)
//
// Per-segment pipeline (each pick):
//   scale to 1280x720 letterboxed → 30fps → drawtext (title top-right,
//   bridge bottom-center with fade) → h264 → segment mp4.
//
// Then a 1.5s title card (theme + audience) prepended, all concatenated
// with the concat demuxer for a single seamless file.
//
// Visual-only: -an, no audio track. Mobile autoplay works fine without
// one as long as the <video> is muted+playsinline.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anigraph/backend/internal/logging"

	"github.com/jackc/pgx/v5/pgxpool"
)

var reelLogger = logging.Component("daily_reel")

const (
	// Portable default for local dev. Resolves relative to the
	// binary's cwd. Prod sets DAILY_REEL_ROOT explicitly via
	// docker-compose to land in the mounted ./data volume.
	defaultDailyRoot = "./data/daily"
	reelWidth        = 1280
	reelHeight       = 720
	reelFPS          = 30
	titleCardSeconds = 1.5
)

// ReelInputs is everything the renderer needs beyond the artifact
// itself: the local file path of each picked clip plus the anime title
// to burn into the segment.
type ReelInputs struct {
	Audience string
	Thesis   string
	Title    string
	Picks    []ReelPick
}

type ReelPick struct {
	AnimeID    int
	AnimeTitle string
	AnimeYear  *int
	LocalPath  string
	ClipExt    string // file extension (no dot) for the served URL
	Bridge     string
	ClipPostID int
}

// ReelOutputs is the paths the renderer wrote, served by nginx.
type ReelOutputs struct {
	ReelPath   string // relative to nginx-served root
	PosterPath string
}

// Renderer is constructed once per process. Tracks the daily output
// root + font path.
type Renderer struct {
	pool     *pgxpool.Pool
	rootDir  string
	fontFile string
}

func NewRenderer(pool *pgxpool.Pool) *Renderer {
	root := envOrDefault("DAILY_REEL_ROOT", defaultDailyRoot)
	font, err := ensureFontPath()
	if err != nil {
		reelLogger.Warn("font setup failed; drawtext will likely error", "error", err)
	}
	return &Renderer{pool: pool, rootDir: root, fontFile: font}
}

// Render produces the reel mp4 + poster jpg. Idempotent: overwrites
// any prior file for the same date.
func (r *Renderer) Render(ctx context.Context, date time.Time, inputs ReelInputs) (*ReelOutputs, error) {
	if err := os.MkdirAll(r.rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir daily root: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "daily-reel-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	segmentPaths := []string{}

	// 1) Title card.
	titleSegPath := filepath.Join(tmpDir, "00-title.mp4")
	if err := r.renderTitleCard(ctx, titleSegPath, inputs); err != nil {
		return nil, fmt.Errorf("title card: %w", err)
	}
	segmentPaths = append(segmentPaths, titleSegPath)

	// 2) Per-pick segments.
	for i, p := range inputs.Picks {
		segPath := filepath.Join(tmpDir, fmt.Sprintf("%02d-pick.mp4", i+1))
		if err := r.renderPickSegment(ctx, segPath, p); err != nil {
			return nil, fmt.Errorf("pick %d: %w", i+1, err)
		}
		segmentPaths = append(segmentPaths, segPath)
	}

	// 3) Concat.
	dateStr := date.UTC().Format("2006-01-02")
	reelOut := filepath.Join(r.rootDir, dateStr+".mp4")
	posterOut := filepath.Join(r.rootDir, dateStr+".jpg")

	if err := r.concat(ctx, tmpDir, segmentPaths, reelOut); err != nil {
		return nil, fmt.Errorf("concat: %w", err)
	}
	if err := r.extractPoster(ctx, reelOut, posterOut); err != nil {
		reelLogger.Warn("poster extraction failed", "error", err)
	}

	return &ReelOutputs{
		ReelPath:   "/daily-media/" + dateStr + ".mp4",
		PosterPath: "/daily-media/" + dateStr + ".jpg",
	}, nil
}

func (r *Renderer) renderTitleCard(ctx context.Context, out string, in ReelInputs) error {
	// Black background, big title text top, smaller audience below.
	// LLM-generated strings (title, audience) flow ONLY through
	// textfile=, never through the filter graph as `text=`. This
	// eliminates ffmpeg drawtext escaping as an injection surface.
	tmpDir := filepath.Dir(out)
	titlePath, err := writeTextFile(tmpDir, "title.txt", wrapText(in.Title, 32))
	if err != nil {
		return err
	}
	audiencePath, err := writeTextFile(tmpDir, "audience.txt", wrapText("For "+in.Audience, 50))
	if err != nil {
		return err
	}

	vf := strings.Join([]string{
		fmt.Sprintf("drawtext=fontfile=%s:textfile=%s:fontcolor=white:fontsize=44:x=(w-text_w)/2:y=(h/2)-100:line_spacing=10", escapeFilterPath(r.fontFile), escapeFilterPath(titlePath)),
		fmt.Sprintf("drawtext=fontfile=%s:textfile=%s:fontcolor=white:fontsize=24:x=(w-text_w)/2:y=(h/2)+40:line_spacing=8", escapeFilterPath(r.fontFile), escapeFilterPath(audiencePath)),
	}, ",")

	cmd := exec.CommandContext(ctx,
		"ffmpeg", "-y", "-loglevel", "error",
		"-f", "lavfi",
		"-i", fmt.Sprintf("color=c=black:s=%dx%d:r=%d:d=%.2f", reelWidth, reelHeight, reelFPS, titleCardSeconds),
		"-vf", vf,
		"-c:v", "libx264", "-preset", "medium", "-crf", "20",
		"-pix_fmt", "yuv420p",
		"-an",
		out,
	)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(outBytes))
	}
	return nil
}

func (r *Renderer) renderPickSegment(ctx context.Context, out string, p ReelPick) error {
	if p.LocalPath == "" {
		return fmt.Errorf("missing local_path for pick %d", p.AnimeID)
	}
	bridge := wrapText(p.Bridge, 50)
	titleStr := p.AnimeTitle
	if p.AnimeYear != nil {
		titleStr = fmt.Sprintf("%s (%d)", p.AnimeTitle, *p.AnimeYear)
	}

	// Both LLM-controlled strings go through textfile=, never text=, so
	// the filter graph never sees their bytes literally. Eliminates
	// drawtext-escape as an injection surface.
	tmpDir := filepath.Dir(out)
	base := strings.TrimSuffix(filepath.Base(out), ".mp4")
	titlePath, err := writeTextFile(tmpDir, base+"-title.txt", titleStr)
	if err != nil {
		return err
	}
	bridgePath, err := writeTextFile(tmpDir, base+"-bridge.txt", bridge)
	if err != nil {
		return err
	}
	font := escapeFilterPath(r.fontFile)

	vf := strings.Join([]string{
		fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", reelWidth, reelHeight),
		fmt.Sprintf("pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black", reelWidth, reelHeight),
		fmt.Sprintf("fps=%d", reelFPS),
		fmt.Sprintf("drawtext=fontfile=%s:textfile=%s:x=w-tw-32:y=32:fontsize=26:fontcolor=white:box=1:boxcolor=black@0.55:boxborderw=10", font, escapeFilterPath(titlePath)),
		fmt.Sprintf("drawtext=fontfile=%s:textfile=%s:x=(w-tw)/2:y=h-th-48:fontsize=24:fontcolor=white:line_spacing=8:box=1:boxcolor=black@0.55:boxborderw=14:alpha='if(lt(t,0.3),t/0.3,if(gt(t,T-0.3),(T-t)/0.3,1))'", font, escapeFilterPath(bridgePath)),
	}, ",")

	cmd := exec.CommandContext(ctx,
		"ffmpeg", "-y", "-loglevel", "error",
		"-i", p.LocalPath,
		"-vf", vf,
		"-c:v", "libx264", "-preset", "medium", "-crf", "20",
		"-pix_fmt", "yuv420p",
		"-an",
		out,
	)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(outBytes))
	}
	return nil
}

func (r *Renderer) concat(ctx context.Context, tmpDir string, segments []string, out string) error {
	listPath := filepath.Join(tmpDir, "concat.txt")
	listContent := strings.Builder{}
	for _, s := range segments {
		// concat demuxer requires `file 'path'` lines with single quotes.
		listContent.WriteString("file '")
		listContent.WriteString(s)
		listContent.WriteString("'\n")
	}
	if err := os.WriteFile(listPath, []byte(listContent.String()), 0o644); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx,
		"ffmpeg", "-y", "-loglevel", "error",
		"-f", "concat", "-safe", "0",
		"-i", listPath,
		"-c", "copy",
		out,
	)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(outBytes))
	}
	return nil
}

func (r *Renderer) extractPoster(ctx context.Context, reelPath, posterPath string) error {
	cmd := exec.CommandContext(ctx,
		"ffmpeg", "-y", "-loglevel", "error",
		"-ss", "0.5",
		"-i", reelPath,
		"-frames:v", "1",
		"-q:v", "2",
		posterPath,
	)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(outBytes))
	}
	return nil
}

// PersistArtifact writes the daily_artifact row with the reel paths +
// full structured payload (thesis, picks, revision trace).
func (r *Renderer) PersistArtifact(ctx context.Context, date time.Time, art *FinishedArtifact, state *AgentState, outputs *ReelOutputs) error {
	// Embed clip extension per pick so the frontend can construct the
	// served URL without guessing. art.Picks doesn't carry it — pull
	// from a fresh DB lookup of sakugabooru_local (set by Stage 2).
	internalIDs := make([]int, 0, len(art.Picks))
	for _, p := range art.Picks {
		internalIDs = append(internalIDs, p.AnimeID)
	}
	anilistByInternal := resolveAnilistIDs(ctx, r.pool, internalIDs)
	picksWithExt := make([]map[string]any, 0, len(art.Picks))
	for _, p := range art.Picks {
		var ext string
		_ = r.pool.QueryRow(ctx, `
			SELECT lower(regexp_replace(coalesce(local_path, ''), '^.*\.([^.]+)$', '\1'))
			FROM sakugabooru_local WHERE post_id = $1
		`, p.ClipPostID).Scan(&ext)
		animeID := p.AnimeID
		if al, ok := anilistByInternal[p.AnimeID]; ok {
			animeID = al
		}
		title, cover, year := FetchPickMeta(ctx, r.pool, p.AnimeID)
		picksWithExt = append(picksWithExt, map[string]any{
			"anime_id":        animeID,
			"bridge_sentence": p.BridgeSentence,
			"clip_post_id":    p.ClipPostID,
			"clip_ext":        ext,
			"title":           title,
			"cover":           cover,
			"year":            year,
		})
	}
	payload := map[string]any{
		"title":            art.Title,
		"audience":         art.Audience,
		"thesis_paragraph": art.ThesisParagraph,
		"picks":            picksWithExt,
		"trace": map[string]any{
			"tool_calls":     state.ToolCalls,
			"describe_calls": state.DescribeCalls,
			"revisions":      state.RevisionLog,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = r.pool.Exec(ctx, `
		INSERT INTO daily_artifact (date, kind, payload, reel_path, poster_path)
		VALUES ($1, 'rabbit_hole', $2, $3, $4)
		ON CONFLICT (date, kind) DO UPDATE
		SET payload = EXCLUDED.payload,
		    reel_path = EXCLUDED.reel_path,
		    poster_path = EXCLUDED.poster_path,
		    created_at = NOW()
	`, date.UTC().Format("2006-01-02"), raw, outputs.ReelPath, outputs.PosterPath)
	return err
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// writeTextFile dumps a string to a temp file inside dir. Returns the
// absolute path. Used to route LLM-controlled strings into drawtext
// via textfile= (which reads raw bytes) rather than text= (which
// requires per-character escaping inside the filter graph).
func writeTextFile(dir, name, content string) (string, error) {
	full := filepath.Join(dir, name)
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", name, err)
	}
	return full, nil
}

// escapeFilterPath protects a filesystem path passed as a filter
// option value. ffmpeg filtergraph parsing treats `:` as the
// option-separator and `\` as escape — both are common in paths.
// We only ever pass paths we constructed (font + temp dir), but
// belt-and-suspenders is cheap.
func escapeFilterPath(p string) string {
	p = strings.ReplaceAll(p, `\`, `\\`)
	p = strings.ReplaceAll(p, `:`, `\:`)
	return p
}

// wrapText inserts hard line breaks at word boundaries to keep
// drawtext rendering inside the frame. Naive but enough for English
// bridge sentences (40–220 chars).
func wrapText(s string, maxWidth int) string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return s
	}
	var out strings.Builder
	lineLen := 0
	for i, w := range words {
		if i > 0 && lineLen+1+len(w) > maxWidth {
			out.WriteString("\n")
			lineLen = 0
		} else if i > 0 {
			out.WriteString(" ")
			lineLen++
		}
		out.WriteString(w)
		lineLen += len(w)
	}
	return out.String()
}

func envOrDefault(k, dflt string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return dflt
}
