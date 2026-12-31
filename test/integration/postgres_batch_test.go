package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresBatchInterruptAndConcurrency(t *testing.T) {
	parent, db, dir := batchSetup(t)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var schema string
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	dsn := dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	firstDB := openTracedDB(parent, t, dsn, queryHook(func(sql string) {
		if strings.HasPrefix(sql, "UPDATE items SET") {
			once.Do(func() {
				close(started)
				select {
				case <-release:
				case <-parent.Done():
				}
			})
		}
	}))
	first := batchMigrator(t, firstDB, dir, 2, 0)
	second, err := holgut.New(db, holgut.Options{MigrationsDir: dir, AdvisoryLockTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var workers sync.WaitGroup
	defer workers.Wait()
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	workers.Go(func() { _, err := first.Up(ctx); done <- err })
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("ended before first update: %v", err)
	case <-parent.Done():
		t.Fatal(parent.Err())
	}
	if _, err := second.Resume(parent, batchVersion); !errors.Is(err, holgut.ErrAdvisoryLockTimeout) {
		t.Fatalf("second runner: %v", err)
	}
	batchCheck(t, db, "0,0,0,0,0")
	cancel()
	resume()
	if err := <-done; !errors.Is(err, holgut.ErrBatchPaused) || !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupt: %v", err)
	}
	batchStatus(t, second, holgut.BatchPaused, 2, 0)
	if _, err := second.Resume(parent, batchVersion); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
}

func TestPostgresBatchRejectsDrift(t *testing.T) {
	for _, issue := range []string{"checksum", "table", "checkpoint", "partition", "events"} {
		t.Run(issue, func(t *testing.T) {
			ctx, db, dir := batchSetup(t)
			m := batchMigrator(t, db, dir, 2, 1)
			if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
				t.Fatal(err)
			}
			want := holgut.ErrBatchUnavailable
			switch issue {
			case "checksum":
				want = holgut.ErrChangedMigration
				if err := os.WriteFile(filepath.Join(dir, batchVersion+"_backfill.sql"), []byte(batchFile+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "table":
				want = holgut.ErrBatchTarget
				batchSQL(t, db, "ALTER TABLE items RENAME TO original")
				batchSQL(t, db, "CREATE TABLE items (LIKE original INCLUDING ALL)")
				batchSQL(t, db, "INSERT INTO items SELECT * FROM original")
			case "checkpoint":
				batchSQL(t, db, "DELETE FROM holgut_batch_progress")
			case "partition":
				batchSQL(t, db, "ALTER TABLE holgut_batch_progress DROP CONSTRAINT holgut_batch_progress_partition_id_check")
				batchSQL(t, db, "UPDATE holgut_batch_progress SET partition_id='other'")
			case "events":
				batchSQL(t, db, "DROP TABLE holgut_batch_events")
			}
			if _, err := m.Resume(ctx, batchVersion); !errors.Is(err, want) {
				t.Fatalf("resume: %v, want %v", err, want)
			}
			if _, err := m.Up(ctx); err == nil {
				t.Fatal("blind retry after drift")
			}
			batchCheck(t, db, "1,1,0,0,0")
		})
	}
}

func TestPostgresBatchEmptyAndInvalidKeys(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	m := batchMigrator(t, db, dir, 2, 0)
	if _, err := m.Resume(ctx, batchVersion); !errors.Is(err, holgut.ErrBatchUnavailable) {
		t.Fatalf("resume before bootstrap: %v", err)
	}
	plan, err := m.Preflight(ctx)
	if err != nil || plan.HasHistory || len(plan.Pending) != 1 || !plan.Pending[0].Batched {
		t.Fatalf("preflight: %+v, %v", plan, err)
	}
	batchSQL(t, db, "ALTER TABLE items DROP CONSTRAINT items_pkey")
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchTarget) {
		t.Fatalf("missing key: %v", err)
	}
	batchCheck(t, db, "0,0,0,0,0")
	batchSQL(t, db, "TRUNCATE items")
	batchSQL(t, db, "ALTER TABLE items ADD PRIMARY KEY (id)")
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	batchSQL(t, db, "INSERT INTO items(id) VALUES (1)")
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "0")
}

