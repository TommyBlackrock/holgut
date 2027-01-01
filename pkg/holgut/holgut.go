package holgut

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/TommyBlackrock/holgut/internal/oteltrace"
	"github.com/TommyBlackrock/holgut/internal/source"
	"github.com/TommyBlackrock/holgut/internal/sqlsafety"
	"go.opentelemetry.io/otel/trace"
)

const (
	DefaultMigrationsDir       = "./migrations"
	DefaultAdvisoryLockTimeout = 30 * time.Second
)

var (
	ErrBatchPaused                = audit.ErrBatchPaused
	ErrBatchFailed                = audit.ErrBatchFailed
	ErrBatchCancelled             = audit.ErrBatchCancelled
	ErrBatchRunning               = audit.ErrBatchRunning
	ErrBatchUnavailable           = audit.ErrBatchUnavailable
	ErrBatchTarget                = audit.ErrBatchTarget
	ErrBatchConflict              = audit.ErrBatchConflict
	ErrNilDB                      = errors.New("nil database")
	ErrNilMigrator                = errors.New("nil migrator")
	ErrInvalidAdvisoryLockTimeout = errors.New("advisory lock timeout must not be negative")
	ErrInvalidMigrationTimeout    = domain.ErrInvalidMigrationTimeout
	// ErrAdvisoryLockTimeout also matches context.DeadlineExceeded when returned by a migration.
	ErrAdvisoryLockTimeout = postgres.ErrAdvisoryLockTimeout
	// ErrTransactionControl identifies SQL that would override Holgut's transaction.
	ErrTransactionControl = sqlsafety.ErrTransactionControl
	// ErrPreflight identifies a target unsuitable for Holgut's migration history.
	ErrPreflight = engine.ErrPreflight
	// ErrOutcomeUnknown requires checking history before retrying a lost commit.
	ErrOutcomeUnknown        = audit.ErrOutcomeUnknown
	ErrRequiresNoTransaction = sqlsafety.ErrRequiresNoTransaction
	ErrIndexInvalid          = audit.ErrIndexInvalid
	ErrIndexMismatch         = audit.ErrIndexMismatch
	ErrRecoveryRequired      = audit.ErrRecoveryRequired
	ErrNotApplied            = audit.ErrNotApplied
	// Plan and Up apply the same migration history checks.
	ErrDuplicateMigrationVersion = engine.ErrDuplicateMigrationVersion
	ErrChangedMigration          = engine.ErrChangedMigration
	ErrOrphanedMigration         = engine.ErrOrphanedMigration
	ErrOutOfOrderMigration       = engine.ErrOutOfOrderMigration
	ErrNoAppliedMigrations       = engine.ErrNoAppliedMigrations
)

type Options struct {
	// Batch controls only explicit Batch migrations. Zero values select defaults.
	Batch BatchOptions
	// ResumeRunID restricts Up or Down to reconciling one interrupted index step.
	// No migration SQL is executed in this mode.
	ResumeRunID string
	// Optional public labels for audit events. Logger receives structured events.
	Actor, Environment, GitSHA, TraceID string
	Logger                              *slog.Logger
	// Metrics enables opt-in, process-local Prometheus instrumentation.
	Metrics *Metrics
	// Webhook enables bounded notifications after mutating calls finish.
	Webhook *Webhook
	// Tracer enables optional spans. The caller owns its provider and shutdown.
	Tracer trace.Tracer
	// Optional exact names checked before reading or creating migration history.
	ExpectedDatabase string
	ExpectedSchema   string
	MigrationsDir    string
	AllowNonUTF8     bool
	AdvisoryLockID   int64
	// AdvisoryLockTimeout limits pool checkout and lock acquisition, not migration execution.
	// Zero uses DefaultAdvisoryLockTimeout.
	AdvisoryLockTimeout time.Duration
	// StatementTimeout and LockTimeout apply inside ordinary SQL and Go
	// transactions. Zero inherits the corresponding PostgreSQL setting.
	// Nonzero limits must be whole milliseconds from 1ms to 24h.
	StatementTimeout time.Duration
	LockTimeout      time.Duration
}

