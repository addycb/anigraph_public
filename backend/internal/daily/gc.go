package daily

// Post-render garbage collection: delete every local clip file EXCEPT
// the ones in today's committed artifact. VLM captions stay (the
// row's vlm_caption column is permanent); only bytes on disk go.
//
// Two passes:
//   1) DB-driven: walk sakugabooru_local rows with local_path NOT NULL,
//      unlink any whose post_id isn't in today's used set, NULL out
//      the local_path + downloaded_at columns.
//   2) Filesystem sweep: any file under the sakuga root whose post_id
//      isn't in the DB-kept set gets unlinked too (handles orphans
//      from crashed mid-pipeline runs).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"anigraph/backend/internal/logging"

	"github.com/jackc/pgx/v5/pgxpool"
)

var gcLogger = logging.Component("daily_gc")

// GC removes every clip file not in keepPostIDs. Safe to call even if
// no rows exist.
type GC struct {
	pool    *pgxpool.Pool
	rootDir string
}

func NewGC(pool *pgxpool.Pool) *GC {
	return &GC{
		pool:    pool,
		rootDir: envOrDefault("SAKUGA_LOCAL_ROOT", "/var/lib/anigraph/sakuga"),
	}
}

// Sweep deletes every clip file NOT in keepPostIDs. Returns count
// deleted + count kept for logging.
//
// Safety: refuses to sweep with an empty keep set — that's almost
// always a bug in the caller (the reel kind requires picks to render,
// so empty picks at GC time means upstream failed silently). Non-reel
// kinds intentionally wipe everything via SweepAll, which bypasses
// this guard.
func (g *GC) Sweep(ctx context.Context, keepPostIDs []int) (deleted, kept int, err error) {
	if len(keepPostIDs) == 0 {
		return 0, 0, fmt.Errorf("refusing to sweep with empty keep set (call SweepAll if intentional)")
	}
	return g.sweep(ctx, keepPostIDs)
}

// SweepAll wipes every cached clip file. Used on pair/path days
// where no clips were downloaded for the artifact — yesterday's
// reel-day clips are now orphans and should go.
func (g *GC) SweepAll(ctx context.Context) (deleted int, err error) {
	deleted, _, err = g.sweep(ctx, nil)
	return deleted, err
}

func (g *GC) sweep(ctx context.Context, keepPostIDs []int) (deleted, kept int, err error) {
	keep := map[int]bool{}
	for _, id := range keepPostIDs {
		keep[id] = true
	}

	// Pass 1: DB-driven. Walk every row with local_path set.
	rows, err := g.pool.Query(ctx, `
		SELECT post_id, local_path
		FROM sakugabooru_local
		WHERE local_path IS NOT NULL
	`)
	if err != nil {
		return 0, 0, fmt.Errorf("scan local rows: %w", err)
	}
	toDelete := []int{}
	type row struct {
		id   int
		path string
	}
	rowsList := []row{}
	for rows.Next() {
		var id int
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return 0, 0, err
		}
		rowsList = append(rowsList, row{id, path})
	}
	rows.Close()

	for _, r := range rowsList {
		if keep[r.id] {
			kept++
			continue
		}
		if err := os.Remove(r.path); err != nil && !os.IsNotExist(err) {
			gcLogger.Warn("unlink failed", "post_id", r.id, "path", r.path, "error", err)
			continue
		}
		toDelete = append(toDelete, r.id)
	}

	if len(toDelete) > 0 {
		_, err := g.pool.Exec(ctx, `
			UPDATE sakugabooru_local
			SET local_path = NULL, downloaded_at = NULL
			WHERE post_id = ANY($1)
		`, toDelete)
		if err != nil {
			return 0, kept, fmt.Errorf("update gc'd rows: %w", err)
		}
		deleted = len(toDelete)
	}

	// Pass 2: filesystem sweep for orphans (files on disk not tracked
	// by the DB). Belt-and-suspenders against crashed mid-pipeline runs.
	orphans := g.sweepOrphans(keep)
	deleted += orphans

	gcLogger.Info("sweep complete", "deleted", deleted, "kept", kept, "orphans", orphans)
	return deleted, kept, nil
}

func (g *GC) sweepOrphans(keep map[int]bool) int {
	count := 0
	// Resolve the root once and require every walked path to live
	// underneath it. Defends against symlinks that would let a Walk
	// escape into the wider filesystem.
	rootAbs, err := filepath.Abs(g.rootDir)
	if err != nil {
		return 0
	}
	_ = filepath.Walk(g.rootDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		// Skip symlinks entirely — never follow, never delete the
		// target. The downloader only ever writes regular files, so a
		// symlink under our root would be either user-installed or
		// hostile; either way, hands off.
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		// Containment check: absolute path must stay under rootAbs.
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil
		}
		if !strings.HasPrefix(abs, rootAbs+string(filepath.Separator)) {
			return nil
		}
		// Filename is "<post_id>.<ext>" inside a numeric bucket dir.
		name := info.Name()
		dot := strings.LastIndex(name, ".")
		if dot <= 0 {
			return nil
		}
		idStr := name[:dot]
		id, err := strconv.Atoi(idStr)
		if err != nil {
			return nil
		}
		if keep[id] {
			return nil
		}
		if err := os.Remove(abs); err == nil {
			count++
		}
		return nil
	})
	return count
}
