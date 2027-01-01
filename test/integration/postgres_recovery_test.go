package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresUpResumesAtFailedVersion(t *testing.T) {
	const (
		a      = "20260701150000"
		b      = "20260701150001"
		c      = "20260701150002"
		create = "CREATE TABLE items (id int); INSERT INTO items VALUES (1);"
	)
	for _, tc := range []struct {
		name string
		code string
	}{
		{"ddl", "42P07"},
		{"mark_applied", "23514"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, db, schema := isolatedPostgres(t)
			observer, key := lockTestSession(ctx, t, db)
			dir := t.TempDir()
			writeSQL(t, dir, a, "CREATE TABLE base (id int);", "DROP TABLE base;")
			writeSQL(t, dir, c, "INSERT INTO items VALUES (2);", "DELETE FROM items WHERE id = 2;")
			m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, AdvisoryLockID: key})
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "ddl" {
				writeSQL(t, dir, b, create+" CREATE TABLE base (id int);", "DROP TABLE items;")
			} else {
				writeSQL(t, dir, b, create, "DROP TABLE items;")
				// Reject only B's success record, after its DDL and DML have executed.
				if _, err := postgres.NewStore(db, postgres.Target{}).Prepare(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, `ALTER TABLE holgut_schema_migrations
					ADD CONSTRAINT reject_b CHECK (version <> '`+b+`' OR status <> 'applied')`); err != nil {
					t.Fatal(err)
				}
			}

			report, err := m.Up(ctx)
			assertSQLState(t, err, tc.code)
			assertVersions(t, "partial up", report.Applied, []string{a})
			assertLockAvailable(ctx, t, observer, key)
			if !tableExists(ctx, t, db, schema, "base") || tableExists(ctx, t, db, schema, "items") {
				t.Fatal("expected A's table to remain and B's table to roll back")
			}
			if version, err := m.DBVersion(ctx); err != nil || version != a {
				t.Fatalf("DBVersion() = %q, %v; want %s", version, err, a)
			}
			rows, err := m.Status(ctx)
			if err != nil || len(rows) != 3 || rows[0].Status != holgut.StatusApplied ||
				rows[1].Status != holgut.StatusFailed || rows[1].ErrorMessage == "" || rows[2].Status != holgut.StatusPending {
				t.Fatalf("want applied, failed with reason, pending: %+v, %v", rows, err)
			}
			before := historyRow(ctx, t, db, a)

			if tc.name == "ddl" {
				writeSQL(t, dir, b, create, "DROP TABLE items;")
			} else if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_schema_migrations DROP CONSTRAINT reject_b"); err != nil {
				t.Fatal(err)
			}
			retry, err := m.Up(ctx)
			if err != nil {
				t.Fatal(err)
			}
			assertVersions(t, "retry", retry.Applied, []string{b, c})
			if historyRow(ctx, t, db, a) != before || tableRowCount(ctx, t, db, schema, "items") != 2 {
				t.Fatal("retry changed A or did not apply B and C exactly once")
			}
			rows, err = m.Status(ctx)
			if err != nil || len(rows) != 3 || rows[1].Status != holgut.StatusApplied || rows[1].ErrorMessage != "" ||
				rows[2].Status != holgut.StatusApplied {
				t.Fatalf("unexpected status after retry: %+v, %v", rows, err)
			}
		})
	}
}

