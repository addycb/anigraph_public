package daily

// Scheduler registration. Matches the pattern in
// internal/api/admin/pipeline/scheduler.go: a single global Scheduler
// instance is shared with the rest of the app, the tasks are
// re-registered on boot, and failures are caught + logged into the
// scheduler's per-task history file.
//
// Cadence (UTC; scheduler is UTC-only):
//   - daily_cleanup:   14:00 UTC  (prune yesterday's files; runs before compute)
//   - daily_rabbithole: 16:00 UTC = 8am PST  — compute, writes status='pending'
//   - daily_publish:    17:00 UTC = 9am PST  — flips today's pending → published
//
// Note: clock is UTC, not local. 16:00/17:00 UTC corresponds to 8am/9am
// PST (UTC-8). During PDT (March–November) those are 9am/10am local —
// pick PST-literal so the schedule is stable year-round; users see the
// artifact swap at the same UTC instant regardless of DST.
//
// Overrides:
//   DAILY_RABBITHOLE_SCHEDULE  ("HH:MM" UTC)
//   DAILY_PUBLISH_SCHEDULE     ("HH:MM" UTC)
//   DAILY_CLEANUP_SCHEDULE     ("HH:MM" UTC)

import (
	"context"
	"os"
	"time"

	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/scheduler"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	taskName            = "daily_rabbithole"
	defaultScheduleSpec = "16:00" // 8am PST = 16:00 UTC

	publishTaskName    = "daily_publish"
	publishDefaultSpec = "17:00" // 9am PST = 17:00 UTC

	cleanupTaskName    = "daily_cleanup"
	cleanupDefaultSpec = "14:00" // before compute, so today starts clean
)

var schedLogger = logging.Component("daily_schedule")

// Register schedules the daily compute + publish + cleanup tasks
// against the shared scheduler. Returns the compute spec for logging.
func Register(sched *scheduler.Scheduler, pool *pgxpool.Pool) (string, error) {
	spec := os.Getenv("DAILY_RABBITHOLE_SCHEDULE")
	if spec == "" {
		spec = defaultScheduleSpec
	}

	err := sched.Schedule(taskName, spec, func() error {
		// 45m (was 30m): leaves room for a stage-1 retry (agentMaxAttempts)
		// without the outer deadline cancelling a legitimately-slow run and
		// surfacing as a context-deadline that looks like a Gradient timeout
		// on our side. Compute runs at 16:00 and publish at 17:00, so there's
		// a full hour of wall-clock before the artifact is needed — 45m is
		// safely inside that.
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		schedLogger.Info("daily_rabbithole tick", "schedule", spec)
		return RunOnce(ctx, pool, Options{}) // today, skip if already exists
	})
	if err != nil {
		return spec, err
	}

	// Publish task — flips today's pending row(s) to published.
	publishSpec := os.Getenv("DAILY_PUBLISH_SCHEDULE")
	if publishSpec == "" {
		publishSpec = publishDefaultSpec
	}
	if perr := sched.Schedule(publishTaskName, publishSpec, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
		defer cancel()
		n, err := Publish(ctx, pool, time.Time{})
		if err != nil {
			schedLogger.Error("daily_publish failed", "error", err)
			return err
		}
		schedLogger.Info("daily_publish tick", "schedule", publishSpec, "rows_published", n)
		return nil
	}); perr != nil {
		schedLogger.Error("daily_publish register failed", "error", perr)
	} else {
		schedLogger.Info("daily_publish scheduled", "spec", publishSpec)
	}

	// Cleanup task — prune file/DB rows beyond retention.
	cleanupSpec := os.Getenv("DAILY_CLEANUP_SCHEDULE")
	if cleanupSpec == "" {
		cleanupSpec = cleanupDefaultSpec
	}
	if cerr := sched.Schedule(cleanupTaskName, cleanupSpec, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		schedLogger.Info("daily_cleanup tick", "schedule", cleanupSpec)
		_, err := Cleanup(ctx, pool)
		return err
	}); cerr != nil {
		schedLogger.Error("daily_cleanup register failed", "error", cerr)
	} else {
		schedLogger.Info("daily_cleanup scheduled", "spec", cleanupSpec)
	}
	return spec, nil
}
