package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

const timeoutVersion = "20261231130000"

type sessionLimits struct {
	pid             int
	statement, lock string
}

// Use one pooled session and compare its PID too: reconnecting with defaults
// must not conceal a leaked SET on either the commit or the rollback path.
func currentLimits(t *testing.T, db *sql.DB) sessionLimits {
	t.Helper()
	var got sessionLimits
	err := db.QueryRowContext(t.Context(), `SELECT pg_backend_pid(),current_setting('statement_timeout'),current_setting('lock_timeout')`).
		Scan(&got.pid, &got.statement, &got.lock)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPostgresStatementTimeoutRollsBackSQL(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "SET statement_timeout = '10s'; SET lock_timeout = '3s'"); err != nil {
		t.Fatal(err)
	}
	before := currentLimits(t, db)
	dir := t.TempDir()
	writeSQL(t, dir, timeoutVersion, "CREATE TABLE items(id integer); SELECT pg_sleep(2);", "DROP TABLE items")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, StatementTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	report, err := m.Up(ctx)
	assertSQLState(t, err, "57014")
	if len(report.Applied) != 0 || ctx.Err() != nil || tableExists(ctx, t, db, schema, "items") {
		t.Fatalf("timed out SQL left changes or cancelled the caller: %+v, %v", report, ctx.Err())
	}
	if got := currentLimits(t, db); got != before {
		t.Fatalf("after rollback: %+v, want %+v", got, before)
	}
	assertMigrationState(ctx, t, m, timeoutVersion, holgut.StatusFailed, "")
	events := readAudit(t, db)
	if len(events) != 2 || events[1].Result != "failed" || events[1].ErrorCode != "57014" {
		t.Fatalf("statement timeout audit: %+v", events)
	}
}

func TestPostgresMigrationLockTimeoutPreservesApplied(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(2)
	other, key := lockTestSession(ctx, t, db)
	dir := t.TempDir()
	writeSQL(t, dir, timeoutVersion, "CREATE TABLE items(id integer)", "DROP TABLE items")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, AdvisoryLockID: key, LockTimeout: 80 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	before := historyRow(ctx, t, db, timeoutVersion)
	session := currentLimits(t, db)
	tx, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE items IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	guard, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	for _, run := range []func(context.Context) (holgut.Report, error){m.Down, m.Redo} {
		report, err := run(guard)
		assertSQLState(t, err, "55P03")
		if errors.Is(err, holgut.ErrAdvisoryLockTimeout) || len(report.RolledBack) != 0 || len(report.Applied) != 0 {
			t.Fatalf("wrong timeout or partial result: %+v, %v", report, err)
		}
		if historyRow(ctx, t, db, timeoutVersion) != before || currentLimits(t, db) != session {
			t.Fatal("blocked rollback changed history or session limits")
		}
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertLockAvailable(ctx, t, other, key)
	events := readAudit(t, db)
	if len(events) != 6 || events[3].ErrorCode != "55P03" || events[5].ErrorCode != "55P03" {
		t.Fatalf("lock timeout audit: %+v", events)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatalf("retry after releasing lock: %v", err)
	}
	assertMigrationState(ctx, t, m, timeoutVersion, holgut.StatusRolledBack, "")
}

func TestPostgresGoTransactionTimeoutScope(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "SET statement_timeout = '12s'; SET lock_timeout = '4s'"); err != nil {
		t.Fatal(err)
	}
	session := currentLimits(t, db)
	for _, tc := range []struct {
		name            string
		opts            holgut.Options
		statement, lock string
	}{
		{"inherit", holgut.Options{}, "12s", "4s"},
		{"statement only", holgut.Options{StatementTimeout: 3 * time.Second}, "3s", "4s"},
		{"lock only", holgut.Options{LockTimeout: 375 * time.Millisecond}, "12s", "375ms"},
		{"both", holgut.Options{StatementTimeout: 7 * time.Second, LockTimeout: 2 * time.Second}, "7s", "2s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			check := func(ctx context.Context, tx *sql.Tx) error {
				calls++
				var statement, lock string
				err := tx.QueryRowContext(ctx, `SELECT current_setting('statement_timeout'),current_setting('lock_timeout')`).Scan(&statement, &lock)
				if err != nil {
					return err
				}
				if statement != tc.statement || lock != tc.lock {
					return fmt.Errorf("callback saw %s/%s, want %s/%s", statement, lock, tc.statement, tc.lock)
				}
				return nil
			}
			m, err := holgut.NewWithGoMigrations(db, tc.opts, []holgut.GoMigration{{Version: timeoutVersion, Name: "check_limits", Up: check, Down: check}})
			if err != nil {
				t.Fatal(err)
			}
			for _, run := range []func(context.Context) (holgut.Report, error){m.Up, m.Redo, m.Down} {
				if _, err := run(ctx); err != nil {
					t.Fatal(err)
				}
				if got := currentLimits(t, db); got != session {
					t.Fatalf("leaked setting: %+v, want %+v", got, session)
				}
			}
			if calls != 4 {
				t.Fatalf("callbacks: %d, want 4", calls)
			}
		})
	}
}

func TestPostgresBatchKeepsIndependentTimeouts(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	// A trigger sees the effective settings during the batch UPDATE itself.
	if _, err := db.ExecContext(ctx, `CREATE FUNCTION check_batch_limits() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF current_setting('statement_timeout') <> '8s' OR current_setting('lock_timeout') <> '1s' THEN
			RAISE EXCEPTION 'unexpected batch limits';
		END IF;
		RETURN NEW;
	END $$;
	CREATE TRIGGER check_limits BEFORE UPDATE ON items FOR EACH ROW EXECUTE FUNCTION check_batch_limits();`); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(db, holgut.Options{
		MigrationsDir: dir, StatementTimeout: 15 * time.Second, LockTimeout: 3 * time.Second,
		Batch: holgut.BatchOptions{Size: 2, StatementTimeout: 8 * time.Second, LockTimeout: time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
}
