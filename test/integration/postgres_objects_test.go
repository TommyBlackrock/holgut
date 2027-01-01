package integration_test

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func assertObjectChecks(t *testing.T, plan holgut.Plan, want ...string) []holgut.OperationRisk {
	t.Helper()
	var risks []holgut.OperationRisk
	for _, step := range plan.Pending {
		risks = append(risks, step.Risks...)
	}
	if len(risks) != len(want) {
		t.Fatalf("got %d risks, want %d", len(risks), len(want))
	}
	for i, r := range risks {
		if c := r.ObjectCheck; c == nil || c.Status != want[i] || c.Message == "" {
			t.Fatalf("risk %d (%s %s.%s): check=%+v, want %s", i, r.Operation, r.Schema, r.Table, c, want[i])
		}
	}
	return risks
}

func TestPostgresObjectChecks(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE items(id int);
		CREATE VIEW item_view AS SELECT * FROM items;
		CREATE INDEX "Items.ID" ON items(id);`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270102000001", `CREATE TABLE items(id int);
		CREATE TABLE IF NOT EXISTS items(id int);
		DROP TABLE absent;
		DROP TABLE IF EXISTS absent;
		ALTER TABLE absent ADD COLUMN IF NOT EXISTS c int;
		ALTER TABLE IF EXISTS absent ADD COLUMN c int;
		CREATE INDEX IF NOT EXISTS ix_absent ON absent(id);
		CREATE INDEX "Items.ID" ON items(id);
		CREATE UNIQUE INDEX IF NOT EXISTS "Items.ID" ON items(id);
		CREATE INDEX item_view ON items(id);
		DROP TABLE IF EXISTS item_view;
		CREATE INDEX ON items(id);
		CREATE TABLE missing_schema.t(id int);`, "DROP TABLE items;")
	var reads int
	reader := openTracedDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema), queryHook(func(q string) {
		if strings.Contains(q, "pg_catalog.jsonb_to_recordset") {
			reads++
		}
	}))
	reader.SetMaxOpenConns(1)
	if _, err := reader.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(reader, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil || reads != 1 {
		t.Fatalf("plan read %d catalogs: %v", reads, err)
	}
	rs := assertObjectChecks(t, plan, "name_taken", "guarded", "missing", "guarded",
		"missing", "guarded", "missing", "name_taken", "guarded", "name_taken", "wrong_kind", "present", "missing_schema")
	if rs[7].IndexName != "Items.ID" || rs[8].Guard != "IF NOT EXISTS" || rs[4].Guard != "" {
		t.Fatal("wrong name or guard")
	}
	report, err := m.Preflight(ctx)
	if !errors.Is(err, holgut.ErrPreflight) || reads != 2 || !reflect.DeepEqual(report.Pending, plan.Pending) {
		t.Fatalf("read-only preflight lost the plan: reads=%d, error=%v", reads, err)
	}
	if tableExists(ctx, t, db, schema, "holgut_schema_migrations") || !tableExists(ctx, t, db, schema, "items") {
		t.Fatal("preview modified the schema")
	}
}

func TestPostgresObjectChecksInPlanOrder(t *testing.T) {
	ctx, db, first := isolatedPostgres(t)
	other := randomSchemaName(t)
	createSchema(ctx, t, db, other)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "SET search_path TO "+quoteIdent(first)+","+quoteIdent(other)+`;
		CREATE TABLE `+quoteIdent(other)+`.items(id int);
		CREATE INDEX ix ON `+quoteIdent(other)+`.items(id);
		INSERT INTO `+quoteIdent(other)+`.items VALUES(1);
		ANALYZE `+quoteIdent(other)+`.items;`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270102000001", `CREATE INDEX ix ON items(id);
		CREATE TABLE items(id int);`, "DROP TABLE items;")
	writeSQL(t, dir, "20270102000002", `ALTER TABLE items ADD COLUMN price int;
		CREATE INDEX ix ON items(id);
		CREATE INDEX IF NOT EXISTS ix ON items(id);
		DROP TABLE items;
		ALTER TABLE items ADD COLUMN c int;
		CREATE TABLE `+quoteIdent(first)+`.items(id int);
		CREATE INDEX ix ON items(id);`, "SELECT 1;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rs := assertObjectChecks(t, plan, "name_taken", "available", "present", "available", "guarded",
		"present", "present", "available", "available")
	if rs[0].Schema != other || rs[1].Schema != first || rs[2].Schema != first || !rs[2].ObjectCheck.Planned ||
		rs[2].EstimatedRows != nil || rs[2].Dependencies != nil || rs[6].Schema != other ||
		rs[6].EstimatedRows == nil || *rs[6].EstimatedRows != 1 || !rs[6].ObjectCheck.Planned {
		t.Fatalf("incorrect search path projection: %+v", rs)
	}
	if tableExists(ctx, t, db, first, "items") || tableRowCount(ctx, t, db, other, "items") != 1 {
		t.Fatal("preview applied pending DDL")
	}
}

func TestPostgresObjectChecksReuseIndexName(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE items(id int);
		CREATE INDEX ix_items ON items(id);
		INSERT INTO items VALUES(1); ANALYZE items;`); err != nil {
		t.Fatal(err)
	}
	oid, valid := readIndex(t, ctx, db)
	if !valid {
		t.Fatal("expected a valid index")
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20261231065959", "DROP TABLE items; CREATE TABLE items(id int);", "SELECT 1;")
	indexMigration(t, dir, "CREATE INDEX CONCURRENTLY ix_items ON items(id)", "DROP INDEX CONCURRENTLY ix_items")
	m := indexMigrator(t, db, dir)
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rs := assertObjectChecks(t, plan, "present", "available", "available")
	if rs[0].EstimatedRows == nil || rs[2].EstimatedRows != nil || !rs[2].ObjectCheck.Planned ||
		rs[2].IndexName != "ix_items" || !plan.Pending[1].NoTransaction {
		t.Fatalf("unexpected projection: %+v", rs)
	}
	if after, ok := readIndex(t, ctx, db); !ok || after != oid {
		t.Fatal("preview modified the index")
	}
}

