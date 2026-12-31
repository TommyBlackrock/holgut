package integration_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresMigrationConflicts(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	const head = "20261231120000"
	const early = "20261231110000"
	const up = "CREATE TABLE merge_test(id int);"
	const down = "DROP TABLE merge_test;"
	open := func(t *testing.T, dir string) *holgut.Migrator {
		t.Helper()
		m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	base := t.TempDir()
	writeSQL(t, base, head, up, down)
	if _, err := open(t, base).Up(ctx); err != nil {
		t.Fatal(err)
	}
	before, events := historyRow(ctx, t, db, head), readAudit(t, db)
	for _, tc := range []struct {
		name                      string
		want                      error
		code, version, suggestion string
	}{
		{"duplicate", holgut.ErrDuplicateMigrationVersion, "HG_DUPLICATE_VERSION", head, "20261231120001"},
		{"changed", holgut.ErrChangedMigration, "HG_CHANGED_MIGRATION", head, ""},
		{"missing", holgut.ErrOrphanedMigration, "HG_ORPHANED_MIGRATION", head, ""},
		{"hotfix", holgut.ErrOutOfOrderMigration, "HG_OUT_OF_ORDER", early, "20270101000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			switch tc.name {
			case "duplicate":
				writeSQL(t, dir, head, up, down)
				other := filepath.Join(dir, head+"_accounts.sql")
				if err := os.WriteFile(other, []byte("-- +holgut Up\nSELECT 1;\n-- +holgut Down\nSELECT 2;"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "changed":
				writeSQL(t, dir, head, "SELECT 3;", down)
			case "hotfix":
				writeSQL(t, dir, head, up, down)
				writeSQL(t, dir, early, "INSERT INTO merge_test VALUES (42);", "DELETE FROM merge_test WHERE id=42;")
				writeSQL(t, dir, "20261231235959", "SELECT 4;", "SELECT 5;")
			}
			m := open(t, dir)
			check := func(command string, err error) {
				t.Helper()
				var c *holgut.MigrationConflict
				if !errors.Is(err, tc.want) || !errors.As(err, &c) || c.Code() != tc.code ||
					c.Version != tc.version || c.SuggestedVersion != tc.suggestion {
					t.Fatalf("%s: unexpected conflict: %v", command, err)
				}
			}
			plan, err := m.Plan(ctx)
			check("plan", err)
			if plan.Pending != nil {
				t.Fatal("conflict returned an executable plan")
			}
			_, err = m.Preflight(ctx)
			check("preflight", err)
			rows, err := m.StatusVerbose(ctx)
			if err == nil {
				err = holgut.CheckStatus(rows)
			}
			check("status", err)
			_, err = m.Up(ctx)
			check("up", err)
			// A pending hotfix does not change which applied migration can roll back.
			if tc.name != "hotfix" {
				_, err = m.Down(ctx)
				check("down", err)
				_, err = m.Redo(ctx)
				check("redo", err)
			}
			if historyRow(ctx, t, db, head) != before || !slices.Equal(events, readAudit(t, db)) ||
				tableRowCount(ctx, t, db, schema, "holgut_schema_migrations") != 1 ||
				tableRowCount(ctx, t, db, schema, "merge_test") != 0 {
				t.Fatal("conflict modified data, history or audit events")
			}
		})
	}
}

func TestPostgresConflictExcludesRecordedVersions(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	const old, head, later = "20260101000000", "20260101000001", "20260101000002"
	dir := t.TempDir()
	writeSQL(t, dir, old, "SELECT 1;", "SELECT 2;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	// A different branch shipped the next two versions and reverted the last.
	other := t.TempDir()
	writeSQL(t, other, head, "SELECT 1;", "SELECT 2;")
	writeSQL(t, other, later, "SELECT 1;", "SELECT 2;")
	branch, err := holgut.New(db, holgut.Options{MigrationsDir: other})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := branch.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := branch.Down(ctx); err != nil {
		t.Fatal(err)
	}
	writeSQL(t, dir, head, "SELECT 1;", "SELECT 2;")
	check := func(want string) {
		t.Helper()
		_, planErr := m.Plan(ctx)
		_, upErr := m.Up(ctx)
		for _, err := range []error{planErr, upErr} {
			var c *holgut.MigrationConflict
			if !errors.Is(err, holgut.ErrOutOfOrderMigration) || !errors.As(err, &c) || c.SuggestedVersion != want {
				t.Fatalf("expected suggestion %q, got %v", want, err)
			}
		}
	}
	check("") // The old migration has already been deployed and rolled back.
	writeSQL(t, dir, "20251231235959", "SELECT 3;", "SELECT 4;")
	check("20260101000003") // The later version is still reserved by the history.
}
