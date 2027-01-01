package integration_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresAuditJournalGuards(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	m := batchMigrator(t, db, dir, 2, 0)
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"holgut_migration_events", "holgut_batch_events"} {
		checkAppendOnlyJournal(ctx, t, db, table)
	}
	// Down updates the state and checkpoints but only appends to both journals.
	if report, err := m.Down(ctx); err != nil || len(report.RolledBack) != 1 {
		t.Fatalf("protection blocked Down: %+v, %v", report, err)
	}
	for _, table := range []string{"holgut_migration_events", "holgut_batch_events"} {
		checkAppendOnlyJournal(ctx, t, db, table)
	}
}

func TestPostgresAuditJournalOwnerUpgrade(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	writeSQL(t, dir, "20270102010000", "SELECT 1;", "SELECT 1;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	exec := func(q string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("SET search_path TO " + quoteIdent(schema))
	exec("DROP TRIGGER holgut_audit_append_only ON holgut_migration_events")
	exec("DROP FUNCTION holgut_migration_events_reject_mutation()")
	// Simulate an A5 table. Ordinary migrations must not require a B6 upgrade.
	if _, err := m.Down(ctx); err != nil {
		t.Fatalf("existing journal without guard: %v", err)
	}
	const contents = "SELECT pg_catalog.jsonb_agg(e ORDER BY event_id)::text FROM holgut_migration_events e"
	var before, after string
	if err := conn.QueryRowContext(ctx, contents).Scan(&before); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../docs/sql/protect-audit-journals.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(script))
	exec(string(script))
	if err := conn.QueryRowContext(ctx, contents).Scan(&after); err != nil || after != before {
		t.Fatalf("upgrade changed prior events: %v (equal: %t)", err, before == after)
	}
	checkAppendOnlyJournal(ctx, t, conn, "holgut_migration_events")
	var superuser bool
	if err := conn.QueryRowContext(ctx, "SELECT current_setting('is_superuser')::boolean").Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if superuser {
		exec("SET session_replication_role = replica")
		_, err := conn.ExecContext(ctx, "TRUNCATE holgut_migration_events")
		assertSQLState(t, err, "55000")
		exec("RESET session_replication_role")
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("cannot append after owner upgrade: %v", err)
	}
}

type journalConn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkAppendOnlyJournal(ctx context.Context, t *testing.T, db journalConn, table string) {
	t.Helper()
	var enabled string
	if err := db.QueryRowContext(ctx, "SELECT tgenabled::text FROM pg_catalog.pg_trigger WHERE tgrelid=$1::regclass AND tgname='holgut_audit_append_only'", table).Scan(&enabled); err != nil || enabled != "A" {
		t.Fatalf("%s guard is not ENABLE ALWAYS: %q %v", table, enabled, err)
	}
	var before, after int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&before); err != nil || before < 1 {
		t.Fatalf("%s has no appended events: %d %v", table, before, err)
	}
	for _, query := range []string{"UPDATE " + table + " SET run_id='changed'", "DELETE FROM " + table, "TRUNCATE " + table} {
		_, err := db.ExecContext(ctx, query)
		assertSQLState(t, err, "55000")
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&after); err != nil || after != before {
		t.Fatalf("%s mutation changed event count: %d -> %d (%v)", table, before, after, err)
	}
}
