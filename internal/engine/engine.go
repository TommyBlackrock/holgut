package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/metrics"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

const lockReleaseTimeout = 5 * time.Second

type Engine struct {
	timeouts     domain.MigrationTimeouts
	batch        domain.BatchOptions
	batchVersion string
	resumeRunID  string
	metadata     audit.Metadata
	logger       *slog.Logger
	metrics      *metrics.Registry
	tracer       telemetry.Tracer
	webhook      runWebhook
	source       Source
	store        Store
	locker       Locker
}

func (e Engine) WithMigrationTimeouts(timeouts domain.MigrationTimeouts) *Engine {
	e.timeouts = timeouts
	return &e
}

func (e Engine) WithBatch(o domain.BatchOptions) *Engine {
	e.batch = o.Defaults()
	return &e
}

func (e Engine) Resume(ctx context.Context, version string) (Report, error) {
	e.batchVersion = version
	return e.runLocked(ctx, "resume")
}

func (e Engine) CancelBatch(ctx context.Context, version string) (Report, error) {
	e.batchVersion = version
	return e.runLocked(ctx, "cancel")
}

type Report struct {
	InvocationID string
	RunID        string
	Planned      []domain.Migration
	Applied      []domain.Migration
	RolledBack   []domain.Migration
}

func New(source Source, store Store, locker Locker) *Engine {
	return &Engine{
		source: source,
		store:  store,
		locker: locker,
	}
}

func (e Engine) WithAudit(metadata audit.Metadata, logger *slog.Logger) *Engine {
	e.metadata, e.logger = metadata, logger
	return &e
}

func (e Engine) WithMetrics(registry *metrics.Registry) *Engine {
	e.metrics = registry
	return &e
}

func (e Engine) WithTracer(tracer telemetry.Tracer) *Engine {
	e.tracer = tracer
	return &e
}

func (e Engine) WithResumeRun(id string) *Engine {
	e.resumeRunID = id
	return &e
}

func (e *Engine) Up(ctx context.Context) (Report, error) {
	return e.runLocked(ctx, "up")
}

func (e *Engine) Down(ctx context.Context) (Report, error) {
	return e.runLocked(ctx, "down")
}

func (e *Engine) Redo(ctx context.Context) (Report, error) {
	return e.runLocked(ctx, "redo")
}

func (e *Engine) runLocked(ctx context.Context, command string) (Report, error) {
	id := rand.Text()
	ctx, finish := telemetry.Start(ctx, e.tracer, "holgut."+command,
		telemetry.Attribute{Key: "db.system.name", Value: "postgresql"},
		telemetry.Attribute{Key: "holgut.command", Value: command},
		telemetry.Attribute{Key: "holgut.invocation_id", Value: id})
	run := beginRun(ctx, e.logger, e.metadata, command, id)
	report, err := e.executeLocked(ctx, command, &run)
	report.InvocationID = id
	event := run.finishedEvent(report, err)
	run.finish(ctx, event)
	finish(traceErrorCode(err))
	e.deliverWebhook(ctx, run.logger, event)
	return report, err
}

