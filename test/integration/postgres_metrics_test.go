package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresMetricsTrackOnlyCommittedSteps(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	var m holgut.Metrics
	check := func(want ...string) {
		t.Helper()
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("scrape status: %d", w.Code)
		}
		for _, sample := range want {
			if !strings.Contains(w.Body.String(), sample+"\n") {
				t.Errorf("missing sample %q", sample)
			}
		}
	}
	var fail bool
	failure := errors.New("private migration error")
	migrations := goSmokeMigrations()
	up := migrations[0].Up
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		if fail {
			check("holgut_active_advisory_locks 1", "holgut_migrations_rolled_back_total 1", "holgut_migrations_applied_total 1")
			return failure
		}
		if err := up(ctx, tx); err != nil {
			return err
		}
		check("holgut_active_advisory_locks 1", "holgut_migrations_applied_total 0")
		return nil
	}
	migrator, err := holgut.NewWithGoMigrations(db, holgut.Options{Metrics: &m}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Plan(ctx); err != nil {
		t.Fatal(err)
	}
	check("holgut_active_advisory_locks 0", "holgut_migrations_applied_total 0", "holgut_migrations_rolled_back_total 0")

	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
	check("holgut_active_advisory_locks 0", "holgut_migrations_applied_total 1",
		`holgut_migration_duration_seconds_count{direction="up"} 1`)

	fail = true
	report, err := migrator.Redo(ctx)
	if !errors.Is(err, failure) || len(report.RolledBack) != 1 || len(report.Applied) != 0 || tableExists(ctx, t, db, schema, goSmokeTable) {
		t.Fatalf("partial redo was not preserved: %+v, %v", report, err)
	}
	check("holgut_active_advisory_locks 0", "holgut_migrations_applied_total 1", "holgut_migrations_rolled_back_total 1",
		`holgut_migration_duration_seconds_count{direction="up"} 1`, `holgut_migration_duration_seconds_count{direction="down"} 1`)
}
