package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresAdvisoryLockTimeout(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	holder, key := lockTestSession(ctx, t, db)
	if _, err := holder.ExecContext(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeMigration(t, dir)
	var logs bytes.Buffer
	m, err := holgut.New(db, holgut.Options{
		MigrationsDir: dir, AdvisoryLockID: key, AdvisoryLockTimeout: 80 * time.Millisecond,
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Fail promptly even if the configured timeout stops being enforced.
	guard, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	timedOut, err := m.Up(guard)
	if !errors.Is(err, holgut.ErrAdvisoryLockTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected Holgut lock deadline, got %v", err)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want lifecycle logs only during lock timeout: %s", logs.String())
	}
	var started, finished map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &started); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &finished); err != nil {
		t.Fatal(err)
	}
	wait, ok := finished["lock_wait_ms"].(float64)
	if timedOut.InvocationID == "" || timedOut.RunID != "" || started["invocation_id"] != timedOut.InvocationID ||
		finished["invocation_id"] != timedOut.InvocationID || finished["stage"] != "lock" ||
		finished["error_code"] != "ADVISORY_LOCK_TIMEOUT" || finished["lock_acquired"] != false || !ok || wait <= 0 {
		t.Fatalf("incorrect timeout diagnostics: %s", logs.String())
	}
	if guard.Err() != nil || tableExists(ctx, t, db, schema, "holgut_schema_migrations") {
		t.Fatal("lock timeout expired the caller context or changed the database")
	}

	short, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancel()
	if _, err := m.Down(short); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, holgut.ErrAdvisoryLockTimeout) {
		t.Fatalf("expected caller deadline, got %v", err)
	}
	if got := db.Stats().InUse; got != 1 {
		t.Fatalf("in use = %d, want only the holder", got)
	}
	if _, err := holder.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", key); err != nil {
		t.Fatal(err)
	}
	report, err := m.Up(ctx)
	if err != nil {
		t.Fatalf("retry after unlock: %v", err)
	}
	assertVersions(t, "retry applied", report.Applied, []string{"20260701120000"})
}

func TestPostgresLockTimeoutIncludesPoolWait(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	_, key := lockTestSession(ctx, t, db)
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{
		AdvisoryLockID: key, AdvisoryLockTimeout: 20 * time.Millisecond,
	}, goSmokeMigrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Redo(ctx); !errors.Is(err, holgut.ErrAdvisoryLockTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected pool wait timeout, got %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := postgres.NewLocker(db, key, time.Second, postgres.Target{}).Acquire(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected caller cancellation, got %v", err)
	}
}

func TestPostgresLockTimeoutDoesNotLimitMigration(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	migrations := goSmokeMigrations()
	up := migrations[0].Up
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "SELECT pg_sleep(0.12)"); err != nil {
			return err
		}
		var acquired bool
		if err := observer.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&acquired); err != nil {
			return err
		}
		if acquired {
			return errors.New("migration lost its lock")
		}
		return up(ctx, tx)
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{
		AdvisoryLockID: key, AdvisoryLockTimeout: 80 * time.Millisecond,
	}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("migration outliving lock wait: %v", err)
	}
	assertLockAvailable(ctx, t, observer, key)
}

func TestPostgresCancellationReleasesMigrationLock(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	migrations := goSmokeMigrations()
	up := migrations[0].Up
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		if err := up(ctx, tx); err != nil {
			return err
		}
		cancel()
		return ctx.Err()
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{AdvisoryLockID: key}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(run); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled migration, got %v", err)
	}
	assertLockAvailable(ctx, t, observer, key)
	if tableExists(ctx, t, db, schema, goSmokeTable) {
		t.Fatal("canceled migration committed its table")
	}
}

func TestPostgresDiscardSessionAfterUnconfirmedUnlock(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	_, release, err := postgres.NewLocker(db, key, time.Second, postgres.Target{}).Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := release(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("release with canceled context: %v", err)
	}
	if err := release(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("second release must preserve the first error: %v", err)
	}
	if got := db.Stats().OpenConnections; got != 1 {
		t.Fatalf("open connections = %d, want only the observer", got)
	}
	assertLockAvailable(ctx, t, observer, key)
}

func lockTestSession(ctx context.Context, t *testing.T, db *sql.DB) (*sql.Conn, int64) {
	t.Helper()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close test session: %v", err)
		}
	})
	var key int64
	if err := conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&key); err != nil {
		t.Fatal(err)
	}
	return conn, key
}

func assertLockAvailable(ctx context.Context, t *testing.T, conn *sql.Conn, key int64) {
	t.Helper()
	// A dropped session may take a moment to disappear on the server.
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := conn.ExecContext(check, "SELECT pg_advisory_xact_lock($1)", key); err != nil {
		t.Fatalf("lock still held: %v", err)
	}
}

func TestPostgresSingleConnectionLock(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var key int64
	if err := db.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&key); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{AdvisoryLockID: key}, goSmokeMigrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("Up with one connection: %v", err)
	}
	if _, err := m.Redo(ctx); err != nil {
		t.Fatalf("Redo with one connection: %v", err)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatalf("Down with one connection: %v", err)
	}
	if got := db.Stats().InUse; got != 0 {
		t.Fatalf("connections still in use: %d", got)
	}
}
