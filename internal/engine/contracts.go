package engine

import (
	"context"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

type Source interface {
	All(ctx context.Context) ([]domain.Migration, error)
}

type Store interface {
	// History and optional table estimates share a single read-only snapshot.
	WithPreview(ctx context.Context, read func(History, TableLookup) error) error
	AllVersions(ctx context.Context) ([]domain.VersionRecord, error)
	StatusWithEvents(ctx context.Context) (History, []domain.VersionRecord, map[string]audit.Event, error)
	AuditHistory(context.Context, audit.HistoryQuery) (audit.HistoryPage, error)
	DBVersion(ctx context.Context) (string, error)
	// Prepare checks the locked session and binds writes to its target schema.
	Prepare(ctx context.Context) (Writer, error)
	// PrepareResume must not create missing metadata on an unrelated database.
	PrepareResume(ctx context.Context) (Writer, error)
}

type EventWriter interface {
	AppendEvent(context.Context, audit.Event) (audit.Event, error)
}

type Writer interface {
	EventWriter
	BatchCheckpoints(context.Context) (map[string]domain.Checkpoint, error)
	EnsureBatchTables(context.Context) error
	UnfinishedIndex(context.Context) (*audit.Event, error)
	ExecIndex(context.Context, domain.Migration, domain.Direction) error
	CheckIndex(context.Context, domain.Migration, domain.Direction) error
	VersionRecords(ctx context.Context) ([]domain.VersionRecord, error)
	WithTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	MarkFailed(
		ctx context.Context,
		migration domain.Migration,
		errorCode string,
		duration time.Duration,
	) error
}

type TxStore interface {
	EventWriter
	StartBatch(context.Context, domain.Migration, *domain.Checkpoint, domain.BatchOptions) error
	ExecBatch(context.Context, domain.Migration, *domain.Checkpoint, domain.BatchOptions) error
	SaveBatch(context.Context, domain.Checkpoint, string, domain.BatchOptions, audit.Metadata) error
	ExecMigration(context.Context, domain.Migration, domain.Direction, domain.MigrationTimeouts) error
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
