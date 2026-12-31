package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// set_config(..., true) is transaction-local. Leave omitted limits alone:
// setting a zero timeout would disable an existing role or session policy.
func (s *txStore) setLocalTimeouts(ctx context.Context, statement, lock time.Duration) error {
	if statement == 0 && lock == 0 {
		return nil
	}
	const query = `SELECT
		CASE WHEN $1::text IS NOT NULL THEN pg_catalog.set_config('statement_timeout', $1, true) END,
		CASE WHEN $2::text IS NOT NULL THEN pg_catalog.set_config('lock_timeout', $2, true) END`
	milliseconds := func(d time.Duration) any {
		if d == 0 {
			return nil
		}
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if _, err := s.tx.ExecContext(ctx, query, milliseconds(statement), milliseconds(lock)); err != nil {
		return fmt.Errorf("set local PostgreSQL timeouts: %w", err)
	}
	return nil
}

func (s *txStore) ExecMigration(
	ctx context.Context,
	migration domain.Migration,
	direction domain.Direction,
	timeouts domain.MigrationTimeouts,
) error {
	if err := s.setLocalTimeouts(ctx, timeouts.Statement, timeouts.Lock); err != nil {
		return err
	}
	switch migration.Type {
	case domain.MigrationTypeSQL:
		return s.execSQLMigration(ctx, migration, direction)
	case domain.MigrationTypeGo:
		return s.execGoMigration(ctx, migration, direction)
	default:
		return fmt.Errorf("unsupported migration type %q", migration.Type)
	}
}

func (s *txStore) execSQLMigration(
	ctx context.Context,
	migration domain.Migration,
	direction domain.Direction,
) error {
	sqlText, err := migrationSQL(migration, direction)
	if err != nil {
		return err
	}

	if _, err := s.tx.ExecContext(ctx, sqlText); err != nil {
		return fmt.Errorf("execute SQL migration %s %s: %w", migration.Version, direction, err)
	}

	return nil
}

func (s *txStore) execGoMigration(
	ctx context.Context,
	migration domain.Migration,
	direction domain.Direction,
) error {
	fn, err := migrationFunc(migration, direction)
	if err != nil {
		return err
	}

	if err := fn(ctx, s.tx); err != nil {
		return fmt.Errorf("execute Go migration %s %s: %w", migration.Version, direction, err)
	}

	return nil
}

func migrationSQL(migration domain.Migration, direction domain.Direction) (string, error) {
	switch direction {
	case domain.DirectionUp:
		if strings.TrimSpace(migration.UpSQL) == "" {
			return "", fmt.Errorf("migration %s has empty up SQL", migration.Version)
		}

		return migration.UpSQL, nil
	case domain.DirectionDown:
		if strings.TrimSpace(migration.DownSQL) == "" {
			return "", fmt.Errorf("migration %s has empty down SQL", migration.Version)
		}

		return migration.DownSQL, nil
	default:
		return "", fmt.Errorf("unsupported migration direction %q", direction)
	}
}

func migrationFunc(migration domain.Migration, direction domain.Direction) (domain.MigrationFunc, error) {
	switch direction {
	case domain.DirectionUp:
		if migration.UpFunc == nil {
			return nil, fmt.Errorf("migration %s has nil up function", migration.Version)
		}

		return migration.UpFunc, nil
	case domain.DirectionDown:
		if migration.DownFunc == nil {
			return nil, fmt.Errorf("migration %s has nil down function", migration.Version)
		}

		return migration.DownFunc, nil
	default:
		return nil, fmt.Errorf("unsupported migration direction %q", direction)
	}
}
