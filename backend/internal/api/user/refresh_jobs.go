package user

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	refreshJobTypeRecommendations = "recommendations"
	refreshJobTypeTasteProfile    = "taste_profile"
	refreshJobTypeCFFoldIn        = "cf_fold_in"
)

// onTasteSignalChange, when set, is invoked with the user id on every favorites
// mutation (all of which funnel through EnqueueImmediateRefreshes). It lets the
// router bust in-memory personalization caches — e.g. the personalized-browse
// rerank cache — the instant a user's taste signal changes, rather than waiting
// out the cache TTL. nil in tests / CLI tools that don't wire it.
var onTasteSignalChange func(userID string)

// SetTasteSignalHook registers the callback fired on every favorites mutation.
// Not safe for concurrent registration; call once at startup from the router.
func SetTasteSignalHook(fn func(userID string)) { onTasteSignalChange = fn }

func EnqueueImmediateRefreshes(ctx context.Context, pg *pgxpool.Pool, userID string) error {
	if pg == nil {
		return nil
	}

	// Bust in-memory personalization caches immediately (before the async refresh
	// jobs below finish), so the very next browse request reflects the change.
	if onTasteSignalChange != nil {
		onTasteSignalChange(userID)
	}

	for _, jobType := range []string{refreshJobTypeTasteProfile, refreshJobTypeRecommendations} {
		if err := enqueueRefreshJob(ctx, pg, jobType, userID, nil, false); err != nil {
			return err
		}
	}

	return nil
}

func EnqueueListRefreshes(ctx context.Context, pg *pgxpool.Pool, userID string, listID int) error {
	if pg == nil {
		return nil
	}

	for _, jobType := range []string{refreshJobTypeTasteProfile, refreshJobTypeRecommendations} {
		if err := EnqueueRefreshJob(ctx, pg, jobType, userID, &listID, false); err != nil {
			return err
		}
	}

	return nil
}

func EnqueueRefreshJob(ctx context.Context, pg *pgxpool.Pool, jobType, userID string, listID *int, force bool) error {
	if pg == nil {
		return nil
	}
	return enqueueRefreshJob(ctx, pg, jobType, userID, listID, force)
}

// enqueueRefreshJobWithScope is like EnqueueRefreshJob but allows a custom scope_key.
func enqueueRefreshJobWithScope(ctx context.Context, pg *pgxpool.Pool, jobType, userID, scopeKey string, force bool) error {
	if pg == nil {
		return nil
	}
	if !force {
		var status string
		var completedAt *time.Time
		err := pg.QueryRow(ctx, `
			SELECT status, completed_at
			FROM user_refresh_job
			WHERE job_type = $1 AND user_id = $2::uuid AND scope_key = $3`,
			jobType, userID, scopeKey,
		).Scan(&status, &completedAt)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if err == nil {
			if status == "running" || status == "pending" {
				return nil
			}
			if status == "failed" && completedAt != nil && time.Since(*completedAt) < 30*time.Second {
				return nil
			}
		}
	}

	_, err := pg.Exec(ctx, `
		INSERT INTO user_refresh_job (
			job_type, user_id, list_id, scope_key, generation, status, requested_at, started_at, completed_at, error, attempts
		) VALUES (
			$1, $2::uuid, NULL, $3, 1, 'pending', CURRENT_TIMESTAMP, NULL, NULL, NULL, 0
		)
		ON CONFLICT (job_type, user_id, scope_key) DO UPDATE SET
			generation = user_refresh_job.generation + 1,
			status = 'pending',
			requested_at = CURRENT_TIMESTAMP,
			started_at = NULL,
			completed_at = NULL,
			error = NULL`,
		jobType, userID, scopeKey,
	)
	return err
}

func makeRefreshScopeKey(listID *int) string {
	if listID == nil {
		return ""
	}
	return fmt.Sprintf("list:%d", *listID)
}

func enqueueRefreshJob(ctx context.Context, pg *pgxpool.Pool, jobType, userID string, listID *int, force bool) error {
	scopeKey := makeRefreshScopeKey(listID)

	if !force {
		var status string
		var completedAt *time.Time
		err := pg.QueryRow(ctx, `
			SELECT status, completed_at
			FROM user_refresh_job
			WHERE job_type = $1 AND user_id = $2::uuid AND scope_key = $3`,
			jobType, userID, scopeKey,
		).Scan(&status, &completedAt)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if err == nil {
			if status == "running" || status == "pending" {
				return nil
			}
			if status == "failed" && completedAt != nil && time.Since(*completedAt) < 30*time.Second {
				return nil
			}
		}
	}

	_, err := pg.Exec(ctx, `
		INSERT INTO user_refresh_job (
			job_type, user_id, list_id, scope_key, generation, status, requested_at, started_at, completed_at, error, attempts
		) VALUES (
			$1, $2::uuid, $3, $4, 1, 'pending', CURRENT_TIMESTAMP, NULL, NULL, NULL, 0
		)
		ON CONFLICT (job_type, user_id, scope_key) DO UPDATE SET
			list_id = EXCLUDED.list_id,
			generation = user_refresh_job.generation + 1,
			status = 'pending',
			requested_at = CURRENT_TIMESTAMP,
			started_at = NULL,
			completed_at = NULL,
			error = NULL`,
		jobType, userID, listID, scopeKey,
	)
	return err
}
