package holgut

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/TommyBlackrock/holgut/internal/source"
)

const DefaultMigrationsDir = "./migrations"

var (
	ErrNilDB       = errors.New("nil database")
	ErrNilMigrator = errors.New("nil migrator")
)

type Options struct {
	MigrationsDir  string
	AllowNonUTF8   bool
	AdvisoryLockID int64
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

	opts = opts.withDefaults()

	store := postgres.NewStore(db)
	locker := postgres.NewLocker(db)
	if opts.AdvisoryLockID != 0 {
		locker = postgres.NewLockerWithKey(db, opts.AdvisoryLockID)
	}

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
	if opts.MigrationsDir == "" {
		opts.MigrationsDir = DefaultMigrationsDir
	}

	return opts
}