func TestPostgresObjectChecksRestrictedRole(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	var superuser bool
	if err := db.QueryRowContext(ctx, "SELECT current_setting('is_superuser')::boolean").Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if !superuser {
		t.Skip("requires a test administrator to use SET ROLE")
	}
	hidden := randomSchemaName(t)
	createSchema(ctx, t, db, hidden)
	if _, err := db.ExecContext(ctx, `CREATE TABLE items(id int);
		CREATE TABLE `+quoteIdent(hidden)+`.secret(id int);
		GRANT USAGE ON SCHEMA `+quoteIdent(schema)+` TO pg_monitor;`); err != nil {
		t.Fatal(err)
	}
	reader := openTestDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema))
	reader.SetMaxOpenConns(1)
	if _, err := reader.ExecContext(ctx, "SET ROLE pg_monitor"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270102000001", `ALTER TABLE items ADD x int;
		DROP TABLE absent;
		CREATE TABLE IF NOT EXISTS items(id int);
		CREATE INDEX ix ON items(id);
		DROP TABLE IF EXISTS `+quoteIdent(hidden)+`.secret, `+quoteIdent(hidden)+`.absent;`, "SELECT 1;")
	m, err := holgut.New(reader, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rs := assertObjectChecks(t, plan, "permission_denied", "missing", "permission_denied",
		"permission_denied", "permission_denied", "permission_denied")
	if *rs[4].ObjectCheck != *rs[5].ObjectCheck || rs[4].Dependencies != nil || rs[4].Statistics != "not_visible" {
		t.Fatal("schema without USAGE disclosed relation metadata")
	}
}
