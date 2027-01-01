package engine

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

// ErrAdvisoryLockTimeout identifies the lock budget, not a migration timeout.
var ErrAdvisoryLockTimeout = errors.New("advisory lock timeout")

type runLifecycle struct {
	logger                      *slog.Logger
	command, stage              string
	started                     time.Time
	lockWait                    time.Duration
	lockAttempted, lockAcquired bool
	releaseFailed               bool
}

func beginRun(ctx context.Context, logger *slog.Logger, m audit.Metadata, command, id string) runLifecycle {
	run := runLifecycle{command: command, stage: "validate", started: time.Now()}
	if logger != nil {
		run.logger = logger.With("invocation_id", id)
		telemetry.Logger(ctx, run.logger).InfoContext(ctx, "migration run started", "event", "migration_run_started",
			"command", command, "actor", m.Actor, "environment", m.Environment, "git_sha", m.GitSHA,
			"holgut_version", m.HolgutVersion, "trace_id", m.TraceID)
	}
	return run
}

func (r runLifecycle) finishedEvent(report Report, err error) audit.RunFinished {
	now := time.Now()
	event := audit.RunFinished{
		Event: "migration_run_finished", InvocationID: report.InvocationID, RunID: report.RunID,
		OccurredAt: now.UTC(), Command: r.command, Result: "succeeded", Stage: "complete",
		DurationMS: now.Sub(r.started).Milliseconds(), Planned: len(report.Planned),
		Applied: len(report.Applied), RolledBack: len(report.RolledBack),
	}
	if err != nil {
		event.Result, event.Stage, event.ErrorCode = "failed", r.stage, runErrorCode(err)
		switch {
		case errors.Is(err, audit.ErrOutcomeUnknown):
			event.Result = "unknown"
		case errors.Is(err, audit.ErrBatchPaused):
			event.Result = "paused"
		case errors.Is(err, context.Canceled):
			event.Result = "canceled"
		}
	} else if r.command == "up" && len(report.Planned) == 0 {
		event.Result = "noop"
	}
	return event
}

func (r runLifecycle) finish(ctx context.Context, event audit.RunFinished) {
	if r.logger == nil {
		return
	}
	level := slog.LevelInfo
	if event.ErrorCode != "" {
		level = slog.LevelError
	}
	attrs := []slog.Attr{
		slog.String("event", event.Event), slog.String("command", event.Command),
		slog.String("result", event.Result), slog.String("stage", event.Stage),
		slog.Int64("duration_ms", event.DurationMS),
		slog.Bool("lock_acquired", r.lockAcquired),
		slog.Int("planned", event.Planned), slog.Int("applied", event.Applied),
		slog.Int("rolled_back", event.RolledBack),
	}
	if r.lockAttempted {
		attrs = append(attrs, slog.Int64("lock_wait_ms", r.lockWait.Milliseconds()))
	}
	if event.RunID != "" {
		attrs = append(attrs, slog.String("run_id", event.RunID))
	}
	if event.ErrorCode != "" {
		attrs = append(attrs, slog.String("error_code", event.ErrorCode))
	}
	if r.releaseFailed {
		attrs = append(attrs, slog.Bool("lock_release_failed", true))
	}
	telemetry.Logger(ctx, r.logger).LogAttrs(context.WithoutCancel(ctx), level, "migration run finished", attrs...)
}

func runErrorCode(err error) string {
	var conflict *domain.MigrationConflict
	switch {
	case errors.Is(err, audit.ErrOutcomeUnknown):
		return audit.ErrorCode(err)
	case errors.Is(err, ErrAdvisoryLockTimeout):
		return "ADVISORY_LOCK_TIMEOUT"
	case errors.As(err, &conflict):
		return conflict.Code()
	case errors.Is(err, ErrPreflight):
		return "PREFLIGHT"
	case errors.Is(err, ErrNoAppliedMigrations):
		return "NO_APPLIED_MIGRATIONS"
	default:
		return audit.ErrorCode(err)
	}
}
