package integration_test

import (
	"errors"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresSafetyPreflightsWholePlan(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	writeSQL(t, dir, "20261231000001", "CREATE TABLE first_step(id int)", "DROP TABLE first_step")
	writeSQL(t, dir, "20261231000002", "INSERT INTO first_step VALUES(1); COMMIT;", "SELECT 1")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}

	report, err := m.Up(ctx)
	if !errors.Is(err, holgut.ErrTransactionControl) {
		t.Fatalf("Up() = %v, want ErrTransactionControl", err)
	}
	assertVersions(t, "planned", report.Planned, []string{"20261231000001", "20261231000002"})
	assertVersions(t, "applied", report.Applied, nil)
	if tableExists(ctx, t, db, schema, "first_step") {
		t.Fatal("an earlier version ran before the full plan was checked")
	}
	if n := tableRowCount(ctx, t, db, schema, "holgut_schema_migrations"); n != 0 {
		t.Fatalf("expected no attempts recorded, got %d", n)
	}

	// A corrected migration can be retried; warnings do not prevent execution.
	writeSQL(t, dir, "20261231000002",
		"INSERT INTO first_step VALUES (1); SAVEPOINT s; DELETE FROM first_step; ROLLBACK TO s;",
		"DELETE FROM first_step; END;")
	report, err = m.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertVersions(t, "applied", report.Applied, []string{"20261231000001", "20261231000002"})
	before := historyRow(ctx, t, db, "20261231000002")
	for _, run := range []struct {
		name string
		call func() (holgut.Report, error)
	}{
		{"down", func() (holgut.Report, error) { return m.Down(ctx) }},
		{"redo", func() (holgut.Report, error) { return m.Redo(ctx) }},
	} {
		report, err := run.call()
		if !errors.Is(err, holgut.ErrTransactionControl) || len(report.RolledBack) != 0 {
			t.Fatalf("%s: %+v, %v", run.name, report, err)
		}
		if got := historyRow(ctx, t, db, "20261231000002"); got != before {
			t.Fatalf("%s changed history", run.name)
		}
		if got := tableRowCount(ctx, t, db, schema, "first_step"); got != 1 {
			t.Fatalf("%s left %d rows, want 1", run.name, got)
		}
	}
}