func (e *Engine) executeLocked(ctx context.Context, command string, run *runLifecycle) (report Report, err error) {
	if (command == "resume" || command == "cancel") && (e.batchVersion == "" || e.resumeRunID != "") {
		return report, audit.ErrBatchConflict
	}
	run.stage = "load"
	migrations, err := e.source.All(ctx)
	if err != nil {
		return report, fmt.Errorf("load migrations: %w", err)
	}
	run.stage, run.lockAttempted = "lock", true
	waitStarted := time.Now()
	lockCtx, finishLock := telemetry.Start(ctx, e.tracer, "holgut.advisory_lock.acquire")
	store, release, err := e.locker.Acquire(lockCtx)
	run.lockWait, run.lockAcquired = time.Since(waitStarted), err == nil
	finishLock(traceErrorCode(err))
	if err != nil {
		return report, fmt.Errorf("acquire migration lock: %w", err)
	}
	if e.metrics != nil {
		e.metrics.LockAcquired()
		defer e.metrics.LockReleased()
	}
	defer func() {
		if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = errors.Join(err, ctx.Err())
		}
		if releaseErr := releaseLock(release); releaseErr != nil {
			run.releaseFailed = true
			if err == nil {
				run.stage = "release"
			}
			err = errors.Join(err, releaseErr)
		}
	}()

	run.stage = "prepare"
	prepare := store.Prepare
	if e.resumeRunID != "" || e.batchVersion != "" {
		prepare = store.PrepareResume
	}
	writer, err := prepare(ctx)
	if err != nil {
		if e.batchVersion != "" && errors.Is(err, audit.ErrRecoveryRequired) {
			return report, audit.ErrBatchUnavailable
		}
		return report, fmt.Errorf("prepare migration target: %w", err)
	}
	records, err := writer.VersionRecords(ctx)
	if err != nil {
		return report, fmt.Errorf("list migration versions: %w", err)
	}

	unfinished, err := writer.UnfinishedIndex(ctx)
	if err != nil {
		return report, fmt.Errorf("check interrupted index operation: %w", err)
	}
	run.stage = "plan"
	report.RunID = rand.Text()
	if unfinished != nil || e.resumeRunID != "" {
		if unfinished == nil || e.resumeRunID == "" || unfinished.RunID != e.resumeRunID || unfinished.Direction != command {
			return Report{}, audit.ErrRecoveryRequired
		}
		report.RunID = unfinished.RunID
	}
	checkpoints, err := writer.BatchCheckpoints(ctx)
	if err != nil {
		return report, err
	}
	if checkpoints == nil {
		checkpoints = make(map[string]domain.Checkpoint)
	}
	if err := checkBatches(migrations, records, checkpoints, e.batchVersion); err != nil {
		return report, err
	}
	var resumed *domain.Checkpoint
	if e.batchVersion != "" {
		p, ok := checkpoints[e.batchVersion]
		if !ok || p.State == domain.BatchCompleted {
			return report, audit.ErrBatchConflict
		}
		if command == "cancel" {
			p.RunID = report.RunID
			p.State = domain.BatchCancelled
			p.ErrorCode = "BATCH_CANCELLED"
			p.Revision++
			run.stage = "execute"
			return report, writer.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
				return tx.SaveBatch(ctx, p, "cancel", e.batch, e.metadata)
			})
		}
		command = string(p.Direction)
		resumed = &p
	}
	attempt := attemptRun{writer: writer, logger: run.logger, metrics: e.metrics, tracer: e.tracer, metadata: e.metadata, id: report.RunID, command: command,
		resume: unfinished, timeouts: e.timeouts, batch: e.batch.Defaults(), checkpoints: checkpoints, resumed: resumed}
	var current, prior string
	for _, record := range records {
		if record.Status != domain.StatusApplied {
			continue
		}
		if record.Version > current {
			prior, current = current, record.Version
		} else {
			prior = max(prior, record.Version)
		}
	}
	if command == "up" {
		if unfinished != nil || resumed != nil {
			// Reconcile only this version. Later files may not be safe to run.
			through := e.batchVersion
			if unfinished != nil {
				through = unfinished.Version
			}
			migrations = slices.DeleteFunc(slices.Clone(migrations), func(m domain.Migration) bool {
				return m.Version > through
			})
		}
		report.Planned, err = checkedPlanUp(migrations, records)
		if err != nil {
			return report, err
		}
		if unfinished != nil && len(report.Planned) != 1 {
			return report, audit.ErrRecoveryRequired
		}
		if resumed != nil && (len(report.Planned) != 1 || report.Planned[0].Version != resumed.Version) {
			return report, audit.ErrBatchConflict
		}
		run.stage = "execute"
		for _, migration := range report.Planned {
			if err := attempt.step(ctx, migration, domain.DirectionUp, current, migration.Version); err != nil {
				return report, err
			}
			report.Applied = append(report.Applied, migration)
			current = migration.Version
		}
		return report, nil
	}

	migration, err := planDown(migrations, records)
	if err != nil {
		return report, fmt.Errorf("plan %s migration: %w", command, err)
	}
	report.Planned = []domain.Migration{migration}
	if resumed != nil && migration.Version != resumed.Version {
		return report, audit.ErrBatchConflict
	}
	// Check both halves of redo before rolling back a working version.
	if command == "redo" {
		err = errors.Join(migration.DownBlocked, migration.UpBlocked)
	} else {
		err = migration.DownBlocked
	}
	if err != nil {
		return report, err
	}
	run.stage = "execute"
	if err := attempt.step(ctx, migration, domain.DirectionDown, current, prior); err != nil {
		return report, err
	}
	report.RolledBack = append(report.RolledBack, migration)
	if command == "redo" {
		if err := attempt.step(ctx, migration, domain.DirectionUp, prior, current); err != nil {
			return report, err
		}
		report.Applied = append(report.Applied, migration)
	}
	return report, nil
}

