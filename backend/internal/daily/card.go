package daily

// OG-only composite renderer for the pair + path kinds.
//
// The in-page view of /daily renders pair/path artifacts as native
// HTML/CSS using per-pick cover URLs (see vue-app/src/pages/daily.vue).
// This renderer's sole job is to produce a 1200x630 JPG that social
// platforms (Twitter, Discord, Slack, iMessage) display as the link
// preview via the og:image meta tag.
//
// Layout: a single row of cover images on a dark background. No text —
// the share preview's title and description come from og:title /
// og:description meta tags the page sets at runtime, so we don't need
// to burn anything into the image.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anigraph/backend/internal/logging"

	"github.com/jackc/pgx/v5/pgxpool"
)

var cardLogger = logging.Component("daily_card")

const (
	cardWidth       = 1200
	cardHeight      = 630
	cardHTTPTimeout = 15 * time.Second
)

// CardPick is the per-pick projection the renderer needs.
type CardPick struct {
	AnimeID    int
	AnimeTitle string
	AnimeYear  *int
	PosterURL  string // anime.cover_image_large (or fallback)
	Bridge     string
}

// CardInputs is the artifact projection. Title/Audience/Thesis are
// kept on the struct for caller compatibility but are not used in the
// rendered image — they reach social previews via og:* meta tags.
type CardInputs struct {
	Kind     ArtifactKind
	Title    string
	Audience string
	Thesis   string
	Picks    []CardPick
}

type CardRenderer struct {
	pool       *pgxpool.Pool
	rootDir    string
	httpClient *http.Client
}

func NewCardRenderer(pool *pgxpool.Pool) *CardRenderer {
	return &CardRenderer{
		pool:       pool,
		rootDir:    envOrDefault("DAILY_REEL_ROOT", defaultDailyRoot),
		httpClient: &http.Client{Timeout: cardHTTPTimeout},
	}
}

// Render produces <rootDir>/<DATE>.jpg — a single horizontal strip of
// cover images, centered. Idempotent: overwrites.
func (c *CardRenderer) Render(ctx context.Context, date time.Time, in CardInputs) (*ReelOutputs, error) {
	if len(in.Picks) == 0 {
		return nil, fmt.Errorf("card render requires >=1 pick, got 0")
	}
	if err := os.MkdirAll(c.rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir daily root: %w", err)
	}
	tmpDir, err := os.MkdirTemp("", "daily-card-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	// Fetch each cover; on failure, write a solid placeholder PNG so
	// the filter graph always has an input file at the expected path.
	posterPaths := make([]string, len(in.Picks))
	for i := range in.Picks {
		if path, ok := c.fetchPoster(ctx, tmpDir, i, in.Picks[i].PosterURL); ok {
			posterPaths[i] = path
		} else {
			placeholder := filepath.Join(tmpDir, fmt.Sprintf("poster_%d_ph.png", i))
			if err := writeSolidPNG(ctx, placeholder); err != nil {
				return nil, fmt.Errorf("placeholder pick %d: %w", i, err)
			}
			posterPaths[i] = placeholder
		}
	}

	dateStr := date.UTC().Format("2006-01-02")
	out := filepath.Join(c.rootDir, dateStr+".jpg")
	if err := c.composite(ctx, posterPaths, out); err != nil {
		return nil, err
	}
	return &ReelOutputs{
		ReelPath:   "",
		PosterPath: "/daily-media/" + dateStr + ".jpg",
	}, nil
}

// composite arranges N posters in a centered horizontal strip on a
// dark canvas. Poster width scales down as N grows so 2 and 5 both fit.
func (c *CardRenderer) composite(ctx context.Context, posterPaths []string, out string) error {
	n := len(posterPaths)
	// Target ~80% of canvas width split across N covers + (N-1) gaps.
	// Heights derive from the 2:3 cover aspect, capped at 60% of canvas.
	const gap = 40
	maxStripW := cardWidth * 84 / 100
	pw := (maxStripW - gap*(n-1)) / n
	ph := pw * 3 / 2
	if maxH := cardHeight * 78 / 100; ph > maxH {
		ph = maxH
		pw = ph * 2 / 3
	}
	// Force even cover dimensions. The composite filter graph negotiates an
	// even-dimension pixel format (yuv420p) for the overlay/output; with an
	// odd pad target ffmpeg rounds the frame up a pixel and then aborts with
	// "Padded dimensions cannot be smaller than input dimensions". Rounding
	// pw/ph down to even sidesteps it (sub-pixel layout impact).
	pw -= pw % 2
	ph -= ph % 2
	totalW := n*pw + gap*(n-1)
	startX := (cardWidth - totalW) / 2
	startY := (cardHeight - ph) / 2

	filters := []string{
		fmt.Sprintf("color=c=#0a0a0a:s=%dx%d:d=1[bg]", cardWidth, cardHeight),
	}
	cur := "bg"
	for i := range posterPaths {
		filters = append(filters, fmt.Sprintf(
			"[%d:v]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:#1a1a1a[p%d]",
			i+1, pw, ph, pw, ph, i,
		))
		next := fmt.Sprintf("ov%d", i)
		if i == n-1 {
			next = "v"
		}
		filters = append(filters, fmt.Sprintf("[%s][p%d]overlay=x=%d:y=%d[%s]",
			cur, i, startX+i*(pw+gap), startY, next))
		cur = next
	}

	args := []string{
		"-y", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=#0a0a0a:s=%dx%d:d=1", cardWidth, cardHeight),
	}
	for _, p := range posterPaths {
		args = append(args, "-loop", "1", "-i", p)
	}
	args = append(args,
		"-filter_complex", strings.Join(filters, ";"),
		"-map", "[v]",
		"-frames:v", "1",
		"-q:v", "3",
		out,
	)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, string(outBytes))
	}
	return nil
}

