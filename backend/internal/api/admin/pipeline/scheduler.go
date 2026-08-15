package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"anigraph/backend/internal/api/httputil"
	"anigraph/backend/internal/logging"
	"anigraph/backend/internal/scheduler"
)

var schedulerLogger = logging.Component("admin_pipeline_scheduler")

var globalScheduler *scheduler.Scheduler

func getScheduler() *scheduler.Scheduler {
	if globalScheduler == nil {
		globalScheduler = scheduler.New()
	}
	return globalScheduler
}

// GlobalScheduler returns the shared scheduler used by the pipeline
// task. Other features (e.g., internal/daily) register their own
// tasks against this same instance so all scheduled work shows up in
// one admin dashboard and shares one persistent state file.
func GlobalScheduler() *scheduler.Scheduler { return getScheduler() }

// RestoreSchedules re-registers any schedules that were active before a restart.
func (h *Handler) RestoreSchedules() {
	sched := getScheduler()
	for name, state := range sched.SavedStates() {
		if state.Schedule == "" {
			continue
		}
		schedulerLogger.Info("restoring schedule", "task_name", name, "schedule", state.Schedule)
		mode := "full" // default mode
		err := sched.Schedule(name, state.Schedule, func() error {
			jobLogger, _ := newPipelineLogger(context.Background(), "restored_schedule")
			jobLogger = jobLogger.With("task_name", name, "schedule", state.Schedule)
			pipelineMu.Lock()
			if pipelineRunning {
				pipelineMu.Unlock()
				return fmt.Errorf("pipeline already in progress, skipping scheduled run")
			}
			pipelineRunning = true
			pipelineMu.Unlock()
			defer func() {
				pipelineMu.Lock()
				pipelineRunning = false
				pipelineMu.Unlock()
			}()

			runStartedAt := time.Now()
			jobLogger.Info("started", "mode", mode)
			results := h.runPipelineWithLogger(jobLogger, mode, 16)
			if summary, ok := results["summary"].(map[string]any); ok {
				if status, ok := summary["overallStatus"].(string); ok && status == "failed" {
					jobLogger.Error("completed with failure", "duration_ms", time.Since(runStartedAt).Milliseconds())
					return fmt.Errorf("pipeline failed")
				}
			}
			jobLogger.Info("completed", "duration_ms", time.Since(runStartedAt).Milliseconds())
			return nil
		})
		if err != nil {
			schedulerLogger.Error("failed to restore schedule", "task_name", name, "error", err)
		}
	}
}

// ScheduleIncrementalUpdate manages scheduled pipeline execution.
func (h *Handler) ScheduleIncrementalUpdate(w http.ResponseWriter, r *http.Request) {
	sched := getScheduler()

	var body struct {
		Action   string `json:"action"`   // schedule, unschedule, status
		Schedule string `json:"schedule"` // e.g., "24h", "03:00"
		Mode     string `json:"mode"`     // full, data-only
	}

	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		// Default to status check.
		body.Action = "status"
	}

	taskName := "incremental-update"

	switch body.Action {
	case "schedule":
		if body.Schedule == "" {
			httputil.Error(w, http.StatusBadRequest, "schedule is required (e.g., '24h', '03:00')")
			return
		}

		mode := body.Mode
		if mode == "" {
			mode = "full"
		}
		requestLogger, _ := newPipelineLogger(r.Context(), "schedule_request")
		requestLogger = requestLogger.With("task_name", taskName, "schedule", body.Schedule)

		err := sched.Schedule(taskName, body.Schedule, func() error {
			jobLogger, _ := newPipelineLogger(context.Background(), "scheduler")
			jobLogger = jobLogger.With("task_name", taskName, "schedule", body.Schedule)
			pipelineMu.Lock()
			if pipelineRunning {
				pipelineMu.Unlock()
				return fmt.Errorf("pipeline already in progress, skipping scheduled run")
			}
			pipelineRunning = true
			pipelineMu.Unlock()
			defer func() {
				pipelineMu.Lock()
				pipelineRunning = false
				pipelineMu.Unlock()
			}()

			runStartedAt := time.Now()
			jobLogger.Info("started", "mode", mode)
			results := h.runPipelineWithLogger(jobLogger, mode, 16)
			if summary, ok := results["summary"].(map[string]any); ok {
				if status, ok := summary["overallStatus"].(string); ok && status == "failed" {
					jobLogger.Error("completed with failure", "duration_ms", time.Since(runStartedAt).Milliseconds())
					return fmt.Errorf("pipeline failed")
				}
			}
			jobLogger.Info("completed", "duration_ms", time.Since(runStartedAt).Milliseconds())
			return nil
		})

		if err != nil {
			requestLogger.Error("schedule failed", "mode", mode, "error", err)
			httputil.Error(w, http.StatusBadRequest, err.Error())
			return
		}
		requestLogger.Info("scheduled incremental update", "mode", mode)

		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":      true,
			"message":      fmt.Sprintf("Scheduled %s with schedule %q", taskName, body.Schedule),
			"isScheduled":  true,
			"scheduleSpec": body.Schedule,
			"mode":         mode,
		})

	case "unschedule":
		sched.Unschedule(taskName)
		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":     true,
			"message":     "Unscheduled incremental update",
			"isScheduled": false,
		})

	default: // "status" or empty
		task := sched.GetTask(taskName)
		if task == nil {
			httputil.JSON(w, http.StatusOK, map[string]any{
				"success":     true,
				"isScheduled": false,
				"message":     "No scheduled incremental update",
			})
			return
		}

		httputil.JSON(w, http.StatusOK, map[string]any{
			"success":     true,
			"isScheduled": true,
			"taskConfig":  task,
		})
	}
}

// IncrementalUpdateLogs retrieves task run history.
func (h *Handler) IncrementalUpdateLogs(w http.ResponseWriter, r *http.Request) {
	sched := getScheduler()
	limit := httputil.QueryInt(r, "limit", 50)
	includeHistory := r.URL.Query().Get("history") == "true"

	taskName := "incremental-update"
	task := sched.GetTask(taskName)

	response := map[string]any{
		"success":    true,
		"taskConfig": task,
	}

	if includeHistory {
		history := sched.ReadHistory(taskName, limit)
		response["taskHistory"] = history
	}

	httputil.JSON(w, http.StatusOK, response)
}
