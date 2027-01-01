package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresPlanReadOnly(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	const first = "20261231000001"
	const next = "20261231000002"
	writeSQL(t, dir, first, "CREATE TABLE entries(id int); INSERT INTO entries VALUES(1); DELETE FROM entries;", "DROP TABLE entries;")
	writeSQL(t, dir, next, "INSERT INTO entries VALUES(2);", "TRUNCATE entries;")
	opts := holgut.Options{MigrationsDir: dir}
	var queries []string
	reader := openTracedDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema), queryHook(func(query string) {
		queries = append(queries, strings.ToLower(strings.TrimSpace(query)))
	}))
	reader.SetMaxOpenConns(1)
	if _, err := reader.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(reader, opts)
	if err != nil {
		t.Fatal(err)
	}
	queries = nil
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Database == "" || plan.Schema != schema || !slices.Contains(plan.SearchPath, schema) ||
		plan.HasHistory || plan.UntrackedSchema || plan.CurrentVersion != "" || plan.TargetVersion != next ||
		len(plan.Pending) != 2 || plan.Pending[0].Version != first || plan.Pending[1].Version != next {
		t.Fatalf("unexpected initial plan: %+v", plan)
	}
	if len(plan.Pending[0].Findings) != 1 || plan.Pending[0].Findings[0].Code != "HG006_DELETE_WITHOUT_WHERE" ||
		plan.Pending[0].Findings[0].Direction != "up" || len(plan.Pending[1].Findings) != 0 {
		t.Fatalf("expected only pending Up findings: %+v", plan.Pending)
	}
	if tableExists(ctx, t, db, schema, "entries") || tableExists(ctx, t, db, schema, "holgut_schema_migrations") {
		t.Fatal("preview created tables")
	}

	writer, err := holgut.New(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	report, err := writer.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertVersions(t, "real up", report.Applied, []string{first, next})
	for i, step := range plan.Pending {
		if step.Checksum != report.Applied[i].Checksum {
			t.Fatalf("checksum changed for %s", step.Version)
		}
	}

	before := historyRow(ctx, t, db, next)
	plan, err = m.Plan(ctx)
	if err != nil || !plan.HasHistory || plan.CurrentVersion != next || plan.TargetVersion != next ||
		plan.Pending == nil || len(plan.Pending) != 0 {
		t.Fatalf("after Up: %+v, %v", plan, err)
	}
	if historyRow(ctx, t, db, next) != before || tableRowCount(ctx, t, db, schema, "entries") != 1 {
		t.Fatal("preview changed migration state")
	}
	var statsQueries int
	for _, query := range queries {
		switch {
		case strings.HasPrefix(query, "begin") && strings.Contains(query, "read only") && strings.Contains(query, "repeatable read"):
		case strings.HasPrefix(query, "select pg_catalog.current_database()"):
		case strings.HasPrefix(query, "select version, name, status, checksum"):
		case strings.HasPrefix(query, "with targets as ("):
			statsQueries++
			if !strings.Contains(query, "pg_catalog.pg_class") || !strings.Contains(query, "pg_catalog.pg_depend") ||
				!strings.Contains(query, "pg_catalog.pg_constraint") || strings.Contains(query, "count(*)") {
				t.Errorf("expected a single catalog read for estimates and dependencies: %s", query)
			}
		case strings.HasPrefix(query, "select run_id,command,migration_version"):
		case query == "rollback":
		default:
			t.Errorf("unexpected statement in preview: %s", query)
		}
	}
	if len(queries) != 9 || statsQueries != 1 {
		t.Fatalf("expected two snapshots and one pending-only statistics read, got %d statements, %d estimates", len(queries), statsQueries)
	}

	// New pending work is checked again, not cached from the previous plan.
	writeSQL(t, dir, "20261231000003", "SELECT 'must_not_be_in_plan'; COMMIT;", "SELECT 1;")
	blocked, err := m.Plan(ctx)
	if !errors.Is(err, holgut.ErrTransactionControl) || len(blocked.Pending) != 1 ||
		len(blocked.Pending[0].Findings) != 1 || blocked.Pending[0].Findings[0].Code != "HG010_TRANSACTION_CONTROL" {
		t.Fatalf("blocked plan: %+v, %v", blocked, err)
	}
	data, err := json.Marshal(blocked)
	if err != nil || strings.Contains(string(data), "must_not_be_in_plan") {
		t.Fatalf("unsafe JSON: %s, %v", data, err)
	}
	if _, err := writer.Up(ctx); !errors.Is(err, holgut.ErrTransactionControl) {
		t.Fatalf("Up did not recheck new pending migration: %v", err)
	}
}