func TestPostgresDownHistoryFailureRollsBackDDL(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{AdvisoryLockID: key}, goSmokeMigrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	before := historyRow(ctx, t, db, goSmokeVersion)
	if _, err := db.ExecContext(ctx, `ALTER TABLE holgut_schema_migrations
		ADD CONSTRAINT reject_rollback CHECK (status <> 'rolled_back')`); err != nil {
		t.Fatal(err)
	}
	report, err := m.Down(ctx)
	assertSQLState(t, err, "23514")
	assertVersions(t, "failed down", report.RolledBack, nil)
	assertLockAvailable(ctx, t, observer, key)
	if historyRow(ctx, t, db, goSmokeVersion) != before || tableRowCount(ctx, t, db, schema, goSmokeTable) != 1 {
		t.Fatal("failed history write changed applied state or user data")
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_schema_migrations DROP CONSTRAINT reject_rollback"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	assertMigrationState(ctx, t, m, goSmokeVersion, holgut.StatusRolledBack, "")
	if tableExists(ctx, t, db, schema, goSmokeTable) {
		t.Fatal("retry did not drop the table")
	}
}

func TestPostgresLostLockSessionStopsMigration(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	migrations := goSmokeMigrations()
	up := migrations[0].Up
	disconnect := true
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		if err := up(ctx, tx); err != nil {
			return err
		}
		if !disconnect {
			return nil
		}
		// Terminate only this migration's own backend, before commit.
		_, err := tx.ExecContext(ctx, "SELECT pg_terminate_backend(pg_backend_pid())")
		return err
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{AdvisoryLockID: key}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	report, err := m.Up(ctx)
	assertSQLState(t, err, "57P01")
	assertVersions(t, "interrupted up", report.Applied, nil)
	assertLockAvailable(ctx, t, observer, key)
	if tableExists(ctx, t, db, schema, goSmokeTable) || tableRowCount(ctx, t, db, schema, "holgut_schema_migrations") != 0 {
		t.Fatal("lost session committed changes or wrote history from another connection")
	}
	assertMigrationState(ctx, t, m, goSmokeVersion, holgut.StatusPending, "")
	if events := readAudit(t, db); report.RunID == "" || len(events) != 1 ||
		events[0].RunID != report.RunID || events[0].Result != "started" || events[0].Attempt != 1 {
		t.Fatalf("lost session should leave an unmatched start: %+v", events)
	}
	disconnect = false
	retry, err := m.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertVersions(t, "retry after disconnect", retry.Applied, []string{goSmokeVersion})
	assertMigrationState(ctx, t, m, goSmokeVersion, holgut.StatusApplied, goSmokeVersion)
	if n := tableRowCount(ctx, t, db, schema, goSmokeTable); n != 1 {
		t.Fatalf("rows after retry = %d, want 1", n)
	}
	if events := readAudit(t, db); retry.RunID == "" || retry.RunID == report.RunID || len(events) != 3 ||
		events[0].RunID != report.RunID || events[0].Result != "started" ||
		events[1].RunID != retry.RunID || events[1].Result != "started" || events[1].Attempt != 2 ||
		events[2].RunID != retry.RunID || events[2].Result != "succeeded" || events[2].Attempt != 2 {
		t.Fatalf("expected unmatched start followed by a successful retry: %+v", events)
	}
}

func assertSQLState(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("expected SQLSTATE %s, got %v", code, err)
	}
}

func TestPostgresUTCAndUnicode(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "SET TIME ZONE 'Asia/Tokyo'"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20260701160000", "CREATE TABLE greetings AS SELECT 'Привет, 東京'::text AS msg;", "DROP TABLE greetings;")
	var key int64
	if err := db.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&key); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, AdvisoryLockID: key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var zone, msg string
	var micros int64
	if err := db.QueryRowContext(ctx, `SELECT current_setting('TimeZone'), msg,
		(extract(epoch FROM updated_at) * 1000000)::bigint
		FROM greetings CROSS JOIN holgut_schema_migrations`).Scan(&zone, &msg, &micros); err != nil {
		t.Fatal(err)
	}
	if zone != "Asia/Tokyo" || msg != "Привет, 東京" {
		t.Fatalf("session timezone = %q, greeting = %q", zone, msg)
	}
	rows, err := m.Status(ctx)
	if err != nil || len(rows) != 1 || rows[0].UpdatedAt.Location() != time.UTC || rows[0].UpdatedAt.UnixMicro() != micros {
		t.Fatalf("expected UTC timestamp %d: status = %+v, err = %v", micros, rows, err)
	}
}
