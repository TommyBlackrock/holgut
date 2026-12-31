package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// Reads may use the pool. Locked commands use a single *sql.Conn for all operations.
type database interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Store struct {
	db database
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

func (s *Store) EnsureVersionTable(ctx context.Context) error {
	const query = `
CREATE TABLE IF NOT EXISTS holgut_schema_migrations (
    version       varchar(14) PRIMARY KEY CHECK (version ~ '^[0-9]{14}$'),
    name          text NOT NULL,
    checksum      char(64) NOT NULL CHECK (length(checksum) = 64),
    status        text NOT NULL CHECK (status IN ('applied', 'failed', 'rolled_back')),
    applied_at    timestamptz NULL,
    updated_at    timestamptz NOT NULL,
    duration_ms   bigint NOT NULL DEFAULT 0,
    error_message text NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS holgut_schema_migrations_status_version_idx
    ON holgut_schema_migrations (status, version);
`

	if _, err := s.db.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("create version table: %w", err)
	}

	return nil
}

const appliedVersionsSQL = `
SELECT version, name, status, checksum, applied_at, updated_at, duration_ms, error_message
FROM %s
WHERE status = 'applied'
ORDER BY version;
`

func (s *Store) AppliedVersions(ctx context.Context) ([]domain.VersionRecord, error) {
	records, err := queryVersionRecords(ctx, s.db, fmt.Sprintf(appliedVersionsSQL, "holgut_schema_migrations"))
	if err != nil {
		return nil, fmt.Errorf("query applied versions: %w", err)
	}

	return records, nil
}

func (s *Store) AllVersions(ctx context.Context) ([]domain.VersionRecord, error) {
	const query = `
SELECT version, name, status, checksum, applied_at, updated_at, duration_ms, error_message
FROM holgut_schema_migrations
ORDER BY version;
`

	records, err := queryVersionRecords(ctx, s.db, query)
	if err != nil {
		return nil, fmt.Errorf("query all versions: %w", err)
	}

	return records, nil
}

func (s *Store) DBVersion(ctx context.Context) (string, error) {
	const query = `
SELECT COALESCE(MAX(version), '')
FROM holgut_schema_migrations
WHERE status = 'applied';
`

	var version string
	if err := s.db.QueryRowContext(ctx, query).Scan(&version); err != nil {
		return "", fmt.Errorf("query db version: %w", err)
	}

	return version, nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryVersionRecords(ctx context.Context, db queryer, query string) (records []domain.VersionRecord, err error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close version rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		record, err := scanVersionRecord(rows)
		if err != nil {
			return nil, err
		}

		records = append(records, record)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return records, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanVersionRecord(row rowScanner) (domain.VersionRecord, error) {
	var (
		record       domain.VersionRecord
		status       string
		appliedAt    sql.NullTime
		errorMessage sql.NullString
	)

	if err := row.Scan(
		&record.Version,
		&record.Name,
		&status,
		&record.Checksum,
		&appliedAt,
		&record.UpdatedAt,
		&record.DurationMS,
		&errorMessage,
	); err != nil {
		return domain.VersionRecord{}, err
	}

	record.Status = domain.Status(status)
	record.UpdatedAt = record.UpdatedAt.UTC()

	if appliedAt.Valid {
		appliedAtUTC := appliedAt.Time.UTC()
		record.AppliedAt = &appliedAtUTC
	}

	if errorMessage.Valid {
		record.ErrorMessage = errorMessage.String
	}

	return record, nil
}
