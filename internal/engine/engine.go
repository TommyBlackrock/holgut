package engine

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

const lockReleaseTimeout = 5 * time.Second

type Engine struct {
	source Source
	store  Store
	locker Locker
}

type Report struct {
	Planned    []domain.Migration
	Applied    []domain.Migration
	RolledBack []domain.Migration
}

func New(source Source, store Store, locker Locker) *Engine {
	return &Engine{
		source: source,
		store:  store,
		locker: locker,
	}
}

func (e *Engine) Up(ctx context.Context) (report Report, err error) {
	migrations, err := e.source.All(ctx)
	if err != nil {
		return report, fmt.Errorf("load migrations: %w", err)
	}

	release, err := e.locker.Acquire(ctx)
	if err != nil {
		return report, fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		if releaseErr := releaseLock(release); releaseErr != nil && err == nil {
			err = releaseErr
		}
	}()

	if err := e.store.EnsureVersionTable(ctx); err != nil {
		return report, fmt.Errorf("ensure version table: %w", err)
	}

	applied, err := e.store.AppliedVersions(ctx)
	if err != nil {
		return report, fmt.Errorf("list applied migrations: %w", err)
	}

	pending, err := planUp(migrations, applied)
	if err != nil {
		return report, fmt.Errorf("plan migrations: %w", err)
	}

	report.Planned = pending

	for _, migration := range pending {
		startedAt := time.Now()

		err := e.store.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
			if err := tx.ExecMigration(ctx, migration, domain.DirectionUp); err != nil {
				return err
			}

			return tx.MarkApplied(ctx, migration, time.Since(startedAt))
		})
		if err != nil {
			duration := time.Since(startedAt)

			if markErr := e.store.MarkFailed(ctx, migration, err, duration); markErr != nil {
				return report, fmt.Errorf(
					"migration %s failed: %w; additionally failed to mark migration failed: %w",
					migration.Version,
					err,
					markErr,
				)
			}

			return report, fmt.Errorf("migration %s failed: %w", migration.Version, err)
		}

		report.Applied = append(report.Applied, migration)
	}

	return report, nil
}

func (e *Engine) Down(ctx context.Context) (report Report, err error) {
	migrations, err := e.source.All(ctx)
	if err != nil {
		return report, fmt.Errorf("load migrations: %w", err)
	}

	release, err := e.locker.Acquire(ctx)
	if err != nil {
		return report, fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		if releaseErr := releaseLock(release); releaseErr != nil && err == nil {
			err = releaseErr
		}
	}()

	if err := e.store.EnsureVersionTable(ctx); err != nil {
		return report, fmt.Errorf("ensure version table: %w", err)
	}

	applied, err := e.store.AppliedVersions(ctx)
	if err != nil {
		return report, fmt.Errorf("list applied migrations: %w", err)
	}

	migration, err := planDown(migrations, applied)
	if err != nil {
		return report, fmt.Errorf("plan down migration: %w", err)
	}

	report.Planned = []domain.Migration{migration}

	startedAt := time.Now()

	err = e.store.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
		if err := tx.ExecMigration(ctx, migration, domain.DirectionDown); err != nil {
			return err
		}

		return tx.MarkRolledBack(ctx, migration, time.Since(startedAt))
	})
	if err != nil {
		duration := time.Since(startedAt)

		if markErr := e.store.MarkFailed(ctx, migration, err, duration); markErr != nil {
			return report, fmt.Errorf(
				"rollback migration %s failed: %w; additionally failed to mark migration failed: %w",
				migration.Version,
				err,
				markErr,
			)
		}

		return report, fmt.Errorf("rollback migration %s failed: %w", migration.Version, err)
	}

	report.RolledBack = append(report.RolledBack, migration)

	return report, nil
}

