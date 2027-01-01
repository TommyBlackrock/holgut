package integration_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresDirectDependencies(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	other := randomSchemaName(t)
	createSchema(ctx, t, db, other)
	otherSQL := quoteIdent(other)
	_, err := db.ExecContext(ctx, `
		CREATE TABLE region(id int PRIMARY KEY);
		CREATE TABLE "Order.Items"(id int PRIMARY KEY, region_id int REFERENCES region);
		CREATE TABLE `+otherSQL+`."Order.Items"(id int PRIMARY KEY);
		CREATE TABLE `+otherSQL+`.links(
			a int CONSTRAINT "fk A" REFERENCES "Order.Items",
			b int CONSTRAINT "fk B" REFERENCES "Order.Items");
		CREATE VIEW "All Orders" AS SELECT id, region_id FROM "Order.Items";
		CREATE VIEW indirect AS SELECT id FROM "All Orders";
		CREATE MATERIALIZED VIEW `+otherSQL+`.summary AS SELECT count(*) FROM "Order.Items";
		CREATE TABLE unrelated(id int);`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270101000000", `DROP TABLE "Order.Items" CASCADE;
		ALTER TABLE `+otherSQL+`."Order.Items" DROP COLUMN id;
		TRUNCATE unrelated, missing;
		CREATE TABLE new_orders(id int);`, "DROP TABLE region;")
	var reads int
	reader := openTracedDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema), queryHook(func(query string) {
		if strings.Contains(query, "pg_catalog.pg_rewrite") {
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
	if err != nil || len(plan.Pending) != 1 || len(plan.Pending[0].Risks) != 5 || reads != 1 {
		t.Fatalf("plan=%+v reads=%d error=%v", plan, reads, err)
	}
	risks := plan.Pending[0].Risks
	want := []holgut.Dependency{
		{Kind: "foreign_key", Schema: other, Name: "links", Constraint: "fk A"},
		{Kind: "foreign_key", Schema: other, Name: "links", Constraint: "fk B"},
		{Kind: "materialized_view", Schema: other, Name: "summary"},
		{Kind: "view", Schema: schema, Name: "All Orders"},
	}
	if !slices.Equal(risks[0].Dependencies, want) || risks[0].DependenciesPartial {
		t.Fatalf("expected direct incoming dependencies only: %+v", risks[0])
	}
	for _, r := range risks[1:3] {
		if r.Dependencies == nil || len(r.Dependencies) != 0 || r.DependenciesPartial {
			t.Fatalf("expected checked, empty dependencies: %+v", r)
		}
	}
	for _, r := range risks[3:] {
		if r.Dependencies != nil {
			t.Fatalf("unexpected dependencies for missing or new table: %+v", r)
		}
	}
	report, err := m.Preflight(ctx)
	if !errors.Is(err, holgut.ErrPreflight) || !reflect.DeepEqual(plan.Pending, report.Pending) || reads != 2 {
		t.Fatalf("preflight=%+v reads=%d error=%v", report, reads, err)
	}
	if !tableExists(ctx, t, db, schema, "Order.Items") || tableExists(ctx, t, db, schema, "holgut_schema_migrations") {
		t.Fatal("preview changed the schema")
	}
}

func TestPostgresDependencyScopes(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	_, err := db.ExecContext(ctx, `
		CREATE TABLE parent(id int PRIMARY KEY) PARTITION BY RANGE (id);
		CREATE TABLE parent_a PARTITION OF parent DEFAULT;
		CREATE TABLE child(id int CONSTRAINT child_fk REFERENCES parent) PARTITION BY RANGE(id);
		CREATE TABLE child_a PARTITION OF child DEFAULT;
		CREATE TABLE staff(id int PRIMARY KEY, manager int CONSTRAINT manager_fk REFERENCES staff);
		CREATE VIEW staff_view AS SELECT * FROM staff;`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270101000000", "TRUNCATE parent, staff, staff_view;", "SELECT 1;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil || len(plan.Pending) != 1 || len(plan.Pending[0].Risks) != 3 {
		t.Fatalf("plan=%+v error=%v", plan, err)
	}
	rs := plan.Pending[0].Risks
	if !slices.Equal(rs[0].Dependencies, []holgut.Dependency{
		{Kind: "foreign_key", Schema: schema, Name: "child", Constraint: "child_fk"},
	}) || !slices.Equal(rs[1].Dependencies, []holgut.Dependency{
		{Kind: "foreign_key", Schema: schema, Name: "staff", Constraint: "manager_fk"},
		{Kind: "view", Schema: schema, Name: "staff_view"},
	}) || rs[2].Dependencies != nil {
		t.Fatalf("partition clones, self references or unsupported target: %+v", rs)
	}
}

func TestPostgresDependencyVisibility(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	private := randomSchemaName(t)
	createSchema(ctx, t, db, private)
	var superuser bool
	if err := db.QueryRowContext(ctx, "SELECT current_setting('is_superuser')::boolean").Scan(&superuser); err != nil {
		t.Fatal(err)
	}
	if !superuser {
		t.Skip("requires a test administrator to use SET ROLE")
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE items(id int PRIMARY KEY);
		CREATE TABLE inventory(id int PRIMARY KEY);
		CREATE VIEW visible_items AS SELECT * FROM items;
		CREATE VIEW `+quoteIdent(private)+`.hidden_view AS SELECT * FROM items;
		CREATE VIEW `+quoteIdent(private)+`.hidden_stock AS SELECT * FROM inventory;
		CREATE TABLE `+quoteIdent(private)+`.hidden_link(id int CONSTRAINT hidden_fk REFERENCES items);
		GRANT USAGE ON SCHEMA `+quoteIdent(schema)+` TO pg_monitor;`); err != nil {
		t.Fatal(err)
	}
	reader := openTestDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema))
	reader.SetMaxOpenConns(1)
	if _, err := reader.ExecContext(ctx, "SET ROLE pg_monitor"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270101000000", "DROP TABLE items, inventory;", "SELECT 1;")
	m, err := holgut.New(reader, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil || len(plan.Pending) != 1 || len(plan.Pending[0].Risks) != 2 {
		t.Fatalf("plan=%+v error=%v", plan, err)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	r := plan.Pending[0].Risks[0]
	if !r.DependenciesPartial || len(r.Dependencies) != 1 || r.Dependencies[0].Name != "visible_items" ||
		strings.Contains(string(data), private) || strings.Contains(string(data), "hidden_") {
		t.Fatalf("unexpected dependency visibility: %s", data)
	}
	hidden := plan.Pending[0].Risks[1]
	if !hidden.DependenciesPartial || hidden.Dependencies == nil || len(hidden.Dependencies) != 0 {
		t.Fatalf("all dependencies hidden, not absent: %+v", hidden)
	}
}
