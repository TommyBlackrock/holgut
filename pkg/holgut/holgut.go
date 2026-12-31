package holgut

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/TommyBlackrock/holgut/internal/source"
	"github.com/TommyBlackrock/holgut/internal/sqlsafety"
)

const (
	DefaultMigrationsDir       = "./migrations"
	DefaultAdvisoryLockTimeout = 30 * time.Second
)

var (
	ErrNilDB                      = errors.New("nil database")
	ErrNilMigrator                = errors.New("nil migrator")
	ErrInvalidAdvisoryLockTimeout = errors.New("advisory lock timeout must not be negative")
	// ErrAdvisoryLockTimeout also matches context.DeadlineExceeded when returned by a migration.
	ErrAdvisoryLockTimeout = postgres.ErrAdvisoryLockTimeout
	// ErrTransactionControl identifies SQL that would override Holgut's transaction.
	ErrTransactionControl = sqlsafety.ErrTransactionControl
	// ErrPreflight identifies a target unsuitable for Holgut's migration history.
	ErrPreflight = engine.ErrPreflight
	// Plan and Up apply the same migration history checks.
	ErrChangedMigration    = engine.ErrChangedMigration
	ErrOrphanedMigration   = engine.ErrOrphanedMigration
	ErrOutOfOrderMigration = engine.ErrOutOfOrderMigration
)

type Options struct {
	// Optional exact names checked before reading or creating migration history.
	ExpectedDatabase string
	ExpectedSchema   string
	MigrationsDir    string
	AllowNonUTF8     bool
	AdvisoryLockID   int64
	// AdvisoryLockTimeout limits pool checkout and lock acquisition, not migration execution.
	// Zero uses DefaultAdvisoryLockTimeout.
	AdvisoryLockTimeout time.Duration
}

type Migrator struct {
	engine *engine.Engine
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
	if opts.AdvisoryLockTimeout < 0 {
		return nil, ErrInvalidAdvisoryLockTimeout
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
	if db == nil {
		return nil, ErrNilDB
	}
	if opts.AdvisoryLockTimeout < 0 {
		return nil, ErrInvalidAdvisoryLockTimeout
	}

	opts = opts.withDefaults()

	expected := postgres.Target{Database: opts.ExpectedDatabase, Schema: opts.ExpectedSchema}
	store := postgres.NewStore(db, expected)
	locker := postgres.NewLocker(db, opts.AdvisoryLockID, opts.AdvisoryLockTimeout, expected)

	return &Migrator{
		engine: engine.New(migrationSource, store, locker),
	}, nil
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

func (m *Migrator) Status(ctx context.Context) ([]StatusRow, error) {
	if m == nil || m.engine == nil {
		return nil, ErrNilMigrator
	}

	rows, err := m.engine.Status(ctx)
	if err != nil {
		return nil, err
	}

	return publicStatusRows(rows), nil
}

func (m *Migrator) DBVersion(ctx context.Context) (string, error) {
	if m == nil || m.engine == nil {
		return "", ErrNilMigrator
	}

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
