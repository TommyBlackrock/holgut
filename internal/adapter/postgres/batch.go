package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/jackc/pgx/v5"
)

func batchTable(schema string) string {
	return pgx.Identifier{schema, "holgut_batch_progress"}.Sanitize()
}

func batchEvents(schema string) string {
	return pgx.Identifier{schema, "holgut_batch_events"}.Sanitize()
}

const batchDDL = `
CREATE TABLE %s (
    schema_version integer NOT NULL DEFAULT 1 CHECK (schema_version=1),
    version varchar(14) NOT NULL, partition_id text NOT NULL DEFAULT 'all' CHECK (partition_id='all'),
    name text NOT NULL, checksum text NOT NULL, direction text NOT NULL CHECK (direction IN ('up','down')),
    table_oid bigint NOT NULL, cursor_key bigint, high_water bigint,
    processed bigint NOT NULL, batches bigint NOT NULL, failures bigint NOT NULL,
    state text NOT NULL CHECK (state IN ('running','paused','failed','completed','cancelled')),
    run_id text NOT NULL, revision bigint NOT NULL, error_code text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    PRIMARY KEY(version,partition_id)
);
CREATE TABLE %s (
    event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    version varchar(14) NOT NULL, direction text NOT NULL, run_id text NOT NULL,
    revision bigint NOT NULL, actor text NOT NULL, action text NOT NULL,
    batch_size integer NOT NULL, delay_ms bigint NOT NULL, processed bigint NOT NULL,
    error_code text NOT NULL,
    UNIQUE(version,revision)
);`

func (w *writer) EnsureBatchTables(ctx context.Context) error {
	if w.target.HasBatches {
		return nil
	}
	if !w.target.CanCreate {
		return fmt.Errorf("%w: missing CREATE on schema for batch metadata", engine.ErrPreflight)
	}
	ddl := fmt.Sprintf(batchDDL, batchTable(w.target.Schema), batchEvents(w.target.Schema)) +
		protectAuditDDL(w.target.Schema, "holgut_batch_events")
	if _, err := w.db.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("create batch tables: %w", err)
	}
	w.target.HasBatches = true
	return nil
}

func (w *writer) BatchCheckpoints(ctx context.Context) (map[string]domain.Checkpoint, error) {
	return loadBatches(ctx, w.db, w.target)
}

func loadBatches(ctx context.Context, db queryer, h engine.History) (result map[string]domain.Checkpoint, err error) {
	if !h.HasBatches {
		return make(map[string]domain.Checkpoint), nil
	}
	if h.BatchUnavailable {
		return nil, audit.ErrBatchUnavailable
	}
	// Even a missing progress row must not turn a partial backfill into a fresh Up.
	const query = `SELECT p.schema_version,p.partition_id,p.version,p.name,p.checksum,p.direction,p.table_oid,p.cursor_key,p.high_water,
	   p.processed,p.batches,p.failures,p.state,p.run_id,p.revision,p.error_code,p.updated_at,e.revision
	   FROM %s p FULL JOIN (SELECT version, max(revision) AS revision FROM %s GROUP BY version) e
	   ON p.version=e.version ORDER BY p.version`
	rows, err := db.QueryContext(ctx, fmt.Sprintf(query, batchTable(h.Schema), batchEvents(h.Schema)))
	if err != nil {
		return nil, errors.Join(audit.ErrBatchUnavailable, err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(audit.ErrBatchUnavailable, err, closeErr)
		}
	}()
	result = make(map[string]domain.Checkpoint)
	for rows.Next() {
		var p domain.Checkpoint
		var format int
		var partition string
		var latest int64
		if err := rows.Scan(&format, &partition, &p.Version, &p.Name, &p.Checksum, &p.Direction, &p.TableOID, &p.Cursor, &p.HighWater,
			&p.Processed, &p.Batches, &p.Failures, &p.State, &p.RunID, &p.Revision, &p.ErrorCode, &p.UpdatedAt, &latest); err != nil {
			return nil, errors.Join(audit.ErrBatchUnavailable, err)
		}
		switch p.State {
		case domain.BatchRunning, domain.BatchPaused, domain.BatchFailed, domain.BatchCancelled, domain.BatchCompleted:
		default:
			return nil, audit.ErrBatchUnavailable
		}
		if _, exists := result[p.Version]; exists || format != 1 || partition != "all" || latest < 1 || p.Revision < latest ||
			p.TableOID <= 0 || p.Processed < 0 || p.Failures < 0 || p.Batches < 0 || p.Batches > p.Processed ||
			(p.Processed == 0) != (p.Cursor == nil) || p.Cursor != nil && (p.HighWater == nil || *p.Cursor > *p.HighWater) ||
			(p.Direction != domain.DirectionUp && p.Direction != domain.DirectionDown) {
			return nil, audit.ErrBatchUnavailable
		}
		p.UpdatedAt = p.UpdatedAt.UTC()
		p.ErrorCode = audit.SafeStoredCode(p.ErrorCode)
		result[p.Version] = p
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Join(audit.ErrBatchUnavailable, err)
	}
	return result, nil
}

// A revision fences stale writers in addition to the session advisory lock.
// A failed comparison aborts the transaction containing the data update.
func (s *txStore) SaveBatch(ctx context.Context, p domain.Checkpoint, action string, opts domain.BatchOptions, meta audit.Metadata) error {
	// Control-only transactions have not locked or updated the target table.
	if action != "" && action != "start" && action != "complete" {
		if err := s.setLocalTimeouts(ctx, opts.StatementTimeout, opts.LockTimeout); err != nil {
			return err
		}
	}
	const insert = `INSERT INTO %s
	(version,name,checksum,direction,table_oid,cursor_key,high_water,processed,batches,failures,state,run_id,revision,error_code)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
	ON CONFLICT(version,partition_id) DO NOTHING RETURNING revision`
	const update = `UPDATE %s SET direction=$4,table_oid=$5,cursor_key=$6,high_water=$7,processed=$8,
	batches=$9,failures=$10,state=$11,run_id=$12,revision=$13,error_code=$14,updated_at=pg_catalog.clock_timestamp()
	WHERE version=$1 AND name=$2 AND checksum=$3 AND partition_id='all' AND revision=$13::bigint-1
	RETURNING revision`
	save := update
	if p.Revision == 1 {
		save = insert
	}
	var revision int64
	err := s.tx.QueryRowContext(ctx, fmt.Sprintf(save, batchTable(s.target.Schema)), p.Version, p.Name, p.Checksum, string(p.Direction),
		p.TableOID, p.Cursor, p.HighWater, p.Processed, p.Batches, p.Failures, p.State, p.RunID, p.Revision, p.ErrorCode).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return audit.ErrBatchConflict
	}
	if err != nil {
		return fmt.Errorf("save batch checkpoint: %w", err)
	}
	if action == "" {
		return nil
	}
	const event = `INSERT INTO %s (version,direction,run_id,revision,actor,action,batch_size,delay_ms,processed,error_code)
	VALUES ($1,$2,$3,$4,COALESCE(NULLIF($5,''),current_user),$6,$7,$8,$9,$10)`
	_, err = s.tx.ExecContext(ctx, fmt.Sprintf(event, batchEvents(s.target.Schema)), p.Version, string(p.Direction), p.RunID,
		revision, meta.Actor, action, opts.Size, opts.Delay.Milliseconds(), p.Processed, p.ErrorCode)
	if err != nil {
		return fmt.Errorf("append batch event: %w", err)
	}
	return nil
}