func TestPostgresPlanQueryCountDoesNotGrowWithHistory(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	opts := holgut.Options{MigrationsDir: dir}
	writer, err := holgut.New(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	var queries int
	dsn := dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema)
	reader, err := holgut.New(openTracedDB(ctx, t, dsn, queryHook(func(string) { queries++ })), opts)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var previous, baseline int
	for _, n := range []int{1, 100} {
		var version string
		for i := previous; i < n; i++ {
			version = start.Add(time.Duration(i) * time.Second).Format("20060102150405")
			writeSQL(t, dir, version, "SELECT 1;", "SELECT 2;")
		}
		if r, err := writer.Up(ctx); err != nil || len(r.Applied) != n-previous {
			t.Fatalf("seed %d versions: applied=%d err=%v", n, len(r.Applied), err)
		}
		queries = 0
		plan, err := reader.Plan(ctx)
		if err != nil || len(plan.Pending) != 0 || plan.CurrentVersion != version {
			t.Fatalf("plan with %d versions: current=%q pending=%d err=%v", n, plan.CurrentVersion, len(plan.Pending), err)
		}
		if previous == 0 {
			baseline = queries
		}
		if queries == 0 || queries != baseline {
			t.Fatalf("plan with %d versions: got %d queries, baseline %d", n, queries, baseline)
		}
		t.Logf("applied versions: %d, queries: %d", n, queries)
		previous = n
	}
}

func TestPostgresPlanSearchPath(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	other := randomSchemaName(t)
	createSchema(ctx, t, db, other)
	dir := t.TempDir()
	writeSQL(t, dir, "20261231000001", "CREATE TABLE entries(id int);", "DROP TABLE entries;")
	opts := holgut.Options{MigrationsDir: dir}
	m, err := holgut.New(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}

	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "SET search_path TO "+quoteIdent(other)+", "+quoteIdent(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE existing (id int)"); err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil || plan.Schema != other || !plan.UntrackedSchema || plan.HasHistory || len(plan.Pending) != 1 {
		t.Fatalf("must not fall through to history in second schema: %+v, %v", plan, err)
	}
	if tableExists(ctx, t, db, other, "holgut_schema_migrations") {
		t.Fatal("preview created history in first schema")
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if !tableExists(ctx, t, db, other, "entries") {
		t.Fatal("Up did not target the previewed schema")
	}
	plan, err = m.Plan(ctx)
	if err != nil || plan.Schema != other || plan.UntrackedSchema || !plan.HasHistory || len(plan.Pending) != 0 {
		t.Fatalf("two histories: %+v, %v", plan, err)
	}

	if _, err := db.ExecContext(ctx, "SET search_path TO ''"); err != nil {
		t.Fatal(err)
	}
	if plan, err := m.Plan(ctx); err == nil || plan.Pending != nil {
		t.Fatalf("empty search_path returned a plan: %+v, %v", plan, err)
	}
}

func TestPostgresPlanGoNeverCallsCallbacks(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	callback := func(context.Context, *sql.Tx) error {
		t.Fatal("Plan executed a Go callback")
		return nil
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{}, []holgut.GoMigration{{
		Version: goSmokeVersion, Name: "go_step", Up: callback, Down: callback,
	}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil || len(plan.Pending) != 1 || plan.Pending[0].Type != holgut.MigrationTypeGo ||
		plan.Pending[0].RiskLevel != "unknown" || len(plan.Pending[0].Risks) != 0 ||
		tableExists(ctx, t, db, schema, "holgut_schema_migrations") {
		t.Fatalf("Go plan: %+v, %v", plan, err)
	}
}

func TestPostgresPlanRejectsBrokenHistory(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	if _, err := db.ExecContext(ctx, "CREATE TABLE holgut_schema_migrations (version text)"); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(db, holgut.Options{MigrationsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42703" || plan.Pending != nil {
		t.Fatalf("expected missing-column error, got plan %+v, %v", plan, err)
	}
}

func TestPostgresPlanChecksAppliedChecksum(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	dir := t.TempDir()
	const version = "20261231000001"
	writeSQL(t, dir, version, "SELECT 1;", "SELECT 2;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	before := historyRow(ctx, t, db, version)
	writeSQL(t, dir, version, "SELECT 3;", "SELECT 2;")
	plan, err := m.Plan(ctx)
	if !errors.Is(err, holgut.ErrChangedMigration) || plan.Pending != nil {
		t.Fatalf("expected checksum error, got plan %+v, %v", plan, err)
	}
	if historyRow(ctx, t, db, version) != before {
		t.Fatal("checksum conflict changed migration history")
	}
}
