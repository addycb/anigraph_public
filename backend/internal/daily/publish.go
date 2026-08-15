package daily

// Publish flips today's pending daily_artifact rows to 'published'.
//
// The compute step (RunOnce) writes rows with status='pending' (via the
// column default set by migration 054). This function is scheduled to
// run about an hour after compute so the visible artifact swaps at a
// deterministic clock time regardless of how long the compute run took.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Publish marks every pending artifact for the given date as published.
// Returns the number of rows flipped.
func Publish(ctx context.Context, pool *pgxpool.Pool, date time.Time) (int64, error) {
	if date.IsZero() {
		date = time.Now().UTC().Truncate(24 * time.Hour)
	}
	tag, err := pool.Exec(ctx, `
		UPDATE daily_artifact
		SET status = 'published'
		WHERE date = $1 AND status = 'pending'
	`, date.UTC().Format("2006-01-02"))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
