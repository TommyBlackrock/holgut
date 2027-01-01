package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

const createEventsSQL = `
CREATE TABLE %[1]s (
    event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
    run_id text NOT NULL,
    command text NOT NULL CHECK (command IN ('up','down','redo')),
    migration_version varchar(14) NOT NULL,
    migration_name text NOT NULL,
    checksum text NOT NULL,
    direction text NOT NULL CHECK (direction IN ('up','down')),
    attempt bigint NOT NULL CHECK (attempt > 0),
    version_before text NOT NULL,
    version_after text,
    actor text NOT NULL,
    db_role text NOT NULL,
    db_host text NOT NULL,
    db_name text NOT NULL,
    db_schema text NOT NULL,
    environment text NOT NULL,
    holgut_version text NOT NULL,
    git_sha text NOT NULL,
    trace_id text NOT NULL,
    result text NOT NULL CHECK (result IN ('started','succeeded','failed')),
    duration_ms bigint NOT NULL CHECK (duration_ms >= 0),
    error_code text NOT NULL,
    no_transaction boolean NOT NULL DEFAULT false,
    UNIQUE (run_id, migration_version, direction, result)
);
CREATE INDEX holgut_events_latest ON %[1]s (migration_version, event_id DESC);
CREATE INDEX holgut_events_non_tx ON %[1]s (event_id DESC) WHERE no_transaction;
CREATE UNIQUE INDEX holgut_events_attempt ON %[1]s (migration_version, direction, attempt)
    WHERE result = 'started';
CREATE UNIQUE INDEX holgut_events_terminal ON %[1]s (migration_version, direction, attempt)
    WHERE result <> 'started';
`

const eventColumns = `run_id, command, migration_version, migration_name, checksum,
    direction, attempt, version_before, version_after, actor, db_role, db_host,
    db_name, db_schema, environment, holgut_version, git_sha, trace_id, result, duration_ms, error_code`

func (w *writer) AppendEvent(ctx context.Context, event audit.Event) (audit.Event, error) {
	if event.NoTransaction && !w.target.HasEventMode {
		// A5 journals can keep serving ordinary writes without ALTER privileges.
		const upgrade = `ALTER TABLE %[1]s ADD COLUMN no_transaction boolean NOT NULL DEFAULT false;
CREATE INDEX holgut_events_non_tx ON %[1]s (event_id DESC) WHERE no_transaction;`
		if _, err := w.db.ExecContext(ctx, fmt.Sprintf(upgrade, w.events)); err != nil {
			return audit.Event{}, fmt.Errorf("%w: upgrade A5 event table as owner: %w", engine.ErrPreflight, err)
		}
		w.target.HasEventMode = true
	}
	if event.Result == audit.Started {
		event.Database, event.Schema = w.target.Database, w.target.Schema
		event.Host, event.Role = w.target.Host, w.target.Role
		if event.Actor == "" {
			event.Actor = event.Role
		}
	}
	return appendEvent(ctx, w.db, w.events, event)
}

func (s *txStore) AppendEvent(ctx context.Context, event audit.Event) (audit.Event, error) {
	return appendEvent(ctx, s.tx, s.events, event)
}

func appendEvent(ctx context.Context, db targetReader, table string, event audit.Event) (audit.Event, error) {
	// The command holds the migration lock. Retries across runs, including
	// interrupted attempts, count independently for each version and direction.
	const query = `
INSERT INTO %[1]s (` + eventColumns + `%[2]s)
VALUES ($1, $2, $3, $4, $5, $6,
    COALESCE(NULLIF($7::bigint, 0), (SELECT COALESCE(MAX(attempt), 0) + 1 FROM %[1]s
        WHERE migration_version = $3 AND direction = $6 AND result = 'started')),
    $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21%[3]s)
RETURNING event_id, occurred_at, attempt`
	var after any = event.After
	if event.Result == audit.Started {
		after = nil
	}
	var mode, value string
	if event.NoTransaction {
		mode, value = ", no_transaction", ", true"
	}
	err := db.QueryRowContext(ctx, fmt.Sprintf(query, table, mode, value),
		event.RunID, event.Command, event.Version, event.Name, event.Checksum, event.Direction,
		event.Attempt, event.Before, after, event.Actor, event.Role, event.Host, event.Database,
		event.Schema, event.Environment, event.HolgutVersion, event.GitSHA, event.TraceID,
		event.Result, event.DurationMS, event.ErrorCode,
	).Scan(&event.EventID, &event.Time, &event.Attempt)
	if err != nil {
		return audit.Event{}, fmt.Errorf("append %s event: %w", event.Result, err)
	}
	event.Time = event.Time.UTC()
	return event, nil
}