// fetchPoster downloads a poster to tmpDir. Failures are tolerated —
// the caller substitutes a solid-color placeholder.
func (c *CardRenderer) fetchPoster(ctx context.Context, tmpDir string, idx int, url string) (string, bool) {
	if url == "" {
		return "", false
	}
	dest := filepath.Join(tmpDir, fmt.Sprintf("poster_%d.jpg", idx))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("User-Agent", "anigraph.xyz/daily-feature/1.0")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		cardLogger.Warn("poster fetch failed", "url", url, "error", err)
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		cardLogger.Warn("poster fetch non-200", "url", url, "status", resp.StatusCode)
		return "", false
	}
	f, err := os.Create(dest)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	if _, err := io.Copy(f, io.LimitReader(resp.Body, 5*1024*1024)); err != nil {
		return "", false
	}
	return dest, true
}

// writeSolidPNG emits a single-frame neutral-gray PNG to dest, used
// when a cover fetch fails so the filter graph always has an input.
func writeSolidPNG(ctx context.Context, dest string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=#2a2a2a:s=300x450:d=1",
		"-frames:v", "1",
		dest,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("placeholder: %w: %s", err, string(out))
	}
	return nil
}

// PersistArtifact writes the daily_artifact row for card kinds.
func (c *CardRenderer) PersistArtifact(ctx context.Context, date time.Time, kind ArtifactKind, art *FinishedArtifact, state *AgentState, outputs *ReelOutputs) error {
	internalIDs := make([]int, 0, len(art.Picks))
	for _, p := range art.Picks {
		internalIDs = append(internalIDs, p.AnimeID)
	}
	anilistByInternal := resolveAnilistIDs(ctx, c.pool, internalIDs)
	translatedPicks := make([]map[string]any, 0, len(art.Picks))
	for _, p := range art.Picks {
		animeID := p.AnimeID
		if al, ok := anilistByInternal[p.AnimeID]; ok {
			animeID = al
		}
		title, cover, year := FetchPickMeta(ctx, c.pool, p.AnimeID)
		translatedPicks = append(translatedPicks, map[string]any{
			"anime_id":        animeID,
			"bridge_sentence": p.BridgeSentence,
			"clip_post_id":    p.ClipPostID,
			"title":           title,
			"cover":           cover,
			"year":            year,
		})
	}
	payload := map[string]any{
		"title":            art.Title,
		"audience":         art.Audience,
		"thesis_paragraph": art.ThesisParagraph,
		"picks":            translatedPicks,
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
	var reelPath any
	if outputs.ReelPath != "" {
		reelPath = outputs.ReelPath
	}
	_, err = c.pool.Exec(ctx, `
		INSERT INTO daily_artifact (date, kind, payload, reel_path, poster_path)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (date, kind) DO UPDATE
		SET payload = EXCLUDED.payload,
		    reel_path = EXCLUDED.reel_path,
		    poster_path = EXCLUDED.poster_path,
		    created_at = NOW()
	`, date.UTC().Format("2006-01-02"), string(kind), raw, reelPath, outputs.PosterPath)
	return err
}

// FetchPickMeta returns the display title, best cover url, and season
// year for an anime (by internal id), for baking into the persisted
// daily payload so the frontend can render picks on first paint without
// a per-pick /anime/{id} round trip. Missing fields come back as zero
// values; year is nil when unknown.
func FetchPickMeta(ctx context.Context, pool *pgxpool.Pool, animeID int) (title, cover string, year *int) {
	_ = pool.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(title_english, ''), NULLIF(title_romaji, ''), title, ''),
		       COALESCE(NULLIF(cover_image_large, ''), NULLIF(cover_image_extra_large, ''), cover_image, ''),
		       season_year
		FROM anime WHERE id = $1
	`, animeID).Scan(&title, &cover, &year)
	return title, cover, year
}

// FetchCoverURL returns the best cover image url for an anime, or
// empty string if none recorded.
func FetchCoverURL(ctx context.Context, pool *pgxpool.Pool, animeID int) string {
	var u string
	_ = pool.QueryRow(ctx, `
		SELECT COALESCE(cover_image_large, cover_image, cover_image_extra_large, cover_image_medium, '')
		FROM anime WHERE id = $1
	`, animeID).Scan(&u)
	return u
}
