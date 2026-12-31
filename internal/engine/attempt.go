package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

type attemptRun struct {
	writer      Writer
	logger      *slog.Logger
	metadata    audit.Metadata
	id, command string
}

func (r attemptRun) step(ctx context.Context, m domain.Migration, direction domain.Direction, before, after string) error {
	start, err := r.writer.AppendEvent(ctx, audit.Event{
		Metadata: r.metadata, RunID: r.id, Command: r.command,
		Version: m.Version, Name: m.Name, Checksum: m.Checksum,
		Direction: string(direction), Before: before, Result: audit.Started,
	})
	if err != nil {
		return fmt.Errorf("record start of %s %s: %w", direction, m.Version, err)
	}
	start.Log(ctx, r.logger)
	began := time.Now()
	var success audit.Event
	err = r.writer.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
		if err := tx.ExecMigration(ctx, m, direction); err != nil {
			return err
		}
		duration := time.Since(began)
		mark := tx.MarkApplied
		if direction == domain.DirectionDown {
			mark = tx.MarkRolledBack
		}
		if err := mark(ctx, m, duration); err != nil {
			return err
		}
		// The state transition and its successful audit record commit together.
		finish := start
		finish.Result, finish.After, finish.DurationMS = audit.Succeeded, after, duration.Milliseconds()
		var writeErr error
		success, writeErr = tx.AppendEvent(ctx, finish)
		return writeErr
	})
	if err == nil {
		success.Log(ctx, r.logger)
		return nil
	}

	cause := fmt.Errorf("%s migration %s: %w", direction, m.Version, err)
	if r.command == "redo" {
		cause = fmt.Errorf("redo: %w", cause)
	}
	duration := time.Since(began)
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
	finish.Result, finish.After = audit.Failed, before
	recorded, eventErr := r.writer.AppendEvent(cleanup, finish)
	if eventErr != nil {
		cause = errors.Join(cause, fmt.Errorf("record failed attempt: %w", eventErr))
	} else {
		finish = recorded
	}
	finish.Log(cleanup, r.logger)
	if markErr := r.writer.MarkFailed(cleanup, m, finish.ErrorCode, duration); markErr != nil {
		cause = errors.Join(cause, fmt.Errorf("mark migration failed: %w", markErr))
	}
	return cause
}
