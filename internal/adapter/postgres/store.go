package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

// Reads may use the pool. Locked commands use a single *sql.Conn for all operations.
type database interface {
	targetReader
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type Store struct {
	db       database
	expected Target
}

func NewStore(db *sql.DB, expected Target) *Store {
	return &Store{db: db, expected: expected}
}

type writer struct {
	db     database
	table  string
	events string
	target engine.History
}

// Prepare runs on the advisory lock owner. Never cache the resolved table on the pool.
func (s *Store) Prepare(ctx context.Context) (engine.Writer, error) {
	return s.prepare(ctx, false)
}

func (s *Store) PrepareResume(ctx context.Context) (engine.Writer, error) {
	return s.prepare(ctx, true)
}

func (s *Store) prepare(ctx context.Context, resume bool) (engine.Writer, error) {
	target, err := s.expected.inspect(ctx, s.db)
	if err != nil {
		return nil, err
	}
	if resume && (!target.HasHistory || !target.HasEvents || !target.HasEventMode && !target.HasBatches) {
		return nil, audit.ErrRecoveryRequired
	}
	if target.BatchUnavailable || target.HasBatches && (!target.HasHistory || !target.HasEvents) {
		return nil, audit.ErrBatchUnavailable
	}
	if err := target.CheckWrite(); err != nil {
		return nil, err
	}
	w := &writer{db: s.db, table: historyTable(target.Schema), events: eventsTable(target.Schema), target: target}
	var ddl string
	if !target.HasHistory {
		ddl = fmt.Sprintf(createHistorySQL, w.table)
	}
	if !target.HasEvents {
		ddl += fmt.Sprintf(createEventsSQL, w.events) + protectAuditDDL(target.Schema, "holgut_migration_events")
		w.target.HasEventMode = true
	}
	if ddl != "" {
		if _, err := s.db.ExecContext(ctx, ddl); err != nil {
			return nil, fmt.Errorf("create migration tables: %w", err)
		}
	}
	return w, nil
}

const createHistorySQL = `
CREATE TABLE %[1]s (
    version       varchar(14) PRIMARY KEY CHECK (version ~ '^[0-9]{14}$'),
    name          text NOT NULL,
    checksum      char(64) NOT NULL CHECK (length(checksum) = 64),
    status        text NOT NULL CHECK (status IN ('applied', 'failed', 'rolled_back')),
    applied_at    timestamptz NULL,
    updated_at    timestamptz NOT NULL,
    duration_ms   bigint NOT NULL DEFAULT 0,
    error_message text NOT NULL DEFAULT ''
);

CREATE INDEX holgut_schema_migrations_status_version_idx
    ON %[1]s (status, version);
`

const versionsSQL = `
SELECT version, name, status, checksum, applied_at, updated_at, duration_ms, error_message
FROM %s
ORDER BY version;
`

func (s *writer) VersionRecords(ctx context.Context) ([]domain.VersionRecord, error) {
	records, err := queryVersionRecords(ctx, s.db, fmt.Sprintf(versionsSQL, s.table))
	if err != nil {
		return nil, fmt.Errorf("query migration versions: %w", err)
	}

	return records, nil
}

func (s *Store) AllVersions(ctx context.Context) ([]domain.VersionRecord, error) {
	_, records, _, err := s.status(ctx, false)
	return records, err
}

func (s *Store) status(ctx context.Context, verbose bool) (history engine.History, records []domain.VersionRecord, events map[string]audit.Event, err error) {
	history, err = s.readSnapshot(ctx, func(tx *sql.Tx, target *engine.History) error {
		if !target.HasHistory {
			return nil
		}
		var readErr error
		records, readErr = queryVersionRecords(ctx, tx, fmt.Sprintf(versionsSQL, historyTable(target.Schema)))
		if readErr != nil {
			return readErr
		}
		progress, readErr := loadBatches(ctx, tx, *target)
		if readErr != nil {
			return readErr
		}
		for i := range records {
			if p, ok := progress[records[i].Version]; ok {
				records[i].Batch = &p.BatchProgress
				delete(progress, p.Version)
			}
		}
		for _, p := range progress {
			records = append(records, domain.VersionRecord{Batch: &p.BatchProgress, Name: p.Name, Version: p.Version,
				Checksum: p.Checksum, Status: domain.StatusPending, UpdatedAt: p.UpdatedAt})
		}
		if verbose && readErr == nil {
			events, readErr = latestEvents(ctx, tx, target)
		}
		return readErr
	})
	return history, records, events, err
}

func (s *Store) DBVersion(ctx context.Context) (version string, err error) {
	const query = `
SELECT COALESCE(MAX(version), '')
FROM %s
WHERE status = 'applied';
`
	_, err = s.readSnapshot(ctx, func(tx *sql.Tx, target *engine.History) error {
		if !target.HasHistory {
			return nil
		}
		return tx.QueryRowContext(ctx, fmt.Sprintf(query, historyTable(target.Schema))).Scan(&version)
	})
	return version, err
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
