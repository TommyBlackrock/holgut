package engine

import (
	"context"
	"time"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

type Source interface {
	All(ctx context.Context) ([]domain.Migration, error)
}

type Store interface {
	// ReadHistory must not bootstrap the history table or acquire migration locks.
	ReadHistory(ctx context.Context) (History, error)
	AllVersions(ctx context.Context) ([]domain.VersionRecord, error)
	DBVersion(ctx context.Context) (string, error)
	// Prepare checks the locked session and binds writes to its target schema.
	Prepare(ctx context.Context) (Writer, error)
}

type Writer interface {
	AppliedVersions(ctx context.Context) ([]domain.VersionRecord, error)
	WithTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	MarkFailed(
		ctx context.Context,
		migration domain.Migration,
		cause error,
		duration time.Duration,
	) error
}

type TxStore interface {
	ExecMigration(context.Context, domain.Migration, domain.Direction) error
	MarkApplied(context.Context, domain.Migration, time.Duration) error
	MarkRolledBack(context.Context, domain.Migration, time.Duration) error
}

type Locker interface {
	// Acquire returns a store bound to the lock-owning session until release.
	Acquire(ctx context.Context) (
		store Store,
		release func(context.Context) error,
		err error,
	)
}
