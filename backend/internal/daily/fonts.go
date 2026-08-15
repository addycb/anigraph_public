package daily

import (
	_ "embed"
	"os"
	"path/filepath"
	"sync"
)

//go:embed assets/fonts/NotoSans-Regular.ttf
var embeddedFont []byte

var (
	fontOnce sync.Once
	fontPath string
	fontErr  error
)

// ensureFontPath returns a filesystem path to a usable TTF for ffmpeg
// drawtext. DAILY_REEL_FONT overrides; otherwise the embedded Noto Sans
// is materialized to a temp file once per process.
func ensureFontPath() (string, error) {
	if override := os.Getenv("DAILY_REEL_FONT"); override != "" {
		return override, nil
	}
	fontOnce.Do(func() {
		dir := filepath.Join(os.TempDir(), "anigraph-fonts")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fontErr = err
			return
		}
		path := filepath.Join(dir, "NotoSans-Regular.ttf")
		if _, err := os.Stat(path); err != nil {
			if err := os.WriteFile(path, embeddedFont, 0o644); err != nil {
				fontErr = err
				return
			}
		}
		fontPath = path
	})
	return fontPath, fontErr
}
