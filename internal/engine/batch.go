package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

// A half-finished Down is just as dangerous as a half-finished Up, even
// though the history row still says applied. Check both under the same lock.
func checkBatches(files []domain.Migration, records []domain.VersionRecord, progress map[string]domain.Checkpoint, resume string) error {
	versions := make(map[string]domain.Migration, len(files))
	active := make(map[string]bool, len(records))
	for _, m := range files {
		versions[m.Version] = m
	}
	for _, r := range records {
		active[r.Version] = r.Status == domain.StatusApplied
	}
	for _, version := range slices.Sorted(maps.Keys(progress)) {
		p := progress[version]
		m, ok := versions[version]
		if p.State == domain.BatchCompleted {
			if !ok && !active[version] && p.Direction == domain.DirectionDown {
				continue
			}
			if active[version] != (p.Direction == domain.DirectionUp) {
				return audit.ErrBatchUnavailable
			}
		} else if active[version] != (p.Direction == domain.DirectionDown) {
			return audit.ErrBatchUnavailable
		}
		if !ok || m.Checksum != p.Checksum || m.Batch == nil || p.Name != m.Name {
			record := domain.VersionRecord{Version: version, Name: p.Name, Checksum: p.Checksum}
			return domain.HistoryConflict(record, m)
		}
		if p.State != domain.BatchCompleted && version != resume {
			return fmt.Errorf("batch %s: %w", version, BatchStateError(p.State))
		}
	}
	for _, m := range files {
		if m.Batch != nil && active[m.Version] {
			if _, ok := progress[m.Version]; !ok {
				return audit.ErrBatchUnavailable
			}
		}
		for _, v := range m.RequiresBatch {
			if versions[v].Batch == nil || v >= m.Version || active[m.Version] && !active[v] {
				return fmt.Errorf("dependency %s: %w", v, audit.ErrBatchUnavailable)
			}
		}
	}
	return nil
}

// BatchStateError classifies an incomplete checkpoint for both planning and status.
func BatchStateError(state string) error {
	switch state {
	case domain.BatchPaused:
		return audit.ErrBatchPaused
	case domain.BatchRunning:
		return audit.ErrBatchRunning
	case domain.BatchFailed:
		return audit.ErrBatchFailed
	case domain.BatchCancelled:
		return audit.ErrBatchCancelled
	default:
		return audit.ErrBatchUnavailable
	}
}

func (r attemptRun) runBatch(parent context.Context, m domain.Migration, d domain.Direction, start audit.Event, after string, began time.Time) error {
	ctx, cancel := context.WithTimeout(parent, r.batch.Timeout)
	defer cancel()
	// SIGINT stops at a transaction boundary. Cancelling an active pgx query
	// can discard the session (and its lock) before pause can be recorded.
	deadline, _ := ctx.Deadline()
	txCtx, stopTx := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer stopTx()
	if err := ctx.Err(); err != nil {
		return err
	}
	prev := r.checkpoints[m.Version]
	p := domain.Checkpoint{
		BatchProgress: domain.BatchProgress{Version: m.Version, Direction: d},
		Name:          m.Name, Checksum: m.Checksum, Revision: prev.Revision,
	}
	action := "start"
	if r.resumed != nil {
		p = *r.resumed
		action = "resume"
	} else if d == domain.DirectionDown {
		p.TableOID, p.HighWater = prev.TableOID, prev.HighWater
	}
	p.State, p.ErrorCode, p.RunID = domain.BatchRunning, "", r.id
	p.Revision++
	err := r.writer.WithTx(txCtx, func(ctx context.Context, tx TxStore) error {
		if r.resumed == nil {
			if err := tx.StartBatch(ctx, m, &p, r.batch); err != nil {
				return err
			}
		}
		return tx.SaveBatch(ctx, p, action, r.batch, r.metadata)
	})
	if err != nil {
		return err
	}
	base := p.Processed
	for n := 1; ; n++ {
		if err = ctx.Err(); err != nil {
			break
		}
		// Never advance the in-memory cursor until the commit was acknowledged.
		next := p
		var success audit.Event
		err = r.writer.WithTx(txCtx, func(ctx context.Context, tx TxStore) error {
			if err := tx.ExecBatch(ctx, m, &next, r.batch); err != nil {
				return err
			}
			next.Revision++
			event := ""
			if next.State == domain.BatchCompleted {
				event = "complete"
			}
			if err := tx.SaveBatch(ctx, next, event, r.batch, r.metadata); err != nil {
				return err
			}
			if next.State != domain.BatchCompleted {
				return nil
			}
			var finishErr error
			success, finishErr = finishStep(ctx, tx, m, start, after, time.Since(began))
			return finishErr
		})
		if err != nil {
			break
		}
		p = next
		r.logBatch(ctx, p, base, time.Since(began))
		if p.State == domain.BatchCompleted {
			r.checkpoints[m.Version] = p
			success.Log(ctx, r.logger)
			return nil
		}
		if r.batch.Limit > 0 && n >= r.batch.Limit {
			break
		}
		if r.batch.Delay > 0 {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(r.batch.Delay):
			}
			if err != nil {
				break
			}
		}
	}
	return r.stopBatch(ctx, p, err)
}

func (r attemptRun) logBatch(ctx context.Context, p domain.Checkpoint, base int64, elapsed time.Duration) {
	if r.logger == nil {
		return
	}
	rate := float64(p.Processed-base) / max(elapsed.Seconds(), 1e-9)
	var eta any
	if p.State == domain.BatchCompleted {
		eta = 0
	} else if p.EstimatedRows > p.Processed && rate > 0 {
		eta = float64(p.EstimatedRows-p.Processed) / rate
	}
	telemetry.Logger(ctx, r.logger).InfoContext(ctx, "batch progress", "run_id", p.RunID, "migration_version", p.Version,
		"direction", string(p.Direction), "state", p.State, "processed", p.Processed, "batches", p.Batches,
		"failures", p.Failures, "elapsed_ms", elapsed.Milliseconds(),
		"rows_per_second", rate, "eta_seconds", eta)
}

func (r attemptRun) stopBatch(ctx context.Context, p domain.Checkpoint, cause error) error {
	if errors.Is(cause, audit.ErrOutcomeUnknown) || errors.Is(cause, audit.ErrBatchConflict) {
		return cause
	}
	p.Revision++
	action := "fail"
	p.State = domain.BatchFailed
	if cause == nil || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		action = "pause"
		p.State = domain.BatchPaused
		p.ErrorCode = audit.ErrorCode(audit.ErrBatchPaused)
	} else {
		p.Failures++
		p.ErrorCode = audit.ErrorCode(cause)
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	saveErr := r.writer.WithTx(cleanup, func(ctx context.Context, tx TxStore) error {
		return tx.SaveBatch(ctx, p, action, r.batch, r.metadata)
	})
	if saveErr != nil {
		return errors.Join(audit.ErrBatchUnavailable, cause, saveErr)
	}
	if p.State == domain.BatchPaused {
		return errors.Join(audit.ErrBatchPaused, cause)
	}
	return cause
}
