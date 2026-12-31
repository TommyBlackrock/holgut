package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresPreflightReadOnly(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	dir := t.TempDir()
	writeMigration(t, dir)
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, ExpectedSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Preflight(ctx)
	if err != nil || plan.Preflight == nil || plan.Preflight.Role == "" || plan.Preflight.WriteIssues == nil ||
		len(plan.Preflight.WriteIssues) != 0 || plan.HasHistory || plan.UntrackedSchema || len(plan.Pending) != 1 {
		t.Fatalf("initial preflight: %+v, %v", plan, err)
	}
	if _, err := db.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	if v, err := m.DBVersion(ctx); err != nil || v != "" {
		t.Fatalf("empty version: %q, %v", v, err)
	}
	if rows, err := m.Status(ctx); err != nil || len(rows) != 1 || rows[0].Status != holgut.StatusPending {
		t.Fatalf("status: %+v, %v", rows, err)
	}
	if p, err := m.Plan(ctx); err != nil || p.Preflight != nil || len(p.Pending) != 1 {
		t.Fatalf("ordinary plan requires writes: %+v, %v", p, err)
	}
	requireWriteIssue(t, ctx, m, "read-only")
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("Up did not recheck the session: %v", err)
	}
	if tableExists(ctx, t, db, schema, "holgut_schema_migrations") || tableExists(ctx, t, db, schema, "holgut_smoke_users") {
		t.Fatal("preview or rejected Up created tables")
	}
}

func TestPostgresPreflightRejectsWrongTarget(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	var database string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []holgut.Options{
		{ExpectedDatabase: database + "_other"}, {ExpectedSchema: schema + "_other"},
	} {
		opts.AdvisoryLockID = key
		m, err := holgut.NewWithGoMigrations(db, opts, goSmokeMigrations())
		if err != nil {
			t.Fatal(err)
		}
		if p, err := m.Preflight(ctx); !errors.Is(err, holgut.ErrPreflight) || p.Pending != nil {
			t.Fatalf("unexpected target accepted: %+v, %v", p, err)
		}
		for _, run := range []func(context.Context) (holgut.Report, error){m.Up, m.Down, m.Redo} {
			if _, err := run(ctx); !errors.Is(err, holgut.ErrPreflight) {
				t.Fatalf("execution did not check target: %v", err)
			}
			assertLockAvailable(ctx, t, observer, key)
		}
	}
	if tableExists(ctx, t, db, schema, "holgut_schema_migrations") {
		t.Fatal("wrong target initialized history")
	}
}

func TestPostgresPreflightRejectsIncompatibleHistory(t *testing.T) {
	for _, tc := range []struct{ name, change, issue string }{
		{"column", "ALTER COLUMN checksum TYPE text", "checksum"},
		{"additional required column", "ADD COLUMN actor text NOT NULL", "actor"},
		{"version key", "DROP CONSTRAINT holgut_schema_migrations_pkey", "unique key"},
		{"nullability", "ALTER COLUMN applied_at SET NOT NULL", "applied_at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, db, schema := isolatedPostgres(t)
			if _, err := postgres.NewStore(db, postgres.Target{}).Prepare(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_schema_migrations "+tc.change); err != nil {
				t.Fatal(err)
			}
			migrations := goSmokeMigrations()
			migrations[0].Up = func(context.Context, *sql.Tx) error {
				t.Fatal("ran migration against invalid history")
				return nil
			}
			m, err := holgut.NewWithGoMigrations(db, holgut.Options{}, migrations)
			if err != nil {
				t.Fatal(err)
			}
			requireWriteIssue(t, ctx, m, tc.issue)
			if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrPreflight) {
				t.Fatalf("expected rejection before execution, got %v", err)
			}
			if n := tableRowCount(ctx, t, db, schema, "holgut_schema_migrations"); n != 0 {
				t.Fatalf("unexpected history entries: %d", n)
			}
		})
	}
}

func requireWriteIssue(t *testing.T, ctx context.Context, m *holgut.Migrator, want string) {
	t.Helper()
	p, err := m.Preflight(ctx)
	if !errors.Is(err, holgut.ErrPreflight) || p.Preflight == nil ||
		!strings.Contains(strings.Join(p.Preflight.WriteIssues, "; "), want) {
		t.Fatalf("expected preflight issue %q, got %+v, %v", want, p.Preflight, err)
	}
}

