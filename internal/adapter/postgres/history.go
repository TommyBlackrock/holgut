package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/jackc/pgx/v5"
)

func historyTable(schema string) string {
	return pgx.Identifier{schema, "holgut_schema_migrations"}.Sanitize()
}

func eventsTable(schema string) string {
	return pgx.Identifier{schema, "holgut_migration_events"}.Sanitize()
}

func (s *Store) WithPreview(ctx context.Context, read func(engine.History, engine.TableLookup) error) error {
	_, err := s.readSnapshot(ctx, func(tx *sql.Tx, h *engine.History) error {
		if h.HasHistory {
			if err := readPlanHistory(ctx, tx, h); err != nil {
				return err
			}
		}
		return read(*h, func(refs []domain.TableRef) (map[domain.TableRef]domain.TableStats, error) {
			return readTableStats(ctx, tx, refs)
		})
	})
	return err
}

func readPlanHistory(ctx context.Context, tx *sql.Tx, h *engine.History) error {
	var err error
	h.Checkpoints, err = loadBatches(ctx, tx, *h)
	if err != nil {
		return err
	}
	h.Records, err = queryVersionRecords(ctx, tx, fmt.Sprintf(versionsSQL, historyTable(h.Schema)))
	if err == nil && h.HasEventMode && h.ValidEvents && h.CanReadEvents {
		var unfinished *audit.Event
		unfinished, err = unfinishedIndex(ctx, tx, eventsTable(h.Schema))
		if unfinished != nil {
			return audit.ErrRecoveryRequired
		}
	}
	return err
}

// Read the target and its records on one connection, even when using a pool.
func (s *Store) readSnapshot(ctx context.Context, read func(*sql.Tx, *engine.History) error) (history engine.History, err error) {
	err = s.readOnly(ctx, func(tx *sql.Tx) error {
		var err error
		history, err = s.expected.inspect(ctx, tx)
		if err != nil {
			return err
		}
		if history.HasBatches && !history.HasHistory {
			return audit.ErrBatchUnavailable
		}
		if err := read(tx, &history); err != nil {
			return fmt.Errorf("read history in schema %q: %w", history.Schema, err)
		}
		return nil
	})
	return history, err
}

func (s *Store) readOnly(ctx context.Context, read func(*sql.Tx) error) (err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin read-only snapshot: %w", withContextError(ctx, err))
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("end read-only snapshot: %w", rollbackErr))
		}
		if err != nil {
			err = withContextError(ctx, err)
		}
	}()

	return read(tx)
}

// Check the session default, not transaction_read_only: the inspection itself
// always runs read-only. A standby is read-only even with a writable default.
const targetSQL = `
SELECT pg_catalog.current_database(), COALESCE(pg_catalog.current_schema(), ''),
       pg_catalog.array_to_json(pg_catalog.current_schemas(true))::text,
       current_user, pg_catalog.current_setting('default_transaction_read_only')::boolean
                     OR pg_catalog.pg_is_in_recovery(),
       COALESCE(pg_catalog.has_schema_privilege(n.oid, 'CREATE'), false),
       batches.present,batches.readable,batches.writable,
       COALESCE(pg_catalog.host(pg_catalog.inet_server_addr()), 'local'),
       events.oid IS NOT NULL,
       EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid = events.oid
               AND attname = 'no_transaction' AND NOT attisdropped),
       COALESCE(pg_catalog.pg_has_role(events.relowner, 'USAGE'),false),
       COALESCE(events.relkind = 'r' AND events.relpersistence = 'p'
                AND NOT pg_catalog.row_security_active(events.oid), false),
       COALESCE(pg_catalog.has_table_privilege(events.oid, 'SELECT'), false),
       COALESCE(pg_catalog.has_table_privilege(events.oid, 'INSERT'), false),
       COALESCE(h.relkind::text, ''), COALESCE(pg_catalog.row_security_active(h.oid), false),
       COALESCE(h.relpersistence = 'p', false),
       attrs.can_insert, attrs.can_update, attrs.invalid_column,
       EXISTS (
           SELECT 1 FROM pg_catalog.pg_index i
           JOIN pg_catalog.pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
           WHERE i.indrelid = h.oid AND i.indisunique AND i.indisvalid AND i.indimmediate
             AND i.indpred IS NULL AND i.indnkeyatts = 1 AND a.attname = 'version'
       ),
       h.oid IS NULL AND EXISTS (
           SELECT 1 FROM pg_catalog.pg_class AS c
           WHERE c.relnamespace = n.oid AND c.relkind IN ('r','p','v','m','f','S')
       )
FROM (SELECT pg_catalog.current_schema() AS name) AS target
LEFT JOIN pg_catalog.pg_namespace AS n ON n.nspname = target.name
LEFT JOIN LATERAL (
    SELECT count(*) > 0 AS present,
           count(*) = 2 AND bool_and(c.relkind='r' AND c.relpersistence='p'
              AND NOT pg_catalog.row_security_active(c.oid)
              AND pg_catalog.has_table_privilege(c.oid,'SELECT')) AS readable,
           count(*) = 2 AND bool_and(pg_catalog.has_table_privilege(c.oid,'INSERT')
              AND (c.relname='holgut_batch_events' OR pg_catalog.has_table_privilege(c.oid,'UPDATE'))) AS writable
    FROM pg_catalog.pg_class c WHERE c.relnamespace=n.oid
      AND c.relname IN ('holgut_batch_progress','holgut_batch_events')
) batches ON true
LEFT JOIN pg_catalog.pg_class AS events
    ON events.relnamespace = n.oid AND events.relname = 'holgut_migration_events'
LEFT JOIN pg_catalog.pg_class AS h
    ON h.relnamespace = n.oid AND h.relname = 'holgut_schema_migrations'
LEFT JOIN LATERAL (
    SELECT COALESCE(pg_catalog.bool_and(pg_catalog.has_column_privilege(h.oid, a.attnum, 'INSERT'))
               FILTER (WHERE expected.col IS NOT NULL), false) AS can_insert,
           COALESCE(pg_catalog.bool_and(pg_catalog.has_column_privilege(h.oid, a.attnum, 'UPDATE'))
               FILTER (WHERE expected.col <> 'version'), false) AS can_update,
           COALESCE(pg_catalog.min(COALESCE(expected.col, a.attname::text)) FILTER (WHERE
               CASE WHEN expected.col IS NULL THEN
                   a.attnotnull AND NOT a.atthasdef AND a.attidentity = '' AND a.attgenerated = ''
               ELSE a.attnum IS NULL OR pg_catalog.format_type(a.atttypid, a.atttypmod) <> expected.typ
                   OR a.attnotnull <> expected.required OR a.attgenerated <> '' OR a.attidentity <> ''
               END), '') AS invalid_column
    FROM (VALUES ('version','character varying(14)',true), ('name','text',true),
                 ('checksum','character(64)',true), ('status','text',true),
                 ('applied_at','timestamp with time zone',false), ('updated_at','timestamp with time zone',true),
                 ('duration_ms','bigint',true), ('error_message','text',true)) AS expected(col, typ, required)
    FULL JOIN (
        SELECT * FROM pg_catalog.pg_attribute
        WHERE attrelid = h.oid AND attnum > 0 AND NOT attisdropped
    ) a ON a.attname::text = expected.col
) attrs ON true`

type targetReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Target asserts the resolved names without changing the session search path.
type Target struct {
	Database, Schema string
}

func (expected Target) checkNames(database, schema string) error {
	if expected.Database != "" && database != expected.Database {
		return &engine.TargetError{Kind: "database", Expected: expected.Database, Actual: database}
	}
	if expected.Schema != "" && schema != expected.Schema {
		return &engine.TargetError{Kind: "schema", Expected: expected.Schema, Actual: schema}
	}
	if strings.HasPrefix(schema, "pg_") || schema == "information_schema" {
		return fmt.Errorf("%w: cannot use system or temporary schema %q", engine.ErrPreflight, schema)
	}
	return nil
}

func (expected Target) inspect(ctx context.Context, db targetReader) (history engine.History, err error) {
	var path, kind, invalidColumn string
	var filtered, readOnly, canCreate, permanent, canInsert, canUpdate, versionKey bool
	var insertEvents bool
	var batchRead, batchWrite bool
	err = db.QueryRowContext(ctx, targetSQL).Scan(
		&history.Database, &history.Schema, &path, &history.Role, &readOnly, &canCreate,
		&history.HasBatches, &batchRead, &batchWrite,
		&history.Host, &history.HasEvents, &history.HasEventMode, &history.CanUpgradeEvents,
		&history.ValidEvents, &history.CanReadEvents, &insertEvents,
		&kind, &filtered, &permanent, &canInsert, &canUpdate, &invalidColumn, &versionKey, &history.UntrackedSchema,
	)
	if err != nil {
		return history, fmt.Errorf("inspect migration target: %w", withContextError(ctx, err))
	}
	if history.Schema == "" {
		return history, fmt.Errorf("%w: no usable target schema in search_path for role %q", engine.ErrPreflight, history.Role)
	}
	if err := expected.checkNames(history.Database, history.Schema); err != nil {
		return history, err
	}
	if err := json.Unmarshal([]byte(path), &history.SearchPath); err != nil {
		return history, fmt.Errorf("decode effective search_path: %w", err)
	}
	if readOnly {
		history.WriteIssues = append(history.WriteIssues, "read-only PostgreSQL session")
	}
	history.CanCreate = canCreate
	history.BatchUnavailable = history.HasBatches && !batchRead
	if history.HasBatches && !batchWrite {
		history.WriteIssues = append(history.WriteIssues, "missing INSERT or UPDATE on batch metadata")
	}
	switch {
	case !history.HasEvents && !canCreate:
		history.WriteIssues = append(history.WriteIssues, "missing CREATE on schema for migration events")
	case history.HasEvents && !history.ValidEvents:
		history.WriteIssues = append(history.WriteIssues, "migration events require a permanent table without active row-level security")
	case history.HasEvents && (!history.CanReadEvents || !insertEvents):
		history.WriteIssues = append(history.WriteIssues, "migration events require SELECT and INSERT")
	}
	if kind == "" {
		if !canCreate {
			history.WriteIssues = append(history.WriteIssues, "missing CREATE on schema for new history")
		}
		return history, nil
	}
	if (kind != "r" && kind != "p") || !permanent {
		return history, fmt.Errorf("%w: %s is not a permanent table", engine.ErrPreflight, historyTable(history.Schema))
	}
	if filtered {
		return history, fmt.Errorf("%w: row-level security may hide migration history", engine.ErrPreflight)
	}

	history.HasHistory = true
	if invalidColumn != "" {
		history.WriteIssues = append(history.WriteIssues, fmt.Sprintf("missing or incompatible history column: %q", invalidColumn))
	}
	if !versionKey {
		history.WriteIssues = append(history.WriteIssues, "history requires an immediate unique key on version")
	}
	if !canInsert {
		history.WriteIssues = append(history.WriteIssues, "missing INSERT on migration history")
	}
	if !canUpdate {
		history.WriteIssues = append(history.WriteIssues, "missing UPDATE on migration history")
	}
	return history, nil
}