func (o Options) validateTimeouts() error {
	if o.AdvisoryLockTimeout < 0 {
		return ErrInvalidAdvisoryLockTimeout
	}
	if o.StatementTimeout != 0 {
		if err := domain.ValidateMigrationTimeout(o.StatementTimeout); err != nil {
			return fmt.Errorf("statement timeout: %w", err)
		}
	}
	if o.LockTimeout != 0 {
		if err := domain.ValidateMigrationTimeout(o.LockTimeout); err != nil {
			return fmt.Errorf("lock timeout: %w", err)
		}
	}
	return nil
}

type Migrator struct {
	engine *engine.Engine
	tracer trace.Tracer
	close  func() error
}

func Open(ctx context.Context, dsn string, opts Options) (*Migrator, error) {
	opts = opts.withDefaults()

	return openWithSource(ctx, dsn, opts, source.NewSQL(opts.MigrationsDir, opts.AllowNonUTF8))
}

func New(db *sql.DB, opts Options) (*Migrator, error) {
	opts = opts.withDefaults()

	return newWithSource(db, opts, source.NewSQL(opts.MigrationsDir, opts.AllowNonUTF8))
}

func OpenWithGoMigrations(
	ctx context.Context,
	dsn string,
	opts Options,
	migrations []GoMigration,
) (*Migrator, error) {
	return openWithSource(ctx, dsn, opts, source.NewGo(internalGoMigrations(migrations)))
}

func NewWithGoMigrations(db *sql.DB, opts Options, migrations []GoMigration) (*Migrator, error) {
	return newWithSource(db, opts, source.NewGo(internalGoMigrations(migrations)))
}

func openWithSource(
	ctx context.Context,
	dsn string,
	opts Options,
	migrationSource engine.Source,
) (*Migrator, error) {
	if err := opts.Batch.Validate(); err != nil {
		return nil, err
	}
	if err := opts.validateTimeouts(); err != nil {
		return nil, err
	}
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}

	migrator, err := newWithSource(db, opts, migrationSource)
	if err != nil {
		if closeErr := db.Close(); closeErr != nil {
			return nil, fmt.Errorf("create migrator: %w; additionally failed to close database: %w", err, closeErr)
		}

		return nil, fmt.Errorf("create migrator: %w", err)
	}

	migrator.close = db.Close

	return migrator, nil
}

func newWithSource(db *sql.DB, opts Options, migrationSource engine.Source) (*Migrator, error) {
	if err := opts.Batch.Validate(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, ErrNilDB
	}
	if err := opts.validateTimeouts(); err != nil {
		return nil, err
	}

	opts = opts.withDefaults()

	metadata, err := (audit.Metadata{
		Actor: opts.Actor, Environment: opts.Environment, GitSHA: opts.GitSHA, TraceID: opts.TraceID,
	}).Resolve()
	if err != nil {
		return nil, err
	}
	expected := postgres.Target{Database: opts.ExpectedDatabase, Schema: opts.ExpectedSchema}
	store := postgres.NewStore(db, expected)
	locker := postgres.NewLocker(db, opts.AdvisoryLockID, opts.AdvisoryLockTimeout, expected)

	e := engine.New(migrationSource, store, locker).
		WithAudit(metadata, opts.Logger).
		WithResumeRun(opts.ResumeRunID).
		WithBatch(opts.Batch).
		WithMigrationTimeouts(domain.MigrationTimeouts{Statement: opts.StatementTimeout, Lock: opts.LockTimeout})
	if opts.Metrics != nil {
		e = e.WithMetrics(&opts.Metrics.registry)
	}
	if opts.Webhook != nil && opts.Webhook.sender != nil {
		e = e.WithWebhook(opts.Webhook.sender)
	}
	if opts.Tracer != nil {
		e = e.WithTracer(oteltrace.Adapter{Tracer: opts.Tracer})
	}
	return &Migrator{engine: e, tracer: opts.Tracer}, nil
}

