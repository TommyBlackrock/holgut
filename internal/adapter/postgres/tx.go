package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	_ engine.Store   = (*Store)(nil)
	_ engine.Writer  = (*writer)(nil)
	_ engine.TxStore = (*txStore)(nil)
)

type txStore struct {
	target engine.History
	tx     *sql.Tx
	table  string
	events string
}

func (s *writer) WithTx(ctx context.Context, fn func(context.Context, engine.TxStore) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	committed := false
	defer func() {
		if committed {
			return
		}

		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, audit.ErrOutcomeUnknown, fmt.Errorf("rollback transaction: %w", rollbackErr))
		}
	}()

	if err := fn(ctx, &txStore{tx: tx, table: s.table, events: s.events, target: s.target}); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		var server *pgconn.PgError
		rejected := errors.Is(err, pgx.ErrTxCommitRollback) || (errors.As(err, &server) && server.Severity == "ERROR")
		if !rejected {
			err = errors.Join(audit.ErrOutcomeUnknown, err)
		}
		return fmt.Errorf("commit transaction: %w", err)
	}

	committed = true

	return nil
}

func (s *txStore) MarkApplied(ctx context.Context, migration domain.Migration, duration time.Duration) error {
	const query = `
INSERT INTO %s (
    version, name, checksum, status, applied_at, updated_at, duration_ms, error_message
) VALUES (
    $1, $2, $3, $4, $5, $5, $6, ''
)
ON CONFLICT (version) DO UPDATE SET
    name = EXCLUDED.name,
    checksum = EXCLUDED.checksum,
    status = EXCLUDED.status,
    applied_at = EXCLUDED.applied_at,
    updated_at = EXCLUDED.updated_at,
    duration_ms = EXCLUDED.duration_ms,
    error_message = '';
`

	now := time.Now().UTC()

	if _, err := s.tx.ExecContext(
		ctx,
		fmt.Sprintf(query, s.table),
		migration.Version,
		migration.Name,
		migration.Checksum,
		string(domain.StatusApplied),
		now,
		duration.Milliseconds(),
	); err != nil {
		return fmt.Errorf("mark migration applied: %w", err)
	}

	return nil
}

func (s *txStore) MarkRolledBack(ctx context.Context, migration domain.Migration, duration time.Duration) error {
	const query = `
INSERT INTO %s (
    version, name, checksum, status, applied_at, updated_at, duration_ms, error_message
) VALUES (
    $1, $2, $3, $4, NULL, $5, $6, ''
)
ON CONFLICT (version) DO UPDATE SET
    name = EXCLUDED.name,
    checksum = EXCLUDED.checksum,
    status = EXCLUDED.status,
    applied_at = NULL,
    updated_at = EXCLUDED.updated_at,
    duration_ms = EXCLUDED.duration_ms,
    error_message = '';
`

	now := time.Now().UTC()

	if _, err := s.tx.ExecContext(
		ctx,
		fmt.Sprintf(query, s.table),
		migration.Version,
		migration.Name,
		migration.Checksum,
		string(domain.StatusRolledBack),
		now,
		duration.Milliseconds(),
	); err != nil {
		return fmt.Errorf("mark migration rolled back: %w", err)
	}

	return nil
}

func (s *writer) MarkFailed(
	ctx context.Context,
	migration domain.Migration,
	errorCode string,
	duration time.Duration,
) error {
	// A failed Down or a lost commit acknowledgement must not erase an applied version.
	const query = `
INSERT INTO %s AS history (
    version, name, checksum, status, applied_at, updated_at, duration_ms, error_message
) VALUES (
    $1, $2, $3, $4, NULL, $5, $6, $7
)
ON CONFLICT (version) DO UPDATE SET
    name = EXCLUDED.name,
    checksum = EXCLUDED.checksum,
    status = EXCLUDED.status,
    updated_at = EXCLUDED.updated_at,
    duration_ms = EXCLUDED.duration_ms,
    error_message = EXCLUDED.error_message
WHERE history.status <> 'applied';
`

	if _, err := s.db.ExecContext(
		ctx,
		fmt.Sprintf(query, s.table),
		migration.Version,
		migration.Name,
		migration.Checksum,
		string(domain.StatusFailed),
		time.Now().UTC(),
		duration.Milliseconds(),
		audit.SafeStoredCode(errorCode),
	); err != nil {
		return fmt.Errorf("mark migration failed: %w", err)
	}

	return nil
}
