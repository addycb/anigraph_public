package daily

// Daily retention sweep. One task, two windows:
//
//   - Files in /var/lib/anigraph/daily/ older than
//     DAILY_FILE_RETENTION_DAYS (default 30) are unlinked.
//   - Rows in daily_artifact and daily_hook_cache older than
//     DAILY_METADATA_RETENTION_DAYS (default 365) are deleted.
//
// The two windows differ because the constraints differ:
//   - Files are big (MP4 reels ~15 MB each) and serve a finite social
//     share-lifecycle. 30 days covers the realistic share window.
//   - Metadata is tiny (~1–2 MB/yr total) and powers anti-repetition:
//     14-day pick blocking, 30-day thesis similarity, plus any future
//     audit. Keeping a year is essentially free.
//
// Anti-repetition correctness check: the longest current window is
// 30 days (historyWindowDaysForTheses). 365 >> 30, so the cleanup is
// always safe by an order of magnitude. If a future change extends
// the rep window past 365 days, this constant has to move first.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"anigraph/backend/internal/logging"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultFileRetentionDays     = 30
	defaultMetadataRetentionDays = 365

	// Floor: never delete metadata younger than this regardless of
	// the env setting. The longest anti-repetition window today is
	// 30 days; we leave generous headroom in case it grows.
	metadataMinRetentionFloorDays = 60
)

var cleanupLogger = logging.Component("daily_cleanup")

// CleanupResult is returned for logging/observability.
type CleanupResult struct {
	FilesDeleted    int
	FilesKept       int
	ArtifactsPruned int
	HookCachePruned int
}

// Cleanup runs both passes. Idempotent — safe to re-run.
func Cleanup(ctx context.Context, pool *pgxpool.Pool) (*CleanupResult, error) {
	res := &CleanupResult{}

	fileDays := envInt("DAILY_FILE_RETENTION_DAYS", defaultFileRetentionDays)
	metaDays := envInt("DAILY_METADATA_RETENTION_DAYS", defaultMetadataRetentionDays)

	if metaDays < metadataMinRetentionFloorDays {
		cleanupLogger.Warn("DAILY_METADATA_RETENTION_DAYS below floor; clamping",
			"requested", metaDays, "floor", metadataMinRetentionFloorDays)
		metaDays = metadataMinRetentionFloorDays
	}
	if fileDays < 1 {
		fileDays = 1
	}
	if fileDays > metaDays {
		// Files referenced by metadata that no longer exists is the
		// less-bad direction; metadata referencing files that no
		// longer exist is what the frontend's reel_available flag
		// handles. So this is fine, just worth noting.
		cleanupLogger.Info("file retention exceeds metadata retention",
			"file_days", fileDays, "metadata_days", metaDays)
	}

	cutoffFiles := time.Now().UTC().AddDate(0, 0, -fileDays)
	cutoffMeta := time.Now().UTC().AddDate(0, 0, -metaDays)

	// Pass 1: files.
	fd, fk, err := sweepDailyDir(cutoffFiles)
	if err != nil {
		cleanupLogger.Warn("daily file sweep failed", "error", err)
	}
	res.FilesDeleted = fd
	res.FilesKept = fk

	// Pass 2: metadata. Done in two separate DELETEs (artifact +
	// hook cache) since they have independent date columns.
	if n, err := deleteOlderThan(ctx, pool, "daily_artifact", cutoffMeta); err != nil {
		cleanupLogger.Warn("daily_artifact prune failed", "error", err)
	} else {
		res.ArtifactsPruned = n
	}
	if n, err := deleteOlderThan(ctx, pool, "daily_hook_cache", cutoffMeta); err != nil {
		cleanupLogger.Warn("daily_hook_cache prune failed", "error", err)
	} else {
		res.HookCachePruned = n
	}

	cleanupLogger.Info("cleanup done",
		"files_deleted", res.FilesDeleted, "files_kept", res.FilesKept,
		"artifacts_pruned", res.ArtifactsPruned,
		"hook_cache_pruned", res.HookCachePruned,
		"file_cutoff", cutoffFiles.Format("2006-01-02"),
		"metadata_cutoff", cutoffMeta.Format("2006-01-02"))
	return res, nil
}

// dailyFilenameRE matches "<YYYY-MM-DD>.<ext>" — the file naming
// scheme used by reel.go / card.go. Anything that doesn't match is
// left alone (defensive — we never delete files we can't identify).
var dailyFilenameRE = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})\.[a-z0-9]+$`)

func sweepDailyDir(cutoff time.Time) (deleted, kept int, err error) {
	root := envOrDefault("DAILY_REEL_ROOT", defaultDailyRoot)
	rootAbs, absErr := filepath.Abs(root)
	if absErr != nil {
		return 0, 0, absErr
	}

	entries, err := os.ReadDir(rootAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil // nothing to do; first deploy
		}
		return 0, 0, err
	}

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue // never follow / delete symlink targets
		}
		m := dailyFilenameRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		fileDate := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
		if !fileDate.Before(cutoff) {
			kept++
			continue
		}
		path := filepath.Join(rootAbs, e.Name())
		if err := os.Remove(path); err != nil {
			cleanupLogger.Warn("unlink failed", "path", path, "error", err)
			continue
		}
		deleted++
	}
	return deleted, kept, nil
}

func deleteOlderThan(ctx context.Context, pool *pgxpool.Pool, table string, cutoff time.Time) (int, error) {
	// Table name is interpolated, NOT user-controlled. Parameterized
	// table names aren't supported in standard SQL; we constrain the
	// allowed set instead.
	switch table {
	case "daily_artifact", "daily_hook_cache":
	default:
		return 0, fmt.Errorf("refusing to prune unknown table %q", table)
	}
	q := fmt.Sprintf(`DELETE FROM %s WHERE date < $1`, table)
	tag, err := pool.Exec(ctx, q, cutoff.Format("2006-01-02"))
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func envInt(key string, dflt int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return dflt
}

// RootDir returns the on-disk directory holding rendered reels and
// posters. Used by the router to mount /daily/* as a static file
// route.
func RootDir() string {
	return envOrDefault("DAILY_REEL_ROOT", defaultDailyRoot)
}

// FileRetentionDays returns the configured file retention window.
// Used by the API handler to decide whether to flag reel_path /
// poster_path as available in responses for older artifacts.
func FileRetentionDays() int {
	d := envInt("DAILY_FILE_RETENTION_DAYS", defaultFileRetentionDays)
	if d < 1 {
		d = 1
	}
	return d
}
