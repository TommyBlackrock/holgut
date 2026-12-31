package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/jackc/pgx/v5"
)

// ReadHistory uses the same schema in which EnsureVersionTable would create
// the table. An unqualified SELECT could fall through to a later search_path entry.
func (s *Store) ReadHistory(ctx context.Context) (history engine.History, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return history, fmt.Errorf("begin read-only snapshot: %w", withContextError(ctx, err))
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("end read-only snapshot: %w", rollbackErr))
		}
		if err != nil {
			err = withContextError(ctx, err)
		}
	}()

	const targetSQL = `
SELECT pg_catalog.current_database(), COALESCE(pg_catalog.current_schema(), ''),
       pg_catalog.array_to_json(pg_catalog.current_schemas(true))::text,
       COALESCE(h.relkind::text, ''), COALESCE(pg_catalog.row_security_active(h.oid), false),
       h.oid IS NULL AND EXISTS (
           SELECT 1 FROM pg_catalog.pg_class AS c
           WHERE c.relnamespace = n.oid AND c.relkind IN ('r','p','v','m','f','S')
       )
FROM (SELECT pg_catalog.current_schema() AS name) AS target
LEFT JOIN pg_catalog.pg_namespace AS n ON n.nspname = target.name
LEFT JOIN pg_catalog.pg_class AS h
    ON h.relnamespace = n.oid AND h.relname = 'holgut_schema_migrations'`
	var path, kind string
	var filtered bool
	err = tx.QueryRowContext(ctx, targetSQL).Scan(
		&history.Database, &history.Schema, &path, &kind, &filtered, &history.UntrackedSchema,
	)
	if err != nil {
		return history, fmt.Errorf("inspect migration target: %w", err)
	}
	if history.Schema == "" {
		return history, errors.New("no usable target schema in search_path")
	}
	if err := json.Unmarshal([]byte(path), &history.SearchPath); err != nil {
		return history, fmt.Errorf("decode effective search_path: %w", err)
	}
	if kind == "" {
		return history, nil
	}
	if kind != "r" && kind != "p" {
		return history, errors.New("holgut_schema_migrations is not a table")
	}
	if filtered {
		return history, errors.New("row-level security may hide migration history")
	}

	history.HasHistory = true
	table := pgx.Identifier{history.Schema, "holgut_schema_migrations"}.Sanitize()
	history.Applied, err = queryVersionRecords(ctx, tx, fmt.Sprintf(appliedVersionsSQL, table))
	if err != nil {
		return history, fmt.Errorf("read applied versions: %w", err)
	}
	return history, nil
}
