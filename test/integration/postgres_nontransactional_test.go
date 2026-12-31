package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

const indexVersion = "20261231070000"

func indexMigration(t *testing.T, dir, up, down string) {
	t.Helper()
	body := "-- +holgut NoTransaction\n-- +holgut Up\n" + up + "\n-- +holgut Down\n" + down
	if err := os.WriteFile(filepath.Join(dir, indexVersion+"_index.sql"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func indexMigrator(t *testing.T, db *sql.DB, dir string) *holgut.Migrator {
	t.Helper()
	db.SetMaxOpenConns(1)
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func readIndex(t *testing.T, ctx context.Context, db *sql.DB) (oid int64, valid bool) {
	t.Helper()
	err := db.QueryRowContext(ctx, `SELECT indexrelid, indisvalid AND indisready AND indislive
		FROM pg_index WHERE indexrelid = to_regclass('ix_items')`).Scan(&oid, &valid)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return oid, valid
}

func TestPostgresConcurrentIndexLifecycle(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	const base = "20261231065959"
	writeSQL(t, dir, base, "CREATE TABLE items(id int, category int)", "DROP TABLE items")
	indexMigration(t, dir, "CREATE INDEX CONCURRENTLY ix_items ON "+schema+".items (category, id);",
		"DROP INDEX CONCURRENTLY "+schema+".ix_items;")
	m := indexMigrator(t, db, dir)
	stale, err := holgut.New(db, holgut.Options{MigrationsDir: dir, ResumeRunID: "wrong-target"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stale.Up(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) ||
		tableExists(ctx, t, db, schema, "holgut_schema_migrations") || tableExists(ctx, t, db, schema, "holgut_migration_events") {
		t.Fatalf("stale resume bootstrapped the wrong target: %v", err)
	}
	plan, err := m.Preflight(ctx)
	if err != nil || len(plan.Pending) != 2 || plan.Pending[0].NoTransaction || !plan.Pending[1].NoTransaction ||
		tableExists(ctx, t, db, schema, "items") {
		t.Fatalf("preflight = %+v, %v", plan, err)
	}
	report, err := m.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertVersions(t, "mixed up", report.Applied, []string{base, indexVersion})
	first, valid := readIndex(t, ctx, db)
	if !valid || !report.Applied[1].NoTransaction {
		t.Fatalf("invalid index or missing execution mode: %+v", report)
	}
	if again, err := m.Up(ctx); err != nil || len(again.Applied) != 0 {
		t.Fatalf("repeat up: %+v, %v", again, err)
	}
	if _, err := m.Redo(ctx); err != nil {
		t.Fatal(err)
	}
	if oid, ok := readIndex(t, ctx, db); oid == first || !ok {
		t.Fatal("redo did not rebuild the index")
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if oid, _ := readIndex(t, ctx, db); oid != 0 {
		t.Fatal("down left an index")
	}
	if version, err := m.DBVersion(ctx); err != nil || version != base {
		t.Fatalf("version=%q, %v", version, err)
	}
	events := readAudit(t, db)
	if len(events) != 10 || events[4].Direction != "down" || events[6].Direction != "up" ||
		events[4].RunID != events[7].RunID || events[9].After != base {
		t.Fatalf("events = %+v", events)
	}
}

func TestPostgresConcurrentIndexLockTimeout(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	indexMigration(t, dir, "CREATE INDEX CONCURRENTLY ix_items ON items(id)", "DROP INDEX CONCURRENTLY ix_items")
	m := indexMigrator(t, db, dir)
	if _, err := db.ExecContext(ctx, "CREATE TABLE items(id int); SET lock_timeout = '150ms'"); err != nil {
		t.Fatal(err)
	}
	other := openTestDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema))
	tx, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE items IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	_, err = m.Up(ctx)
	assertSQLState(t, err, "55P03")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if oid, _ := readIndex(t, ctx, db); oid != 0 {
		t.Fatal("unexpected index after lock timeout")
	}
	assertMigrationState(ctx, t, m, indexVersion, holgut.StatusFailed, "")
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, valid := readIndex(t, ctx, db); !valid {
		t.Fatal("retry did not produce a valid index")
	}
}

func TestPostgresConcurrentIndexInvalidRetry(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	dir := t.TempDir()
	if _, err := db.ExecContext(ctx, "CREATE TABLE items(id int); INSERT INTO items VALUES (1),(1)"); err != nil {
		t.Fatal(err)
	}
	indexMigration(t, dir, "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS ix_items ON items(id)",
		"DROP INDEX CONCURRENTLY IF EXISTS ix_items")
	m := indexMigrator(t, db, dir)
	_, err := m.Up(ctx)
	assertSQLState(t, err, "23505")
	oid, valid := readIndex(t, ctx, db)
	if valid || oid == 0 || !errors.Is(err, holgut.ErrIndexInvalid) {
		t.Fatalf("expected invalid index after failed build: %v", err)
	}
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrIndexInvalid) {
		t.Fatalf("invalid index was accepted: %v", err)
	}
	if got, _ := readIndex(t, ctx, db); got != oid {
		t.Fatal("retry replaced an invalid index")
	}
	assertMigrationState(ctx, t, m, indexVersion, holgut.StatusFailed, "")
	// Only an operator can remove the failed build and fix the data.
	if _, err := db.ExecContext(ctx, "DROP INDEX ix_items; TRUNCATE items; INSERT INTO items VALUES (1),(2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	assertMigrationState(ctx, t, m, indexVersion, holgut.StatusApplied, indexVersion)
}

func TestPostgresConcurrentIndexRecovery(t *testing.T) {
	for _, down := range []bool{false, true} {
		command := "up"
		if down {
			command = "down"
		}
		t.Run(command, func(t *testing.T) {
			ctx, db, _ := isolatedPostgres(t)
			dir := t.TempDir()
			indexMigration(t, dir, "CREATE INDEX CONCURRENTLY ix_items ON items(id)", "DROP INDEX CONCURRENTLY ix_items")
			m := indexMigrator(t, db, dir)
			if _, err := postgres.NewStore(db, postgres.Target{}).Prepare(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "CREATE TABLE items(id int)"); err != nil {
				t.Fatal(err)
			}
			run := m.Up
			if down {
				if _, err := m.Up(ctx); err != nil {
					t.Fatal(err)
				}
				run = m.Down
			}
			if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_migration_events ADD CONSTRAINT reject_success CHECK (result <> 'succeeded') NOT VALID"); err != nil {
				t.Fatal(err)
			}
			report, err := run(ctx)
			assertSQLState(t, err, "23514")
			if !errors.Is(err, holgut.ErrOutcomeUnknown) || len(report.Applied)+len(report.RolledBack) != 0 {
				t.Fatalf("metadata loss: %+v %v", report, err)
			}
			oid, valid := readIndex(t, ctx, db)
			if down && oid != 0 || !down && !valid {
				t.Fatal("unexpected physical state")
			}
			if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_migration_events DROP CONSTRAINT reject_success"); err != nil {
				t.Fatal(err)
			}
			for _, op := range []func(context.Context) (holgut.Report, error){m.Up, m.Down, m.Redo} {
				if _, err := op(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) {
					t.Fatalf("silent retry: %v", err)
				}
			}
			events := readAudit(t, db)
			last := events[len(events)-1]
			if last.Result != "started" || last.RunID != report.RunID {
				t.Fatalf("unexpected events: %+v", events)
			}
			resume, err := holgut.New(db, holgut.Options{MigrationsDir: dir, ResumeRunID: report.RunID})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Plan(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) {
				t.Fatalf("preview ignored unresolved DDL: %v", err)
			}
			if _, err := resume.Redo(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) {
				t.Fatalf("redo accepted for recovery: %v", err)
			}
			writeSQL(t, dir, "20261231070001", "COMMIT", "SELECT 2")
			run = resume.Up
			want := indexVersion
			if down {
				run = resume.Down
				want = ""
			}
			if _, err := run(ctx); err != nil {
				t.Fatal(err)
			}
			if got, _ := readIndex(t, ctx, db); got != oid {
				t.Fatal("replayed DDL during recovery")
			}
			if version, err := m.DBVersion(ctx); err != nil || version != want {
				t.Fatalf("recovered version=%q: %v", version, err)
			}
			closed := readAudit(t, db)
			final := closed[len(closed)-1]
			if len(closed) != len(events)+1 || final.Result != "succeeded" || final.RunID != report.RunID ||
				!final.NoTransaction || final.Role == "" || final.Actor == "" || final.Attempt != last.Attempt {
				t.Fatalf("invalid terminal event: %+v", final)
			}
			if _, err := run(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) {
				t.Fatalf("reused a stale resume ID: %v", err)
			}
		})
	}
}

func TestPostgresConcurrentIndexMismatch(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	dir := t.TempDir()
	m := indexMigrator(t, db, dir)
	indexMigration(t, dir, "CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_items ON items(id)", "DROP INDEX CONCURRENTLY ix_items")
	if _, err := db.ExecContext(ctx, "CREATE TABLE items(id int, category int); CREATE TABLE other(id int)"); err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"CREATE INDEX ix_items ON other(id)",
		"CREATE INDEX ix_items ON items(category)",
		"CREATE UNIQUE INDEX ix_items ON items(id)",
		"CREATE INDEX ix_items ON items(id DESC)",
		"CREATE INDEX ix_items ON items(id) WHERE id>0",
	} {
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrIndexMismatch) {
			t.Fatalf("accepted %q: %v", ddl, err)
		}
		if _, err := db.ExecContext(ctx, "DROP INDEX ix_items"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "DROP INDEX ix_items; CREATE INDEX ix_items ON items(category)"); err != nil {
		t.Fatal(err)
	}
	before, _ := readIndex(t, ctx, db)
	if _, err := m.Down(ctx); !errors.Is(err, holgut.ErrIndexMismatch) {
		t.Fatalf("unsafe down: %v", err)
	}
	if after, _ := readIndex(t, ctx, db); after != before || after == 0 {
		t.Fatal("down replaced a foreign definition")
	}
	assertMigrationState(ctx, t, m, indexVersion, holgut.StatusApplied, indexVersion)
}

func TestPostgresConcurrentIndexA5Upgrade(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	dir := t.TempDir()
	m := indexMigrator(t, db, dir)
	writeSQL(t, dir, "20261231065959", `CREATE TABLE "Items"("Item ID" int)`, `DROP TABLE "Items"`)
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	before := readAudit(t, db)
	if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_migration_events DROP COLUMN no_transaction"); err != nil {
		t.Fatal(err)
	}
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 1 || rows[0].LatestEvent == nil || rows[0].LatestEvent.NoTransaction {
		t.Fatalf("A5 read failed: %+v, %v", rows, err)
	}
	indexMigration(t, dir, `CREATE INDEX CONCURRENTLY "i;x" ON "Items" ("Item ID")`, `DROP INDEX CONCURRENTLY "i;x"`)
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	after := readAudit(t, db)
	if len(after) != 4 || after[0] != before[0] || after[1] != before[1] || !after[2].NoTransaction || !after[3].NoTransaction {
		t.Fatalf("A5 history modified or A6 mode missing: %+v", after)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresConcurrentIndexInterruptedBeforeDDL(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	dir := t.TempDir()
	const up = "CREATE INDEX CONCURRENTLY ix_items ON items(id)"
	const down = "DROP INDEX CONCURRENTLY ix_items"
	indexMigration(t, dir, up, down)
	m := indexMigrator(t, db, dir)
	if _, err := db.ExecContext(ctx, "CREATE TABLE items(id int)"); err != nil {
		t.Fatal(err)
	}
	// Persist exactly what survives a lost session between started and Exec.
	store := postgres.NewStore(db, postgres.Target{})
	writer, err := store.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	event := holgut.AuditEvent{NoTransaction: true, Version: indexVersion, Name: "index", Checksum: plan.Pending[0].Checksum,
		RunID: "interrupted", Command: "up", Direction: "up", Result: "started"}
	if _, err := writer.AppendEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	missing := indexMigrator(t, db, t.TempDir())
	rows, err := missing.StatusVerbose(ctx)
	if err != nil || len(rows) != 1 || rows[0].Status != holgut.StatusOrphaned || rows[0].LatestEvent == nil || rows[0].LatestEvent.RunID != event.RunID {
		t.Fatalf("missing interrupted event: %+v %v", rows, err)
	}
	if err := holgut.CheckStatus(rows); !errors.Is(err, holgut.ErrRecoveryRequired) || !errors.Is(err, holgut.ErrOrphanedMigration) {
		t.Fatalf("strict status missed interrupted index or missing file: %v", err)
	}
	if _, err := missing.Up(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) {
		t.Fatalf("missing file bypass: %v", err)
	}
	resume, err := holgut.New(db, holgut.Options{MigrationsDir: dir, ResumeRunID: event.RunID})
	if err != nil {
		t.Fatal(err)
	}
	indexMigration(t, dir, up+";", down)
	if _, err := resume.Up(ctx); !errors.Is(err, holgut.ErrRecoveryRequired) {
		t.Fatalf("checksum bypass: %v", err)
	}
	indexMigration(t, dir, up, down)
	if _, err := resume.Up(ctx); !errors.Is(err, holgut.ErrNotApplied) {
		t.Fatalf("absent index: %v", err)
	}
	if oid, _ := readIndex(t, ctx, db); oid != 0 {
		t.Fatal("resume executed DDL")
	}
	assertMigrationState(ctx, t, m, indexVersion, holgut.StatusFailed, "")
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