func TestPostgresPreflightRestrictedRole(t *testing.T) {
	ctx, admin, _ := isolatedPostgres(t)
	admin.SetMaxOpenConns(1)
	var superuser bool
	if err := admin.QueryRowContext(ctx, "SELECT current_setting('is_superuser')::boolean").Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if !superuser {
		t.Skip("requires a test administrator to create a temporary NOLOGIN role")
	}
	exec := func(query string) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	role := quoteIdent(randomSchemaName(t))
	exec("CREATE ROLE " + role + " NOLOGIN")
	t.Cleanup(func() {
		// The test schema and all its grants are dropped before this role.
		if _, err := admin.ExecContext(context.Background(), "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	schema := randomSchemaName(t)
	createSchema(ctx, t, admin, schema)
	exec("SET search_path TO " + quoteIdent(schema))
	exec("GRANT USAGE ON SCHEMA " + quoteIdent(schema) + " TO " + role)
	db := openTestDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema))
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "SET ROLE "+role); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20261231000001", "SELECT 1;", "SELECT 2;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, ExpectedSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	requireWriteIssue(t, ctx, m, "CREATE")
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrPreflight) || tableExists(ctx, t, admin, schema, "holgut_schema_migrations") {
		t.Fatalf("missing CREATE: %v", err)
	}
	if _, err := postgres.NewStore(admin, postgres.Target{Schema: schema}).Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = m.Preflight(ctx)
	assertSQLState(t, err, "42501")
	exec("GRANT SELECT ON holgut_schema_migrations TO " + role)
	if _, err := m.Plan(ctx); err != nil {
		t.Fatal(err)
	}
	requireWriteIssue(t, ctx, m, "INSERT")
	exec("GRANT INSERT ON holgut_schema_migrations TO " + role)
	requireWriteIssue(t, ctx, m, "UPDATE")
	exec("GRANT UPDATE ON holgut_schema_migrations TO " + role)
	requireWriteIssue(t, ctx, m, "migration events")
	// A4 installations have history but no audit table yet. Simulate the
	// upgrade without changing any of the rows or grants on the history table.
	exec("ALTER TABLE holgut_migration_events RENAME TO archived_events")
	requireWriteIssue(t, ctx, m, "CREATE")
	if _, err := m.StatusVerbose(ctx); err != nil {
		t.Fatalf("read-only status on old history: %v", err)
	}
	exec("ALTER TABLE archived_events RENAME TO holgut_migration_events")
	exec("GRANT SELECT, INSERT ON holgut_migration_events TO " + role)
	exec("ALTER TABLE holgut_migration_events DROP COLUMN no_transaction")
	if _, err := m.Preflight(ctx); err != nil {
		t.Fatal(err)
	}
	idxDir := t.TempDir()
	indexMigration(t, idxDir, "CREATE INDEX CONCURRENTLY ix_items ON items(id)", "DROP INDEX CONCURRENTLY ix_items")
	idxMigrator := indexMigrator(t, db, idxDir)
	requireWriteIssue(t, ctx, idxMigrator, "upgrade the A5")
	if _, err := idxMigrator.Up(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("NoTransaction without journal upgrade: %v", err)
	}
	exec("REVOKE UPDATE ON holgut_schema_migrations FROM " + role)
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("did not recheck revoked UPDATE: %v", err)
	}
	exec("GRANT UPDATE ON holgut_schema_migrations TO " + role)
	if report, err := m.Up(ctx); err != nil || len(report.Applied) != 1 {
		t.Fatalf("existing history should not need CREATE or ownership: %+v, %v", report, err)
	}
	exec("ALTER TABLE holgut_schema_migrations ENABLE ROW LEVEL SECURITY")
	if _, err := m.Preflight(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("preflight trusted filtered history: %v", err)
	}
	if _, err := m.Down(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("Down trusted filtered history: %v", err)
	}
}

func TestPostgresPreflightPinsHistoryAcrossSearchPathChanges(t *testing.T) {
	ctx, db, other := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	if _, err := postgres.NewStore(db, postgres.Target{Schema: other}).Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	target := randomSchemaName(t) + `"Quoted`
	createSchema(ctx, t, db, target)
	if _, err := db.ExecContext(ctx, "SET search_path TO "+quoteIdent(target)+", "+quoteIdent(other)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	changePath := "SET LOCAL search_path TO " + quoteIdent(other) + ";"
	writeSQL(t, dir, "20261231000001", changePath, changePath)
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, ExpectedSchema: target})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := m.Preflight(ctx); err != nil || p.Schema != target || p.HasHistory {
		t.Fatalf("preflight used the second schema: %+v, %v", p, err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := m.DBVersion(ctx); err != nil || v != "20261231000001" {
		t.Fatalf("applied version in target: %q, %v", v, err)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := m.DBVersion(ctx); err != nil || v != "" {
		t.Fatalf("version after rollback: %q, %v", v, err)
	}
	if n := tableRowCount(ctx, t, db, other, "holgut_schema_migrations"); n != 0 {
		t.Fatalf("migration redirected %d history rows", n)
	}
	if n := tableRowCount(ctx, t, db, other, "holgut_migration_events"); n != 0 {
		t.Fatalf("migration redirected %d audit rows", n)
	}
	if n := tableRowCount(ctx, t, db, target, "holgut_migration_events"); n != 4 {
		t.Fatalf("audit rows in target: %d", n)
	}
}

func TestPostgresPreflightNoUsableSchema(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	m, err := holgut.New(db, holgut.Options{MigrationsDir: t.TempDir(), ExpectedSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "SET search_path TO ''"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Preflight(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("preflight with empty path: %v", err)
	}
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("up with empty path: %v", err)
	}
}
