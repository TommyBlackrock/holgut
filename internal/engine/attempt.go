package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/metrics"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

type attemptRun struct {
	timeouts    domain.MigrationTimeouts
	batch       domain.BatchOptions
	checkpoints map[string]domain.Checkpoint
	resumed     *domain.Checkpoint
	resume      *audit.Event
	writer      Writer
	logger      *slog.Logger
	metrics     *metrics.Registry
	tracer      telemetry.Tracer
	metadata    audit.Metadata
	id, command string
}

func (r attemptRun) step(ctx context.Context, m domain.Migration, direction domain.Direction, before, after string) (err error) {
	if r.tracer != nil {
		var finish func(string)
		ctx, finish = telemetry.Start(ctx, r.tracer, "holgut.migration",
			telemetry.Attribute{Key: "migration.version", Value: m.Version},
			telemetry.Attribute{Key: "migration.direction", Value: string(direction)},
			telemetry.Attribute{Key: "db.system.name", Value: "postgresql"})
		defer func() { finish(traceErrorCode(err)) }()
	}
	if r.metrics == nil {
		return r.executeStep(ctx, m, direction, before, after)
	}
	started := time.Now()
	err = r.executeStep(ctx, m, direction, before, after)
	if err == nil {
		elapsed := time.Since(started)
		if direction == domain.DirectionUp {
			r.metrics.CommittedUp(elapsed)
		} else {
			r.metrics.CommittedDown(elapsed)
		}
	}
	return err
}

func (r attemptRun) executeStep(ctx context.Context, m domain.Migration, direction domain.Direction, before, after string) error {
	if direction == domain.DirectionUp && len(m.RequiresBatch) > 0 {
		latest, err := r.writer.BatchCheckpoints(ctx)
		if err != nil {
			return err
		}
		for _, v := range m.RequiresBatch {
			p, ok := latest[v]
			if !ok || p.State != domain.BatchCompleted || p.Direction != domain.DirectionUp {
				return fmt.Errorf("dependency %s: %w", v, audit.ErrBatchUnavailable)
			}
		}
	}
	if m.Batch != nil {
		if err := r.writer.EnsureBatchTables(ctx); err != nil {
			return err
		}
	}
	began := time.Now()
	start := audit.Event{
		Metadata: r.metadata, RunID: r.id, Command: r.command,
		Version: m.Version, Name: m.Name, Checksum: m.Checksum,
		Direction: string(direction), Before: before, Result: audit.Started,
		NoTransaction: m.ConcurrentIndex != nil,
	}
	var err error
	if r.resume != nil {
		if !start.NoTransaction || r.resume.Version != m.Version || r.resume.Before != before ||
			r.resume.Checksum != m.Checksum || r.resume.Name != m.Name {
			return audit.ErrRecoveryRequired
		}
		start = *r.resume
		start.Metadata = r.metadata
		if start.Actor == "" {
			start.Actor = start.Role
		}
		// Reconcile from the catalog without replaying DDL. An invalid or
		// mismatched index must leave the interrupted attempt open.
		err = r.writer.CheckIndex(ctx, m, direction)
		if err != nil && !errors.Is(err, audit.ErrNotApplied) {
			return errors.Join(audit.ErrRecoveryRequired, err)
		}
	} else {
		start, err = r.writer.AppendEvent(ctx, start)
		if err != nil {
			return fmt.Errorf("record start of %s %s: %w", direction, m.Version, err)
		}
		start.Log(ctx, r.logger)
		if m.Batch != nil {
			err = r.runBatch(ctx, m, direction, start, after, began)
			if err == nil {
				return nil
			}
			return r.fail(ctx, m, direction, start, time.Since(began), err)
		}
		if start.NoTransaction {
			err = r.writer.ExecIndex(ctx, m, direction)
		}
	}
	if err == nil {
		err = r.complete(ctx, m, direction, start, after, began)
		if err == nil {
			return nil
		}
		if start.NoTransaction {
			// The DDL is already durable even if recording success rolls back.
			err = errors.Join(audit.ErrOutcomeUnknown, err)
		}
	}
	return r.fail(ctx, m, direction, start, time.Since(began), err)
}

func (r attemptRun) complete(ctx context.Context, m domain.Migration, direction domain.Direction, start audit.Event, after string, began time.Time) error {
	var success audit.Event
	err := r.writer.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
		if !start.NoTransaction {
			if err := tx.ExecMigration(ctx, m, direction, r.timeouts); err != nil {
				return err
			}
		}
		var writeErr error
		success, writeErr = finishStep(ctx, tx, m, start, after, time.Since(began))
		return writeErr
	})
	if err == nil {
		success.Log(ctx, r.logger)
	}
	return err
}

func finishStep(ctx context.Context, tx TxStore, m domain.Migration, start audit.Event, after string, duration time.Duration) (audit.Event, error) {
	mark := tx.MarkApplied
	if start.Direction == string(domain.DirectionDown) {
		mark = tx.MarkRolledBack
	}
	if err := mark(ctx, m, duration); err != nil {
		return audit.Event{}, err
	}
	start.Result, start.After, start.DurationMS = audit.Succeeded, after, duration.Milliseconds()
	return tx.AppendEvent(ctx, start)
}

func (r attemptRun) fail(ctx context.Context, m domain.Migration, direction domain.Direction, start audit.Event, duration time.Duration, err error) error {
	cause := fmt.Errorf("%s migration %s: %w", direction, m.Version, err)
	if r.command == "redo" {
		cause = fmt.Errorf("redo: %w", cause)
	}
	finish := start
	finish.DurationMS, finish.ErrorCode = duration.Milliseconds(), audit.ErrorCode(err)
	finish.EventID = 0
	if errors.Is(err, audit.ErrOutcomeUnknown) {
		// Never contradict an unacknowledged commit with a synthetic failure.
		finish.Result = "unknown"
		finish.Log(ctx, r.logger)
		return cause
	}

	// No pool checkout: both writes use the still locked session, even on cancellation.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	finish.Result, finish.After = audit.Failed, start.Before
	recorded, eventErr := r.writer.AppendEvent(cleanup, finish)
	if eventErr != nil {
		cause = errors.Join(cause, fmt.Errorf("record failed attempt: %w", eventErr))
	} else {
		finish = recorded
	}
	finish.Log(cleanup, r.logger)
	if m.Batch != nil && errors.Is(err, audit.ErrBatchPaused) {
		return cause
	}
	if markErr := r.writer.MarkFailed(cleanup, m, finish.ErrorCode, duration); markErr != nil {
		cause = errors.Join(cause, fmt.Errorf("mark migration failed: %w", markErr))
	}
	return cause
}
