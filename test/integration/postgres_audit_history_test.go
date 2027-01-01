package integration_test

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresAuditHistory(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	const first, second = "20270102010101", "20270102010102"
	holder, key := lockTestSession(ctx, t, db)
	writeSQL(t, dir, first, "SELECT 1;", "SELECT 1;")
	writeSQL(t, dir, second, "SELECT 1;", "SELECT 1;")
	owner, err := holgut.New(db, holgut.Options{MigrationsDir: dir, AdvisoryLockID: key})
	if err != nil {
		t.Fatal(err)
	}
	reader := openTestDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema))
	reader.SetMaxOpenConns(1)
	if _, err := reader.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	inspect, err := holgut.New(reader, holgut.Options{
		MigrationsDir: dir + "/missing", ExpectedSchema: schema, AdvisoryLockID: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := inspect.AuditHistory(ctx, holgut.AuditHistoryQuery{})
	if err != nil || empty.JournalExists || empty.SchemaVersion != 1 || empty.Events == nil || len(empty.Events) != 0 ||
		tableExists(ctx, t, db, schema, "holgut_migration_events") {
		t.Fatalf("empty journal: %+v %v", empty, err)
	}
	initial, err := owner.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	page1, err := inspect.AuditHistory(ctx, holgut.AuditHistoryQuery{Limit: 2})
	if err != nil || !page1.JournalExists || len(page1.Events) != 2 || page1.NextBeforeEventID != page1.Events[1].EventID ||
		page1.Events[0].Version != second || page1.Events[0].Result != "succeeded" || page1.Events[0].Time.Location() != time.UTC {
		t.Fatalf("first page: %+v %v", page1, err)
	}
	redo, err := owner.Redo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	page2, err := inspect.AuditHistory(ctx, holgut.AuditHistoryQuery{BeforeEventID: page1.NextBeforeEventID, Limit: 2})
	if err != nil || len(page2.Events) != 2 || page2.NextBeforeEventID != 0 ||
		page2.Events[0].EventID >= page1.NextBeforeEventID || page2.Events[0].Version != first || page2.Events[1].Version != first {
		t.Fatalf("exclusive cursor after a later append: %+v %v", page2, err)
	}
	if _, err := holder.ExecContext(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := holder.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", key); err != nil {
			t.Errorf("release migration lock: %v", err)
		}
	}()
	// The audit journal remains readable even when current-state inspection fails.
	if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_schema_migrations RENAME COLUMN checksum TO old_checksum; ALTER TABLE holgut_migration_events DROP COLUMN no_transaction"); err != nil {
		t.Fatal(err)
	}
	got, err := inspect.AuditHistory(ctx, holgut.AuditHistoryQuery{RunID: redo.RunID, Version: second})
	if err != nil || len(got.Events) != 4 {
		t.Fatalf("read with lock held and old journal format: %+v %v", got, err)
	}
	var labels []string
	for _, e := range got.Events {
		if e.RunID != redo.RunID || e.Version != second || e.NoTransaction {
			t.Fatalf("unexpected event: %+v", e)
		}
		labels = append(labels, e.Direction+":"+e.Result)
	}
	if !slices.Equal(labels, []string{"up:succeeded", "up:started", "down:succeeded", "down:started"}) {
		t.Fatalf("redo audit order: %v", labels)
	}
	miss, err := inspect.AuditHistory(ctx, holgut.AuditHistoryQuery{RunID: initial.RunID, Version: "20270102010103"})
	if err != nil || !miss.JournalExists || len(miss.Events) != 0 {
		t.Fatalf("empty filter result: %+v %v", miss, err)
	}
	if _, err := inspect.AuditHistory(ctx, holgut.AuditHistoryQuery{Limit: 501}); !errors.Is(err, holgut.ErrInvalidAuditHistoryQuery) {
		t.Fatalf("invalid limit: %v", err)
	}
	wrong, err := holgut.New(reader, holgut.Options{ExpectedSchema: "wrong_schema"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.AuditHistory(ctx, holgut.AuditHistoryQuery{}); !errors.Is(err, holgut.ErrPreflight) {
		t.Fatalf("wrong target (%s): %v", schema, err)
	}
}
