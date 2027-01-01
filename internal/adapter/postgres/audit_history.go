package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

const auditTargetSQL = `
SELECT pg_catalog.current_database(), COALESCE(pg_catalog.current_schema(), ''),
       e.oid IS NOT NULL,
       COALESCE(e.relkind = 'r' AND e.relpersistence = 'p'
           AND NOT pg_catalog.row_security_active(e.oid), false),
       EXISTS (SELECT FROM pg_catalog.pg_attribute
               WHERE attrelid = e.oid AND attname = 'no_transaction' AND NOT attisdropped)
FROM (SELECT pg_catalog.current_schema() AS name) target
LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = target.name
LEFT JOIN pg_catalog.pg_class e
    ON e.relnamespace = n.oid AND e.relname = 'holgut_migration_events'`

func (s *Store) AuditHistory(ctx context.Context, q audit.HistoryQuery) (audit.HistoryPage, error) {
	page := audit.HistoryPage{SchemaVersion: 1, Events: []audit.Event{}}
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		var database, schema string
		var valid, hasMode bool
		if err := tx.QueryRowContext(ctx, auditTargetSQL).Scan(&database, &schema, &page.JournalExists, &valid, &hasMode); err != nil {
			return fmt.Errorf("inspect audit journal: %w", err)
		}
		if schema == "" {
			return fmt.Errorf("%w: no usable schema in search_path", engine.ErrPreflight)
		}
		if err := s.expected.checkNames(database, schema); err != nil {
			return err
		}
		if !page.JournalExists {
			return nil
		}
		if !valid {
			return fmt.Errorf("%w: cannot reliably read migration events", engine.ErrPreflight)
		}
		return readAuditPage(ctx, tx, eventsTable(schema), hasMode, q, &page)
	})
	if err != nil {
		return audit.HistoryPage{}, err
	}
	return page, nil
}

func readAuditPage(ctx context.Context, tx *sql.Tx, table string, hasMode bool, q audit.HistoryQuery, page *audit.HistoryPage) (err error) {
	mode := "false"
	if hasMode {
		mode = "no_transaction"
	}
	var where []string
	var args []any
	add := func(predicate string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(predicate, len(args)))
	}
	if q.RunID != "" {
		add("run_id = $%d", q.RunID)
	}
	if q.Version != "" {
		add("migration_version = $%d", q.Version)
	}
	if q.BeforeEventID > 0 {
		add("event_id < $%d", q.BeforeEventID)
	}
	query := fmt.Sprintf("SELECT event_id, occurred_at, %s, %s FROM %s", eventColumns, mode, table)
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := q.Limit
	if limit == 0 {
		limit = audit.DefaultHistoryLimit
	}
	args = append(args, limit+1)
	query += fmt.Sprintf(" ORDER BY event_id DESC LIMIT $%d", len(args))
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read audit page: %w", err)
	}
	defer func() {
		err = errors.Join(err, rows.Close())
	}()
	for rows.Next() {
		if len(page.Events) == limit {
			page.NextBeforeEventID = page.Events[limit-1].EventID
			break
		}
		event, err := scanAuditEvent(rows)
		if err != nil {
			return fmt.Errorf("scan audit event: %w", err)
		}
		page.Events = append(page.Events, event)
	}
	return rows.Err()
}
