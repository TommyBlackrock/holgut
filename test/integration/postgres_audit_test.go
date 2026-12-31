package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func readAudit(t *testing.T, db *sql.DB) []holgut.AuditEvent {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT row_to_json(e) FROM holgut_migration_events e ORDER BY event_id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var events []holgut.AuditEvent
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			t.Fatal(err)
		}
		var e holgut.AuditEvent
		if err := json.Unmarshal(data, &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func TestPostgresAuditRunAndRetry(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	dir := t.TempDir()
	const a, b = "20261231001000", "20261231001001"
	writeSQL(t, dir, a, "SELECT 1", "SELECT 2")
	writeSQL(t, dir, b, "SELECT 2", "SELECT 1/0")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, Actor: "release-ci", Environment: "staging",
		GitSHA: "abc1234", TraceID: "test-trace"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 2 || rows[0].LatestEvent != nil || tableExists(ctx, t, db, schema, "holgut_migration_events") {
		t.Fatalf("verbose status modified empty database: %+v, %v", rows, err)
	}
	first, err := m.Up(ctx)
	if err != nil || len(first.Applied) != 2 || first.RunID == "" {
		t.Fatalf("up: %+v, %v", first, err)
	}
	events := readAudit(t, db)
	if len(events) != 4 {
		t.Fatalf("expected two event pairs: %+v", events)
	}
	for i, event := range events {
		if event.RunID != first.RunID || event.Command != "up" || event.Direction != "up" || event.Attempt != 1 ||
			event.Actor != "release-ci" || event.Role == "" || event.Host == "" || event.Schema != schema ||
			event.Database == "" || event.Time.IsZero() || event.HolgutVersion == "" || event.Environment != "staging" ||
			event.GitSHA != "abc1234" || event.TraceID != "test-trace" || event.ErrorCode != "" ||
			event.Version != first.Applied[i/2].Version || event.Checksum != first.Applied[i/2].Checksum ||
			event.Result != []string{"started", "succeeded"}[i%2] || event.Before != []string{"", a}[i/2] ||
			i%2 == 1 && event.After != event.Version {
			t.Fatalf("invalid event %d: %+v", i, event)
		}
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	before := historyRow(ctx, t, db, b)
	for i := 1; i <= 2; i++ {
		report, err := m.Down(ctx)
		assertSQLState(t, err, "22012")
		rows, err = m.StatusVerbose(ctx)
		if err != nil || len(rows) != 2 || rows[1].Status != holgut.StatusApplied || rows[1].ErrorMessage != "" {
			t.Fatalf("failed down changed status: %+v, %v", rows, err)
		}
		e := rows[1].LatestEvent
		if e == nil || e.Time.Location() != time.UTC || e.RunID != report.RunID || e.RunID == first.RunID ||
			e.Direction != "down" || e.Result != "failed" || e.ErrorCode != "22012" ||
			e.Attempt != int64(i) || e.Before != b || e.After != b || e.Checksum != rows[1].Checksum {
			t.Fatalf("bad failed event: %+v", e)
		}
	}
	all := readAudit(t, db)
	if len(all) != 8 || !slices.Equal(events, all[:4]) || all[4].RunID == all[6].RunID ||
		historyRow(ctx, t, db, b) != before {
		t.Fatalf("unexpected audit changes: %+v", all)
	}
}

func TestPostgresAuditPartialRedoAndRedaction(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	const secret = "private-value-should-not-be-logged"
	var logs bytes.Buffer
	opts := holgut.Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	callbackErr := errors.New("postgres://user:" + secret + "@db/app SELECT * FROM customers")
	fail := false
	migrations := goSmokeMigrations()
	original := migrations[0].Up
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		if fail {
			return callbackErr
		}
		return original(ctx, tx)
	}
	m, err := holgut.NewWithGoMigrations(db, opts, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	fail = true
	report, err := m.Redo(ctx)
	if !errors.Is(err, callbackErr) || len(report.RolledBack) != 1 || len(report.Applied) != 0 {
		t.Fatalf("redo: %+v, %v", report, err)
	}
	events := readAudit(t, db)
	if len(events) != 6 || events[3].Direction != "down" || events[3].Result != "succeeded" ||
		events[3].Before != goSmokeVersion || events[3].After != "" || events[5].Before != "" ||
		events[5].After != "" || events[5].Result != "failed" || events[5].ErrorCode != "MIGRATION_ERROR" {
		t.Fatalf("unexpected redo history: %+v", events)
	}
	for _, event := range events[2:] {
		if event.Command != "redo" || event.RunID != report.RunID || event.Role != event.Actor {
			t.Fatalf("unrelated redo event: %+v", event)
		}
	}
	if strings.Contains(logs.String()+historyRow(ctx, t, db, goSmokeVersion), secret) {
		t.Fatal("callback error leaked")
	}
	var leaked bool
	if err := db.QueryRowContext(ctx, "SELECT bool_or(strpos(row_to_json(e)::text, $1) > 0) FROM holgut_migration_events e", secret).Scan(&leaked); err != nil || leaked {
		t.Fatalf("unsafe event payload: %v", err)
	}
	fail = false
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 1 || rows[0].LatestEvent == nil || rows[0].LatestEvent.Attempt != 3 ||
		rows[0].LatestEvent.Result != "succeeded" || rows[0].ErrorMessage != "" {
		t.Fatalf("retry: %+v, %v", rows, err)
	}
}

func TestPostgresAuditFailureIsAtomic(t *testing.T) {
	for _, result := range []string{"started", "succeeded", "failed"} {
		t.Run(result, func(t *testing.T) {
			ctx, db, schema := isolatedPostgres(t)
			if _, err := postgres.NewStore(db, postgres.Target{}).Prepare(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_migration_events ADD CHECK (result <> '"+result+"')"); err != nil {
				t.Fatal(err)
			}
			calls := 0
			stepErr := errors.New("injected failure")
			migrations := goSmokeMigrations()
			up := migrations[0].Up
			migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
				calls++
				if result == "failed" {
					return stepErr
				}
				return up(ctx, tx)
			}
			m, err := holgut.NewWithGoMigrations(db, holgut.Options{}, migrations)
			if err != nil {
				t.Fatal(err)
			}
			report, err := m.Up(ctx)
			assertSQLState(t, err, "23514")
			if len(report.Applied) != 0 || tableExists(ctx, t, db, schema, goSmokeTable) {
				t.Fatal("committed migration without its audit event")
			}
			events := readAudit(t, db)
			switch result {
			case "started":
				if len(events) != 0 || calls != 0 || tableRowCount(ctx, t, db, schema, "holgut_schema_migrations") != 0 {
					t.Fatal("ran migration without its start event")
				}
			case "succeeded":
				if len(events) != 2 || calls != 1 || events[1].Result != "failed" || events[1].ErrorCode != "23514" {
					t.Fatalf("missing failure after rollback: %+v", events)
				}
			case "failed":
				if !errors.Is(err, stepErr) || len(events) != 1 || events[0].Result != "started" {
					t.Fatalf("lost original failure or invented audit result: %+v, %v", events, err)
				}
			}
		})
	}
}
