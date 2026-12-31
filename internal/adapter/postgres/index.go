package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL renders its own identifier quoting on both sides. Comparing
// the full definition also rejects predicates, expressions, INCLUDE, custom
// opclasses, non-default ordering and other unsupported index properties.
const inspectIndexSQL = `
SELECT pg_catalog.current_schema() IS NOT DISTINCT FROM n.nspname
       AND t.relkind = 'r' AND t.relpersistence <> 't'
       AND ($6 OR pg_catalog.pg_table_is_visible(t.oid)),
       c.oid IS NOT NULL,
       COALESCE(i.indisvalid AND i.indisready AND i.indislive, false),
       COALESCE(i.indrelid = t.oid AND c.relkind = 'i'
           AND ($6 OR pg_catalog.pg_table_is_visible(c.oid))
           AND pg_catalog.pg_get_indexdef(i.indexrelid) =
               pg_catalog.format('CREATE %sINDEX %I ON %I.%I USING btree (%s)',
                  CASE WHEN $4::boolean THEN 'UNIQUE ' ELSE '' END, $3::text, n.nspname, t.relname,
                  (SELECT pg_catalog.string_agg(pg_catalog.quote_ident(col), ', ' ORDER BY pos)
                   FROM pg_catalog.json_array_elements_text($5::json) WITH ORDINALITY AS cols(col,pos))), false)
FROM pg_catalog.pg_namespace n
JOIN pg_catalog.pg_class t ON t.relnamespace=n.oid AND t.relname=$2::text
LEFT JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid AND c.relname=$3::text
LEFT JOIN pg_catalog.pg_index i ON i.indexrelid=c.oid
WHERE n.nspname=$1`

func (w *writer) indexPresent(ctx context.Context, idx *domain.Index) (bool, error) {
	if idx == nil || idx.Schema != "" && idx.Schema != w.target.Schema {
		return false, audit.ErrIndexMismatch
	}
	columns, err := json.Marshal(idx.Columns)
	if err != nil {
		return false, err
	}
	var target, exists, valid, matches bool
	err = w.db.QueryRowContext(ctx, inspectIndexSQL, w.target.Schema, idx.Table, idx.Name,
		idx.Unique, string(columns), idx.Schema != "").Scan(&target, &exists, &valid, &matches)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, audit.ErrIndexMismatch
	case err != nil:
		return false, fmt.Errorf("inspect concurrent index: %w", err)
	case !target || exists && !matches:
		return false, audit.ErrIndexMismatch
	case exists && !valid:
		return false, audit.ErrIndexInvalid
	}
	return exists, nil
}

func (w *writer) CheckIndex(ctx context.Context, m domain.Migration, direction domain.Direction) error {
	exists, err := w.indexPresent(ctx, m.ConcurrentIndex)
	if err != nil {
		return err
	}
	if exists != (direction == domain.DirectionUp) {
		return audit.ErrNotApplied
	}
	return nil
}

// ExecIndex uses the advisory lock owner, never a transaction or pool checkout.
func (w *writer) ExecIndex(ctx context.Context, m domain.Migration, direction domain.Direction) error {
	sqlText, err := migrationSQL(m, direction)
	if err != nil {
		return err
	}
	exists, err := w.indexPresent(ctx, m.ConcurrentIndex)
	if err != nil {
		return err
	}
	if direction == domain.DirectionDown && !exists ||
		direction == domain.DirectionUp && exists && !m.ConcurrentIndex.IfNotExists {
		return audit.ErrIndexMismatch
	}
	if _, err := w.db.ExecContext(ctx, sqlText); err != nil {
		// A rejected concurrent build can still leave an INVALID index.
		// An interrupted connection is not proof of rejection.
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		present, checkErr := w.indexPresent(check, m.ConcurrentIndex)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Severity != "ERROR" ||
			(checkErr != nil && !errors.Is(checkErr, audit.ErrIndexInvalid)) ||
			(checkErr == nil && present != exists) {
			return errors.Join(audit.ErrOutcomeUnknown, err, checkErr)
		}
		return errors.Join(err, checkErr)
	}
	if err := w.CheckIndex(ctx, m, direction); err != nil {
		return errors.Join(audit.ErrOutcomeUnknown, err)
	}
	return nil
}