func (s *Store) StatusWithEvents(ctx context.Context) (engine.History, []domain.VersionRecord, map[string]audit.Event, error) {
	return s.status(ctx, true)
}

func latestEvents(ctx context.Context, tx *sql.Tx, h *engine.History) (events map[string]audit.Event, err error) {
	if !h.HasEvents {
		return nil, nil
	}
	if !h.ValidEvents {
		return nil, fmt.Errorf("%w: cannot reliably read migration events", engine.ErrPreflight)
	}
	const query = `SELECT DISTINCT ON (migration_version) event_id, occurred_at, ` + eventColumns + `, %s
FROM %s ORDER BY migration_version, event_id DESC`
	mode := "false"
	if h.HasEventMode {
		mode = "no_transaction"
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(query, mode, eventsTable(h.Schema)))
	if err != nil {
		return nil, fmt.Errorf("read migration events: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close event rows: %w", closeErr))
		}
	}()
	events = make(map[string]audit.Event)
	for rows.Next() {
		e, err := scanAuditEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan migration event: %w", err)
		}
		events[e.Version] = e
	}
	return events, rows.Err()
}

func scanAuditEvent(row rowScanner) (audit.Event, error) {
	var e audit.Event
	var after sql.NullString
	if err := row.Scan(&e.EventID, &e.Time, &e.RunID, &e.Command, &e.Version, &e.Name, &e.Checksum,
		&e.Direction, &e.Attempt, &e.Before, &after, &e.Actor, &e.Role, &e.Host, &e.Database,
		&e.Schema, &e.Environment, &e.HolgutVersion, &e.GitSHA, &e.TraceID,
		&e.Result, &e.DurationMS, &e.ErrorCode, &e.NoTransaction); err != nil {
		return audit.Event{}, err
	}
	e.Time, e.After = e.Time.UTC(), after.String
	e.ErrorCode = audit.SafeStoredCode(e.ErrorCode)
	return e, nil
}

func (w *writer) UnfinishedIndex(ctx context.Context) (*audit.Event, error) {
	if !w.target.HasEventMode {
		return nil, nil
	}
	e, err := unfinishedIndex(ctx, w.db, w.events)
	if e != nil && (e.Schema != w.target.Schema || e.Database != w.target.Database) {
		return nil, audit.ErrRecoveryRequired
	}
	if e != nil {
		e.Role, e.Host = w.target.Role, w.target.Host
	}
	return e, err
}

// The session lock prevents another attempt until the latest one has a
// terminal event. A read-only plan uses the same check in its snapshot.
func unfinishedIndex(ctx context.Context, db targetReader, table string) (*audit.Event, error) {
	const query = `SELECT run_id,command,migration_version,migration_name,checksum,direction,
		attempt,version_before,result,db_schema,db_name FROM %s
		WHERE no_transaction ORDER BY event_id DESC LIMIT 1`
	e := audit.Event{NoTransaction: true}
	err := db.QueryRowContext(ctx, fmt.Sprintf(query, table)).Scan(&e.RunID, &e.Command, &e.Version,
		&e.Name, &e.Checksum, &e.Direction, &e.Attempt, &e.Before, &e.Result, &e.Schema, &e.Database)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read latest non-transactional attempt: %w", err)
	}
	if e.Result != audit.Started {
		return nil, nil
	}
	return &e, nil
}