func internalGoMigrations(migrations []GoMigration) []domain.GoMigration {
	result := make([]domain.GoMigration, 0, len(migrations))

	for _, migration := range migrations {
		result = append(result, domain.GoMigration{
			Version: migration.Version,
			Name:    migration.Name,
			Up:      domain.MigrationFunc(migration.Up),
			Down:    domain.MigrationFunc(migration.Down),
		})
	}

	return result
}

// Resume continues only the selected version in its persisted direction.
func (m *Migrator) Resume(ctx context.Context, version string) (Report, error) {
	if m == nil || m.engine == nil {
		return Report{}, ErrNilMigrator
	}
	report, err := m.engine.Resume(ctx, version)
	return publicReport(report), err
}

// CancelBatch suspends a stopped batch without discarding its committed data.
func (m *Migrator) CancelBatch(ctx context.Context, version string) (Report, error) {
	if m == nil || m.engine == nil {
		return Report{}, ErrNilMigrator
	}
	report, err := m.engine.CancelBatch(ctx, version)
	return publicReport(report), err
}

func (m *Migrator) Up(ctx context.Context) (Report, error) {
	if m == nil || m.engine == nil {
		return Report{}, ErrNilMigrator
	}

	report, err := m.engine.Up(ctx)
	if err != nil {
		return publicReport(report), err
	}

	return publicReport(report), nil
}

func (m *Migrator) Down(ctx context.Context) (Report, error) {
	if m == nil || m.engine == nil {
		return Report{}, ErrNilMigrator
	}

	report, err := m.engine.Down(ctx)
	if err != nil {
		return publicReport(report), err
	}

	return publicReport(report), nil
}

func (m *Migrator) Redo(ctx context.Context) (Report, error) {
	if m == nil || m.engine == nil {
		return Report{}, ErrNilMigrator
	}

	report, err := m.engine.Redo(ctx)
	if err != nil {
		return publicReport(report), err
	}

	return publicReport(report), nil
}

func (m *Migrator) Status(ctx context.Context) (_ []StatusRow, err error) {
	if m == nil || m.engine == nil {
		return nil, ErrNilMigrator
	}

	ctx, finish := m.startReadTrace(ctx, "status")
	defer func() { finish(err) }()
	rows, err := m.engine.Status(ctx)
	if err != nil {
		return nil, err
	}

	return publicStatusRows(rows), nil
}

// StatusVerbose reads current state and the most recent attempt per version
// in one snapshot. Old installations may have no audit events yet.
func (m *Migrator) StatusVerbose(ctx context.Context) (_ []StatusRow, err error) {
	if m == nil || m.engine == nil {
		return nil, ErrNilMigrator
	}
	ctx, finish := m.startReadTrace(ctx, "status")
	defer func() { finish(err) }()
	rows, err := m.engine.StatusVerbose(ctx)
	if err != nil {
		return nil, err
	}
	return publicStatusRows(rows), nil
}

func (m *Migrator) DBVersion(ctx context.Context) (_ string, err error) {
	if m == nil || m.engine == nil {
		return "", ErrNilMigrator
	}

	ctx, finish := m.startReadTrace(ctx, "dbversion")
	defer func() { finish(err) }()
	return m.engine.DBVersion(ctx)
}

func (m *Migrator) Close() error {
	if m == nil {
		return ErrNilMigrator
	}

	if m.close == nil {
		return nil
	}

	return m.close()
}

func (opts Options) withDefaults() Options {
	if opts.AdvisoryLockTimeout == 0 {
		opts.AdvisoryLockTimeout = DefaultAdvisoryLockTimeout
	}
	if opts.MigrationsDir == "" {
		opts.MigrationsDir = DefaultMigrationsDir
	}

	return opts
}