func TestPostgresBatchLockTimeout(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	db.SetMaxOpenConns(2)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	if _, err := tx.ExecContext(ctx, "SELECT id FROM items WHERE id=11 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, Batch: holgut.BatchOptions{Size: 2, LockTimeout: 50 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Up(ctx)
	assertSQLState(t, err, "55P03")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	p := batchStatus(t, m, holgut.BatchFailed, 2, 0)
	if p.ErrorCode != "55P03" {
		t.Fatalf("unexpected SQLSTATE %q", p.ErrorCode)
	}
	if _, err := m.Resume(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
}

const batchVersion = "20261231120000"
const batchFile = "-- +holgut Batch items id\n-- +holgut Up\nUPDATE items SET n = n + 1 WHERE id = ANY($1::bigint[]);\n-- +holgut Down\nUPDATE items SET n = n - 1 WHERE id = ANY($1::bigint[]);"

func batchSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func batchSetup(t *testing.T) (context.Context, *sql.DB, string) {
	t.Helper()
	ctx, db, _ := isolatedPostgres(t)
	db.SetMaxOpenConns(1)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, batchVersion+"_backfill.sql"), []byte(batchFile), 0o600); err != nil {
		t.Fatal(err)
	}
	batchSQL(t, db, "CREATE TABLE items (id bigint PRIMARY KEY, n int DEFAULT 0, old text)")
	batchSQL(t, db, "INSERT INTO items(id) VALUES (-125), (0), (11), (19), (107)")
	return ctx, db, dir
}

func batchMigrator(t *testing.T, db *sql.DB, dir string, size, limit int) *holgut.Migrator {
	t.Helper()
	m, err := holgut.New(db, holgut.Options{MigrationsDir: dir, Batch: holgut.BatchOptions{Size: size, Limit: limit}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func batchCheck(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	var got string
	if err := db.QueryRowContext(t.Context(), "SELECT string_agg(n::text, ',' ORDER BY id) FROM items").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("values in key order: %s, want %s", got, want)
	}
}

func batchStatus(t *testing.T, m *holgut.Migrator, state string, processed, cursor int64) *holgut.BatchProgress {
	t.Helper()
	rows, err := m.StatusVerbose(t.Context())
	if err != nil || len(rows) == 0 || rows[0].Batch == nil {
		t.Fatalf("status: %+v, %v", rows, err)
	}
	p := rows[0].Batch
	if p.State != state || p.Processed != processed || p.Cursor == nil || *p.Cursor != cursor || p.HighWater == nil || *p.HighWater != 107 {
		t.Fatalf("unexpected checkpoint: %+v", p)
	}
	return p
}

func TestPostgresBatchDependencyAndResume(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	const dep = "-- +holgut RequiresBatch " + batchVersion + "\n-- +holgut Up\nALTER TABLE items DROP COLUMN old;\n-- +holgut Down\nALTER TABLE items ADD COLUMN old text;"
	if err := os.WriteFile(filepath.Join(dir, "20261231120001_cleanup.sql"), []byte(dep), 0o600); err != nil {
		t.Fatal(err)
	}
	m := batchMigrator(t, db, dir, 2, 1)
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatalf("pause: %v", err)
	}
	batchCheck(t, db, "1,1,0,0,0")
	batchStatus(t, m, holgut.BatchPaused, 2, 0)
	if v, err := m.DBVersion(ctx); err != nil || v != "" {
		t.Fatalf("premature version %q: %v", v, err)
	}
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatalf("up while paused: %v", err)
	}
	if _, err := m.Plan(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatalf("plan while paused: %v", err)
	}
	if _, err := m.CancelBatch(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchCancelled) {
		t.Fatalf("cancelled: %v", err)
	}
	batchSQL(t, db, "DELETE FROM items WHERE id=11")
	batchSQL(t, db, "INSERT INTO items(id) VALUES (999)")
	m = batchMigrator(t, db, dir, 1, 0)
	if r, err := m.Resume(ctx, batchVersion); err != nil || len(r.Applied) != 1 {
		t.Fatalf("resume: %+v %v", r, err)
	}
	batchCheck(t, db, "1,1,1,1,0")
	batchStatus(t, m, holgut.BatchCompleted, 4, 107)
	batchSQL(t, db, "SELECT old FROM items")
	if r, err := m.Up(ctx); err != nil || len(r.Applied) != 1 {
		t.Fatalf("dependent up: %+v %v", r, err)
	}
	if _, err := db.ExecContext(ctx, "SELECT old FROM items"); err == nil {
		t.Fatal("old column still present")
	} else {
		assertSQLState(t, err, "42703")
	}
	if r, err := m.Up(ctx); err != nil || len(r.Applied) != 0 {
		t.Fatalf("repeated up: %+v %v", r, err)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Down(ctx); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "0,0,0,0,0")
	var actions string
	if err := db.QueryRowContext(ctx, "SELECT string_agg(action, ',' ORDER BY event_id) FROM holgut_batch_events").Scan(&actions); err != nil || actions != "start,pause,cancel,resume,complete,start,complete" {
		t.Fatalf("actions %s: %v", actions, err)
	}
}

