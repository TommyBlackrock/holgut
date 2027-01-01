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

func (r runLifecycle) finish(ctx context.Context, report Report, err error) {
	if r.logger == nil {
		return
	}
	level, result := slog.LevelInfo, "succeeded"
	stage := "complete"
	if err != nil {
		level, result, stage = slog.LevelError, "failed", r.stage
		switch {
		case errors.Is(err, audit.ErrOutcomeUnknown):
			result = "unknown"
		case errors.Is(err, audit.ErrBatchPaused):
			result = "paused"
		case errors.Is(err, context.Canceled):
			result = "canceled"
		}
	} else if r.command == "up" && len(report.Planned) == 0 {
		result = "noop"
	}
	attrs := []slog.Attr{
		slog.String("event", "migration_run_finished"), slog.String("command", r.command),
		slog.String("result", result), slog.String("stage", stage),
		slog.Int64("duration_ms", time.Since(r.started).Milliseconds()),
		slog.Bool("lock_acquired", r.lockAcquired),
		slog.Int("planned", len(report.Planned)), slog.Int("applied", len(report.Applied)),
		slog.Int("rolled_back", len(report.RolledBack)),
	}
	if r.lockAttempted {
		attrs = append(attrs, slog.Int64("lock_wait_ms", r.lockWait.Milliseconds()))
	}
	if report.RunID != "" {
		attrs = append(attrs, slog.String("run_id", report.RunID))
	}
	if err != nil {
		attrs = append(attrs, slog.String("error_code", runErrorCode(err)))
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
