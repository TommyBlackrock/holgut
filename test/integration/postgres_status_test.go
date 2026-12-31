package integration_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresStrictStatusReadOnly(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	const version = "20261231002000"
	dir := t.TempDir()
	writeSQL(t, dir, version, "SELECT 1;", "SELECT 2;")
	open := func(path string) *holgut.Migrator {
		t.Helper()
		m, err := holgut.New(db, holgut.Options{MigrationsDir: path})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(m *holgut.Migrator, want error) {
		t.Helper()
		rows, err := m.StatusVerbose(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := holgut.CheckStatus(rows); !errors.Is(err, want) {
			t.Fatalf("status %+v: got %v, want %v", rows, err, want)
		}
	}
	m := open(dir)
	check(m, nil)
	for _, table := range []string{"holgut_schema_migrations", "holgut_migration_events", "holgut_batch_progress"} {
		if tableExists(ctx, t, db, schema, table) {
			t.Fatalf("status created %s", table)
		}
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	before, events := historyRow(ctx, t, db, version), readAudit(t, db)
	if _, err := db.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	writeSQL(t, dir, "20261231003000", "SELECT 3;", "SELECT 4;")
	check(m, nil)
	check(open(t.TempDir()), holgut.ErrOrphanedMigration)
	writeSQL(t, dir, "20261231001000", "SELECT 5;", "SELECT 6;")
	check(m, holgut.ErrOutOfOrderMigration)
	writeSQL(t, dir, version, "SELECT 7;", "SELECT 2;")
	check(m, holgut.ErrChangedMigration)
	if historyRow(ctx, t, db, version) != before || !slices.Equal(events, readAudit(t, db)) {
		t.Fatal("strict status changed history or audit")
	}
}

func TestPostgresStrictStatusBatchDown(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	m := batchMigrator(t, db, dir, 2, 0)
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := batchMigrator(t, db, dir, 2, 1).Down(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatalf("pause Down: %v", err)
	}
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 1 || rows[0].Status != holgut.StatusApplied || !errors.Is(holgut.CheckStatus(rows), holgut.ErrBatchPaused) {
		t.Fatalf("incomplete Down: %+v, %v", rows, err)
	}
	if _, err := m.Resume(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	rows, err = m.StatusVerbose(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := holgut.CheckStatus(rows); err != nil {
		t.Fatalf("resumed Down: %v", err)
	}
}