func (e *Engine) Status(ctx context.Context) ([]domain.StatusRow, error) {
	return e.status(ctx, false)
}

func (e *Engine) StatusVerbose(ctx context.Context) ([]domain.StatusRow, error) {
	return e.status(ctx, true)
}

func (e *Engine) status(ctx context.Context, verbose bool) ([]domain.StatusRow, error) {
	migrations, err := e.source.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}

	var records []domain.VersionRecord
	var events map[string]audit.Event
	if verbose {
		_, records, events, err = e.store.StatusWithEvents(ctx)
	} else {
		records, err = e.store.AllVersions(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("list migration versions: %w", err)
	}

	return statusRows(migrations, records, events), nil
}

func statusRows(migrations []domain.Migration, records []domain.VersionRecord, events map[string]audit.Event) []domain.StatusRow {
	rows := buildStatusRows(migrations, records, events)
	if len(events) > 0 {
		// An interrupted first Up may not have a history row or even a local file.
		for version, event := range events {
			if !event.NoTransaction || event.Result != audit.Started {
				continue
			}
			i := sort.Search(len(rows), func(i int) bool { return rows[i].Version >= version })
			if i == len(rows) || rows[i].Version != version {
				rows = slices.Insert(rows, i, domain.StatusRow{Version: version, Name: event.Name, Checksum: event.Checksum, Status: domain.StatusOrphaned})
			}
		}
	}
	for i := range rows {
		if event, ok := events[rows[i].Version]; ok {
			rows[i].LatestEvent = &event
		}
	}
	return rows
}

func (e *Engine) DBVersion(ctx context.Context) (string, error) {
	version, err := e.store.DBVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("get db version: %w", err)
	}

	return version, nil
}

func buildStatusRows(
	migrations []domain.Migration,
	records []domain.VersionRecord,
	events map[string]audit.Event,
) []domain.StatusRow {
	migrationsByVersion := make(map[string]domain.Migration, len(migrations))
	for _, migration := range migrations {
		migrationsByVersion[migration.Version] = migration
	}

	seenVersions := make(map[string]struct{}, len(records))
	rows := make([]domain.StatusRow, 0, len(migrations)+len(records))

	var current domain.VersionRecord
	for _, record := range records {
		if record.Status == domain.StatusApplied && record.Version > current.Version {
			current = record
		}
		migration, hasMigration := migrationsByVersion[record.Version]
		seenVersions[record.Version] = struct{}{}

		status := record.Status
		name := record.Name

		if !hasMigration {
			status = domain.StatusOrphaned
		} else {
			name = migration.Name

			if (record.Status == domain.StatusApplied || record.Batch != nil) && migration.Checksum != record.Checksum {
				status = domain.StatusChanged
			}
		}

		var conflict *domain.MigrationConflict
		if status == domain.StatusChanged || status == domain.StatusOrphaned {
			conflict = domain.HistoryConflict(record, migration)
		}
		rows = append(rows, domain.StatusRow{
			Conflict:     conflict,
			Batch:        record.Batch,
			Version:      record.Version,
			Checksum:     record.Checksum,
			Name:         name,
			Status:       status,
			UpdatedAt:    record.UpdatedAt,
			DurationMS:   record.DurationMS,
			ErrorMessage: record.ErrorMessage,
		})
	}

	for _, migration := range migrations {
		if _, ok := seenVersions[migration.Version]; ok {
			continue
		}

		rows = append(rows, domain.StatusRow{
			Version:  migration.Version,
			Checksum: migration.Checksum,
			Name:     migration.Name,
			Status:   domain.StatusPending,
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Version < rows[j].Version
	})

	if current.Version != "" {
		latest := rows[len(rows)-1].Version
		for i := range rows {
			row := &rows[i]
			if row.Version >= current.Version {
				break
			}
			if row.Status != domain.StatusPending && row.Status != domain.StatusRolledBack {
				continue
			}
			var suggested string
			if _, attempted := events[row.Version]; !attempted && row.Status == domain.StatusPending && row.Batch == nil {
				latest = domain.NextVersion(latest)
				suggested = latest
			}
			row.Conflict = domain.OutOfOrder(migrationsByVersion[row.Version], current, suggested)
		}
	}
	return rows
}

func releaseLock(release func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
	defer cancel()

	if err := release(ctx); err != nil {
		return fmt.Errorf("release migration lock: %w", err)
	}

	return nil
}
