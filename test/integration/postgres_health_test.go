package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func readyProbe(t *testing.T, ctx context.Context, handler http.Handler, code int, reason string) holgut.HealthReport {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil))
	var report holgut.HealthReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if w.Code != code || report.Ready != (code == http.StatusOK) ||
		(reason != "" && !slices.Contains(report.Reasons, reason)) ||
		strings.Contains(w.Body.String(), "private") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("readiness %d: %s", w.Code, w.Body.String())
	}
	return report
}

func TestPostgresHealthReadOnlyAndHistoryDrift(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	dir := t.TempDir()
	const version = "20270101000001"
	writeSQL(t, dir, version, "CREATE TABLE items(id int);", "DROP TABLE items;")
	reader := openTestDB(ctx, t, dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema))
	reader.SetMaxOpenConns(1)
	if _, err := reader.ExecContext(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(reader, holgut.Options{MigrationsDir: dir, ExpectedSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	h := m.HealthHandler(0)
	before := readyProbe(t, ctx, h, http.StatusServiceUnavailable, "version_mismatch")
	if !before.Connected || before.CurrentVersion != "" || before.ExpectedVersion != version ||
		tableExists(ctx, t, db, schema, "holgut_schema_migrations") || tableExists(ctx, t, db, schema, "items") {
		t.Fatalf("fresh snapshot or unexpected write: %+v", before)
	}
	writer, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Up(ctx); err != nil {
		t.Fatal(err)
	}
	ready := readyProbe(t, ctx, h, http.StatusOK, "")
	if !ready.Connected || ready.CurrentVersion != version || ready.ExpectedVersion != version || len(ready.Reasons) != 0 {
		t.Fatalf("applied snapshot: %+v", ready)
	}
	writeSQL(t, dir, version, "CREATE TABLE items(id bigint);", "DROP TABLE items;")
	changed := readyProbe(t, ctx, h, http.StatusServiceUnavailable, "changed_migration")
	if changed.CurrentVersion != version || changed.ExpectedVersion != version {
		t.Fatalf("changed file hid the applied version: %+v", changed)
	}
	if err := os.Rename(filepath.Join(dir, version+"_test.sql"), filepath.Join(dir, "excluded.bak")); err != nil {
		t.Fatal(err)
	}
	orphan := readyProbe(t, ctx, h, http.StatusServiceUnavailable, "orphaned_migration")
	if orphan.CurrentVersion != version || orphan.ExpectedVersion != "" {
		t.Fatalf("orphaned record hid the applied version: %+v", orphan)
	}
	writeSQL(t, dir, version, "CREATE TABLE items(id int);", "DROP TABLE items;")
	const next = "20270101000002"
	writeSQL(t, dir, next, "SELECT 1/0;", "SELECT 1;")
	if _, err := writer.Up(ctx); err == nil {
		t.Fatal("expected failing step")
	}
	failed := readyProbe(t, ctx, h, http.StatusServiceUnavailable, "failed_migration")
	if failed.CurrentVersion != version || failed.ExpectedVersion != next {
		t.Fatalf("failed version was counted as applied: %+v", failed)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE holgut_schema_migrations RENAME COLUMN checksum TO hidden_checksum"); err != nil {
		t.Fatal(err)
	}
	broken := readyProbe(t, ctx, h, http.StatusServiceUnavailable, "history_unreadable")
	if !broken.Connected {
		t.Fatal("database connection was mistaken for a history error")
	}
}

func TestPostgresHealthPoolTimeoutAndRecovery(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	m, err := holgut.New(db, holgut.Options{MigrationsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	h := m.HealthHandler(30 * time.Millisecond)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if conn != nil {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	r := readyProbe(t, ctx, h, http.StatusServiceUnavailable, "timeout")
	if r.Connected {
		t.Fatal("pool checkout failure reported a database connection")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("liveness blocked by pool: %d", w.Code)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	conn = nil
	readyProbe(t, ctx, m.HealthHandler(0), http.StatusOK, "")
}
