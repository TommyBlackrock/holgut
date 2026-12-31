package integration_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresPlanRisk(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `CREATE TABLE "Order.Items"(id integer);
		INSERT INTO "Order.Items" SELECT generate_series(1,100);
		ANALYZE "Order.Items"; SET default_transaction_read_only = on`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270101000000", `ALTER TABLE "Order.Items" ALTER COLUMN id TYPE bigint; -- private_sql`, `DROP TABLE "Order.Items";`)
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Pending) != 1 || len(plan.Pending[0].Risks) != 1 || plan.Pending[0].RiskLevel != "high" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	r := plan.Pending[0].Risks[0]
	if r.Schema != schema || r.Table != "Order.Items" || r.EstimatedBytes == nil || *r.EstimatedBytes <= 0 ||
		r.EstimatedRows == nil || *r.EstimatedRows != 100 || r.Line != 2 || r.Recommendation == "" {
		t.Fatalf("unexpected risk: %+v", r)
	}
	check, err := m.Preflight(ctx)
	if !errors.Is(err, holgut.ErrPreflight) || !reflect.DeepEqual(check.Pending, plan.Pending) {
		t.Fatalf("read-only preflight must retain the same risks: %+v, %v", check, err)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"risk_level":"high"`, `"estimated_rows":100`, `"lock_mode":"ACCESS EXCLUSIVE"`, `"rewrite":"possible"`} {
		if !strings.Contains(string(data), part) {
			t.Errorf("missing %s in %s", part, data)
		}
	}
	if strings.Contains(string(data), "private_sql") || strings.Contains(string(data), "DROP TABLE") ||
		tableExists(ctx, t, db, schema, "holgut_schema_migrations") {
		t.Fatal("preview disclosed SQL, evaluated Down or created migration history")
	}
	var typ string
	if err := db.QueryRowContext(ctx, `SELECT pg_typeof(id)::text FROM "Order.Items" LIMIT 1`).Scan(&typ); err != nil || typ != "integer" {
		t.Fatalf("preview changed the table: %s, %v", typ, err)
	}
}

func TestPostgresMigrationRiskSearchPath(t *testing.T) {
	ctx, db, first := isolatedPostgres(t)
	other := randomSchemaName(t)
	createSchema(ctx, t, db, other)
	db.SetMaxOpenConns(1)
	_, err := db.ExecContext(ctx, `SET search_path TO `+quoteIdent(first)+","+quoteIdent(other)+`;
		CREATE TABLE items(id integer);
		ANALYZE items;
		CREATE TABLE `+quoteIdent(other)+`.items AS SELECT 1 AS id;
		ANALYZE `+quoteIdent(other)+`.items;
		CREATE TABLE fresh(id bigint);
		CREATE TABLE parent(id bigint) PARTITION BY RANGE (id);
		CREATE VIEW item_view AS SELECT * FROM items;`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270101000000", `TRUNCATE items, `+quoteIdent(other)+`.items, fresh, parent, missing, item_view;`, "SELECT 1;")
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil || len(plan.Pending) != 1 || len(plan.Pending[0].Risks) != 6 {
		t.Fatalf("%+v %v", plan, err)
	}
	rs := plan.Pending[0].Risks
	if rs[0].Schema != first || rs[1].Schema != other || rs[0].EstimatedRows == nil || *rs[0].EstimatedRows != 0 ||
		rs[1].EstimatedRows == nil || *rs[1].EstimatedRows != 1 {
		t.Fatalf("wrong relation resolved: %+v", rs)
	}
	for i, want := range []string{"unknown", "partitioned_or_inherited", "not_visible", "unsupported"} {
		r := rs[i+2]
		if r.Statistics != want || r.EstimatedRows != nil || r.EstimatedBytes != nil || r.Level != "critical" {
			t.Errorf("misleading estimate: %+v, want %s", r, want)
		}
	}
}

func TestPostgresMigrationRiskOneQueryForPendingTables(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	writeSQL(t, dir, "20270101000000", "CREATE TABLE customers(id int);", "DROP TABLE customers;")
	writer, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var stats int
	reader := openTracedDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema), queryHook(func(q string) {
		if strings.Contains(q, "pg_catalog.jsonb_to_recordset") {
			stats++
		}
	}))
	m, err := holgut.New(reader, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	writeSQL(t, dir, "20270101000001", "UPDATE customers SET id=1 WHERE id=2;", "TRUNCATE customers;")
	writeSQL(t, dir, "20270101000002", "DELETE FROM customers; DROP TABLE missing;", "SELECT 1;")
	plan, err := m.Plan(ctx)
	if err != nil || stats != 1 || len(plan.Pending) != 2 || len(plan.Pending[0].Risks) != 1 || len(plan.Pending[1].Risks) != 2 ||
		plan.Pending[0].RiskLevel != "medium" || plan.Pending[1].RiskLevel != "critical" {
		t.Fatalf("stats=%d plan=%+v err=%v", stats, plan, err)
	}
}
