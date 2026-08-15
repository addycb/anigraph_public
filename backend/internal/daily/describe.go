package daily

// VLM describe pipeline. Given a sakugabooru post_id:
//   1. EnsureLocal — download the clip if not already on disk.
//   2. Pull 3 representative frames via ffmpeg (first / middle / last),
//      resized to keep VLM token cost low.
//   3. Send the frames to Llama 4 Maverick on DO Gradient with a
//      strict-JSON prompt asking for one_line + motion_tags.
//   4. Persist into sakugabooru_local (caption + motion_tags + model).
//      Cache is permanent: a clip is described at most once across all
//      future runs of all features.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"anigraph/backend/internal/gradient"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/sakugabooru"
)

var describeLogger = logging.Component("daily_describe")

const describePrompt = `These are 3 frames sampled in order from a short animation clip.
Describe the motion in ONE sentence (subject, action, camera).
Then list 1–4 descriptors from this vocabulary ONLY:
impact frames, fluid, smears, FX work, debris, expressive face,
dynamic camera, layout, character acting, mechanical, effects animation.

Output strict JSON, no prose, no markdown fence:
{"one_line": "...", "motion_tags": ["...", "..."]}`

// Describer wraps the downloader + Gradient client. Construct once.
type Describer struct {
	downloader *sakugabooru.Downloader
	gradient   *gradient.Client
}

func NewDescriber(dl *sakugabooru.Downloader, gc *gradient.Client) *Describer {
	return &Describer{downloader: dl, gradient: gc}
}

// DescribeResult is what the agent sees back from describe_clip.
type DescribeResult struct {
	PostID     int      `json:"post_id"`
	OneLine    string   `json:"one_line"`
	MotionTags []string `json:"motion_tags"`
	FromCache  bool     `json:"from_cache"`
}

// Describe ensures the clip is local, extracts frames, calls the VLM,
// persists the caption, and returns the structured result. Hits cache
// on second-and-later asks for the same post_id.
func (d *Describer) Describe(ctx context.Context, postID int) (*DescribeResult, error) {
	if cap, tags, ok, err := d.downloader.LookupCaption(ctx, postID); err == nil && ok {
		return &DescribeResult{PostID: postID, OneLine: cap, MotionTags: tags, FromCache: true}, nil
	}
	if !d.gradient.Configured() {
		return nil, errors.New("gradient client not configured; cannot describe clip")
	}

	clip, err := d.downloader.EnsureLocal(ctx, postID)
	if err != nil {
		return nil, fmt.Errorf("ensure local: %w", err)
	}

	frames, cleanup, err := extractFrames(ctx, clip.LocalPath, 3)
	defer cleanup()
	if err != nil {
		return nil, fmt.Errorf("extract frames: %w", err)
	}

	images := make([]gradient.VisionImage, 0, len(frames))
	for _, fp := range frames {
		b, err := os.ReadFile(fp)
		if err != nil {
			return nil, fmt.Errorf("read frame %s: %w", fp, err)
		}
		images = append(images, gradient.VisionImage{MIME: "image/jpeg", Bytes: b})
	}

	resp, err := d.gradient.Vision(ctx, gradient.VisionRequest{
		Model:       gradient.ModelLlama4Maverick,
		Prompt:      describePrompt,
		Images:      images,
		Temperature: 0.2,
		MaxTokens:   200,
	})
	if err != nil {
		return nil, fmt.Errorf("vision call: %w", err)
	}

	one, tags, err := parseVLMJSON(resp)
	if err != nil {
		describeLogger.Warn("VLM returned unparseable response", "post_id", postID, "raw", resp, "error", err)
		// Fall back to using the whole response as the caption.
		one = strings.TrimSpace(resp)
		tags = nil
	}

	if err := d.downloader.SaveCaption(ctx, postID, one, tags, gradient.ModelLlama4Maverick); err != nil {
		describeLogger.Warn("persist caption failed", "post_id", postID, "error", err)
	}

	return &DescribeResult{PostID: postID, OneLine: one, MotionTags: tags, FromCache: false}, nil
}

// parseVLMJSON tolerates code fences and prose around the JSON object.
func parseVLMJSON(s string) (string, []string, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	// Find first { and last } to handle accidental prose wrapping.
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end <= start {
		return "", nil, errors.New("no JSON object in VLM response")
	}
	s = s[start : end+1]
	var parsed struct {
		OneLine    string   `json:"one_line"`
		MotionTags []string `json:"motion_tags"`
	}
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return "", nil, err
	}
	return parsed.OneLine, parsed.MotionTags, nil
}

// extractFrames pulls n frames from the clip via ffmpeg. The returned
// cleanup function MUST be called (deferred) by the caller to remove
// the temp dir.
func extractFrames(ctx context.Context, clipPath string, n int) ([]string, func(), error) {
	tmpDir, err := os.MkdirTemp("", "sakuga-frames-")
	if err != nil {
		return nil, func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	// Use a select filter that picks frames evenly across the clip.
	// max 768px long edge keeps VLM token cost bounded.
	pattern := filepath.Join(tmpDir, "frame_%03d.jpg")
	cmd := exec.CommandContext(ctx,
		"ffmpeg",
		"-loglevel", "error",
		"-i", clipPath,
		"-vf", fmt.Sprintf("select='not(mod(n\\,max(1\\,floor(n_frames/%d))))',scale='if(gt(iw,ih),768,-2)':'if(gt(iw,ih),-2,768)'", n),
		"-vsync", "vfr",
		"-vframes", strconv.Itoa(n),
		"-q:v", "3",
		pattern,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, cleanup, fmt.Errorf("ffmpeg: %w: %s", err, string(out))
	}

	// Glob the produced frames in order.
	matches, err := filepath.Glob(filepath.Join(tmpDir, "frame_*.jpg"))
	if err != nil {
		return nil, cleanup, err
	}
	if len(matches) == 0 {
		return nil, cleanup, errors.New("ffmpeg produced no frames")
	}
	return matches, cleanup, nil
}
