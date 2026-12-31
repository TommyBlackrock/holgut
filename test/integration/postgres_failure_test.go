package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresFailedDownPreservesAppliedState(t *testing.T) {
	const version = "20260701140000"
	const migration = `-- +holgut Up
CREATE TABLE items (id integer PRIMARY KEY);
INSERT INTO items VALUES (1);

-- +holgut Down
DROP TABLE items;
SELECT 1 / 0;
`

	for _, tc := range []struct {
		name string
		run  func(*holgut.Migrator, context.Context) (holgut.Report, error)
	}{
		{"down", (*holgut.Migrator).Down},
		{"redo", (*holgut.Migrator).Redo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, db, schema := isolatedPostgres(t)
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, version+"_items.sql"), []byte(migration), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := holgut.New(db, holgut.Options{MigrationsDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			up, err := m.Up(ctx)
			if err != nil {
				t.Fatal(err)
			}
			assertVersions(t, "up applied", up.Applied, []string{version})
			before := historyRow(ctx, t, db, version)

			report, err := tc.run(m, ctx)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
				t.Fatalf("expected division by zero, got %v", err)
			}
			assertVersions(t, "rolled back", report.RolledBack, nil)
			assertVersions(t, "applied", report.Applied, nil)
			if got := tableRowCount(ctx, t, db, schema, "items"); got != 1 {
				t.Fatalf("items row count = %d, want 1", got)
			}
			if after := historyRow(ctx, t, db, version); after != before {
				t.Errorf("history changed after failed rollback:\nbefore: %s\nafter:  %s", before, after)
			}
			assertMigrationState(ctx, t, m, version, holgut.StatusApplied, version)

			retry, err := m.Up(ctx)
			if err != nil {
				t.Fatalf("repeat Up(): %v", err)
			}
			assertVersions(t, "repeat up planned", retry.Planned, nil)
			assertVersions(t, "repeat up applied", retry.Applied, nil)
		})
	}
}

func TestPostgresFailedRedoUpCanBeRetried(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	migrations := goSmokeMigrations()
	up := migrations[0].Up
	var afterUpErr error
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		if err := up(ctx, tx); err != nil {
			return err
		}
		return afterUpErr
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// The Down transaction committed. Only the second transaction should roll back.
	afterUpErr = errors.New("injected failure after insert")
	report, err := m.Redo(ctx)
	if !errors.Is(err, afterUpErr) {
		t.Fatalf("Redo() error = %v, want %v", err, afterUpErr)
	}
	assertVersions(t, "redo rolled back", report.RolledBack, []string{goSmokeVersion})
	assertVersions(t, "redo applied", report.Applied, nil)
	if tableExists(ctx, t, db, schema, goSmokeTable) {
		t.Fatal("table still exists after failed redo up")
	}
	assertMigrationState(ctx, t, m, goSmokeVersion, holgut.StatusFailed, "")

	afterUpErr = nil
	retry, err := m.Up(ctx)
	if err != nil {
		t.Fatalf("retry Up(): %v", err)
	}
	assertVersions(t, "retry applied", retry.Applied, []string{goSmokeVersion})
	assertMigrationState(ctx, t, m, goSmokeVersion, holgut.StatusApplied, goSmokeVersion)
}

func TestPostgresMarkFailedRespectsCommittedVersion(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	store := postgres.NewStore(db, postgres.Target{})
	writer, err := store.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt := domain.Migration{
		Version:  goSmokeVersion,
		Name:     "earlier_attempt",
		Checksum: strings.Repeat("a", 64),
	}

	// Both inserting and updating a failed attempt must remain possible.
	for _, message := range []string{"first failure", "second failure"} {
		if err := writer.MarkFailed(ctx, attempt, errors.New(message), time.Second); err != nil {
			t.Fatal(err)
		}
		rows, err := store.AllVersions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Status != domain.StatusFailed || rows[0].ErrorMessage != message {
			t.Fatalf("history = %+v, want one failed row with %q", rows, message)
		}
	}

	m, err := holgut.NewWithGoMigrations(db, holgut.Options{}, goSmokeMigrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	assertMigrationState(ctx, t, m, goSmokeVersion, holgut.StatusApplied, goSmokeVersion)
	before := historyRow(ctx, t, db, goSmokeVersion)
	if err := writer.MarkFailed(ctx, attempt, errors.New("late failure"), time.Second); err != nil {
		t.Fatal(err)
	}
	if after := historyRow(ctx, t, db, goSmokeVersion); after != before {
		t.Fatalf("late failure changed committed history:\nbefore: %s\nafter:  %s", before, after)
	}
}

func isolatedPostgres(t *testing.T) (context.Context, *sql.DB, string) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv(postgresDSNEnv))
	if dsn == "" {
		t.Skipf("set %s to run PostgreSQL integration tests", postgresDSNEnv)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	admin := openTestDB(ctx, t, dsn)
	schema := randomSchemaName(t)
	createSchema(ctx, t, admin, schema)
	return ctx, openTestDB(ctx, t, dsnWithSearchPath(t, dsn, schema)), schema
}

func historyRow(ctx context.Context, t *testing.T, db *sql.DB, version string) string {
	t.Helper()
	const query = "SELECT to_jsonb(m)::text FROM holgut_schema_migrations AS m WHERE version = $1"
	var row string
	if err := db.QueryRowContext(ctx, query, version).Scan(&row); err != nil {
		t.Fatalf("read history: %v", err)
	}
	return row
}

func assertMigrationState(
	ctx context.Context, t *testing.T, m *holgut.Migrator, version string, status holgut.Status, dbVersion string,
) {
	t.Helper()
	rows, err := m.Status(ctx)
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if len(rows) != 1 || rows[0].Version != version || rows[0].Status != status {
		t.Errorf("Status() = %+v, want %s %s", rows, version, status)
	} else if status == holgut.StatusApplied && rows[0].ErrorMessage != "" {
		t.Errorf("applied migration retained error: %s", rows[0].ErrorMessage)
	}
	got, err := m.DBVersion(ctx)
	if err != nil {
		t.Fatalf("DBVersion(): %v", err)
	}
	if got != dbVersion {
		t.Errorf("DBVersion() = %q, want %q", got, dbVersion)
	}
}