func TestPostgresBatchCheckpointFailure(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	m := batchMigrator(t, db, dir, 2, 1)
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatal(err)
	}
	batchSQL(t, db, "ALTER TABLE holgut_batch_progress ADD CONSTRAINT fail_after_update CHECK (processed<=2)")
	_, err := m.Resume(ctx, batchVersion)
	assertSQLState(t, err, "23514")
	batchCheck(t, db, "1,1,0,0,0")
	if p := batchStatus(t, m, holgut.BatchFailed, 2, 0); p.Failures != 1 {
		t.Fatal(p)
	}
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchFailed) {
		t.Fatalf("failed guard: %v", err)
	}
	batchSQL(t, db, "ALTER TABLE holgut_batch_progress DROP CONSTRAINT fail_after_update")
	m = batchMigrator(t, db, dir, 2, 0)
	if _, err := m.Resume(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
	assertMigrationState(ctx, t, m, batchVersion, holgut.StatusApplied, batchVersion)
	m = batchMigrator(t, db, dir, 2, 1)
	if _, err := m.Down(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,0,0")
	batchStatus(t, m, holgut.BatchPaused, 2, 19)
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatalf("partial Down: %v", err)
	}
	m = batchMigrator(t, db, dir, 2, 0)
	if _, err := m.Resume(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "0,0,0,0,0")
	assertMigrationState(ctx, t, m, batchVersion, holgut.StatusRolledBack, "")
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Redo(ctx); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
}

func TestPostgresBatchFinalAuditFailure(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	m := batchMigrator(t, db, dir, 2, 1)
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatal(err)
	}
	batchSQL(t, db, "ALTER TABLE holgut_migration_events ADD CONSTRAINT fail_final CHECK (result <> 'succeeded')")
	m = batchMigrator(t, db, dir, 2, 0)
	_, err := m.Resume(ctx, batchVersion)
	assertSQLState(t, err, "23514")
	batchStatus(t, m, holgut.BatchFailed, 4, 19)
	batchCheck(t, db, "1,1,1,1,0")
	assertMigrationState(ctx, t, m, batchVersion, holgut.StatusFailed, "")
	batchSQL(t, db, "ALTER TABLE holgut_migration_events DROP CONSTRAINT fail_final")
	if _, err := m.Resume(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
	assertMigrationState(ctx, t, m, batchVersion, holgut.StatusApplied, batchVersion)
}

func TestPostgresBatchPauseNotAcknowledged(t *testing.T) {
	ctx, db, dir := batchSetup(t)
	m := batchMigrator(t, db, dir, 2, 1)
	if _, err := m.Up(ctx); !errors.Is(err, holgut.ErrBatchPaused) {
		t.Fatal(err)
	}
	batchSQL(t, db, "ALTER TABLE holgut_batch_events ADD CONSTRAINT reject_pause CHECK (action <> 'pause') NOT VALID")
	_, err := m.Resume(ctx, batchVersion)
	if errors.Is(err, holgut.ErrBatchPaused) || !errors.Is(err, holgut.ErrBatchUnavailable) {
		t.Fatalf("unconfirmed pause: %v", err)
	}
	assertSQLState(t, err, "23514")
	batchStatus(t, m, holgut.BatchRunning, 4, 19)
	batchCheck(t, db, "1,1,1,1,0")
	if _, err := m.Resume(ctx, batchVersion); err != nil {
		t.Fatal(err)
	}
	batchCheck(t, db, "1,1,1,1,1")
}
