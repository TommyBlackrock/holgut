package engine

import (
	"context"
	"fmt"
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
					"migration %s failed: %w; additionally failed to mark migration failed: %v",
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
				"rollback migration %s failed: %w; additionally failed to mark migration failed: %v",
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
				"redo down migration %s failed: %w; additionally failed to mark migration failed: %v",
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
				"redo up migration %s failed: %w; additionally failed to mark migration failed: %v",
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

func releaseLock(release func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
	defer cancel()

	if err := release(ctx); err != nil {
		return fmt.Errorf("release migration lock: %w", err)
	}

	return nil
}