func (e *Engine) Redo(ctx context.Context) (report Report, err error) {
	migrations, err := e.source.All(ctx)
	if err != nil {
		return report, fmt.Errorf("load migrations: %w", err)
	}

	release, err := e.locker.Acquire(ctx)
	if err != nil {
		return report, fmt.Errorf("acquire migration lock: %w", err)
	}

	defer func() {
		if releaseErr := releaseLock(release); releaseErr != nil && err == nil {
			err = releaseErr
		}
	}()

	if err := e.store.EnsureVersionTable(ctx); err != nil {
		return report, fmt.Errorf("ensure version table: %w", err)
	}

	applied, err := e.store.AppliedVersions(ctx)
	if err != nil {
		return report, fmt.Errorf("list applied migrations: %w", err)
	}

	migration, err := planDown(migrations, applied)
	if err != nil {
		return report, fmt.Errorf("plan redo migration: %w", err)
	}

	report.Planned = []domain.Migration{migration}

	downStartedAt := time.Now()
	err = e.store.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
		if err := tx.ExecMigration(ctx, migration, domain.DirectionDown); err != nil {
			return err
		}

		return tx.MarkRolledBack(ctx, migration, time.Since(downStartedAt))
	})
	if err != nil {
		duration := time.Since(downStartedAt)

		if markErr := e.store.MarkFailed(ctx, migration, err, duration); markErr != nil {
			return report, fmt.Errorf(
				"redo down migration %s failed: %w; additionally failed to mark migration failed: %w",
				migration.Version,
				err,
				markErr,
			)
		}

		return report, fmt.Errorf("redo down migration %s failed: %w", migration.Version, err)
	}

	report.RolledBack = append(report.RolledBack, migration)

	upStartedAt := time.Now()

	err = e.store.WithTx(ctx, func(ctx context.Context, tx TxStore) error {
		if err := tx.ExecMigration(ctx, migration, domain.DirectionUp); err != nil {
			return err
		}

		return tx.MarkApplied(ctx, migration, time.Since(upStartedAt))
	})
	if err != nil {
		duration := time.Since(upStartedAt)

		if markErr := e.store.MarkFailed(ctx, migration, err, duration); markErr != nil {
			return report, fmt.Errorf(
				"redo up migration %s failed: %w; additionally failed to mark migration failed: %w",
				migration.Version,
				err,
				markErr,
			)
		}

		return report, fmt.Errorf("redo up migration %s failed: %w", migration.Version, err)
	}

	report.Applied = append(report.Applied, migration)

	return report, nil
}

func (e *Engine) Status(ctx context.Context) ([]domain.StatusRow, error) {
	migrations, err := e.source.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}

	if err := e.store.EnsureVersionTable(ctx); err != nil {
		return nil, fmt.Errorf("ensure version table: %w", err)
	}

	records, err := e.store.AllVersions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list migration versions: %w", err)
	}

	return buildStatusRows(migrations, records), nil

}

func (e *Engine) DBVersion(ctx context.Context) (string, error) {
	if err := e.store.EnsureVersionTable(ctx); err != nil {
		return "", fmt.Errorf("ensure version table: %w", err)
	}

	version, err := e.store.DBVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("get db version: %w", err)
	}

	return version, nil
}

func buildStatusRows(
	migrations []domain.Migration,
	records []domain.VersionRecord,
) []domain.StatusRow {
	migrationsByVersion := make(map[string]domain.Migration, len(migrations))
	for _, migration := range migrations {
		migrationsByVersion[migration.Version] = migration
	}

	seenVersions := make(map[string]struct{}, len(records))
	rows := make([]domain.StatusRow, 0, len(migrations)+len(records))

	for _, record := range records {
		migration, hasMigration := migrationsByVersion[record.Version]
		seenVersions[record.Version] = struct{}{}

		status := record.Status
		name := record.Name

		if !hasMigration {
			status = domain.StatusOrphaned
		} else {
			name = migration.Name

			if record.Status == domain.StatusApplied && migration.Checksum != record.Checksum {
				status = domain.StatusChanged
			}
		}

		rows = append(rows, domain.StatusRow{
			Version:      record.Version,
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
			Version: migration.Version,
			Name:    migration.Name,
			Status:  domain.StatusPending,
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Version < rows[j].Version
	})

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
