package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

const (
	largeBatchRows             = 100_003
	largeBatchKeyBase          = 50_001
	largeBatchKeyStep          = 7
	largeBatchHighKey          = (largeBatchRows - largeBatchKeyBase) * largeBatchKeyStep
	largeBatchLaterKey         = largeBatchHighKey + largeBatchKeyStep
	largeBatchDependentVersion = "20261231120001"
)

func TestPostgresBatchResumeLargeDataset(t *testing.T) {
	parent, db, schema := isolatedPostgres(t)
	const initialSize, interruptAt, resumeSize = 2048, 3, 4096
	const pausedRows = initialSize * interruptAt
	const pausedKey = (pausedRows - largeBatchKeyBase) * largeBatchKeyStep
	const totalBatches = interruptAt + (largeBatchRows-pausedRows+resumeSize-1)/resumeSize

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, batchVersion+"_backfill.sql"), []byte(batchFile), 0o600); err != nil {
		t.Fatal(err)
	}
	const dependency = "-- +holgut RequiresBatch " + batchVersion + "\n" +
		"-- +holgut Up\nALTER TABLE items DROP COLUMN old;\n" +
		"-- +holgut Down\nALTER TABLE items ADD COLUMN old text;\n"
	if err := os.WriteFile(filepath.Join(dir, largeBatchDependentVersion+"_cleanup.sql"), []byte(dependency), 0o600); err != nil {
		t.Fatal(err)
	}
	batchSQL(t, db, "CREATE TABLE items (id bigint PRIMARY KEY, n int NOT NULL DEFAULT 0, old text)")
	if _, err := db.ExecContext(parent, `INSERT INTO items(id, old)
		SELECT (i - $1) * $2, repeat('x', 128) FROM generate_series(1, $3::integer) AS i`,
		largeBatchKeyBase, largeBatchKeyStep, largeBatchRows); err != nil {
		t.Fatal(err)
	}
	batchSQL(t, db, "ANALYZE items")

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	dsn := dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema)
	updates := 0
	first := openTracedDB(parent, t, dsn, queryHook(func(query string) {
		if strings.HasPrefix(query, "UPDATE items SET n = n + 1") {
			updates++
			// Cancellation lets the in-flight chunk commit before pausing.
			if updates == interruptAt {
				cancel()
			}
		}
	}))
	stopped, err := batchMigrator(t, first, dir, initialSize, 0).Up(ctx)
	if !errors.Is(err, holgut.ErrBatchPaused) || !errors.Is(err, context.Canceled) ||
		updates != interruptAt || stopped.RunID == "" || len(stopped.Applied) != 0 {
		t.Fatalf("interrupted up: updates=%d report=%+v err=%v", updates, stopped, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	resumed := batchMigrator(t, db, dir, resumeSize, 0)
	checkpoint := assertLargeBatchCheckpoint(t, parent, resumed, holgut.BatchPaused, pausedKey, pausedRows, interruptAt)
	if checkpoint.RunID != stopped.RunID || checkpoint.ErrorCode != "BATCH_PAUSED" {
		t.Fatalf("unexpected paused attempt: %+v", checkpoint)
	}
	if version, err := resumed.DBVersion(parent); err != nil || version != "" {
		t.Fatalf("version published before completion: %q, %v", version, err)
	}
	assertLargeBatchRows(t, parent, db, pausedKey, false)
	if blocked, err := resumed.Up(parent); !errors.Is(err, holgut.ErrBatchPaused) || len(blocked.Applied) != 0 {
		t.Fatalf("up while batch is paused: %+v %v", blocked, err)
	}
	assertDependentBatchNotStarted(t, parent, db, resumed)

	// A new key beyond the saved high-water mark belongs to the application,
	// not to this resumed backfill.
	if _, err := db.ExecContext(parent, "INSERT INTO items(id) VALUES ($1)", largeBatchLaterKey); err != nil {
		t.Fatal(err)
	}
	done := resumeLargeBatchWithLock(t, parent, db, dsn, dir, resumeSize, pausedKey+largeBatchKeyStep, totalBatches-interruptAt)
	assertVersions(t, "completed resume", done.Applied, []string{batchVersion})
	checkpoint = assertLargeBatchCheckpoint(t, parent, resumed, holgut.BatchCompleted, largeBatchHighKey, largeBatchRows, totalBatches)
	if done.RunID == "" || done.RunID == stopped.RunID || checkpoint.RunID != done.RunID || checkpoint.ErrorCode != "" {
		t.Fatalf("unexpected resumed attempt: report=%+v checkpoint=%+v", done, checkpoint)
	}
	if version, err := resumed.DBVersion(parent); err != nil || version != batchVersion {
		t.Fatalf("version after resume: %q, %v", version, err)
	}
	assertLargeBatchRows(t, parent, db, largeBatchHighKey, true)
	assertDependentBatchNotStarted(t, parent, db, resumed)
	cleanup, err := resumed.Up(parent)
	if err != nil {
		t.Fatalf("apply dependent migration: %+v %v", cleanup, err)
	}
	assertVersions(t, "dependent up", cleanup.Applied, []string{largeBatchDependentVersion})
	if _, err := db.ExecContext(parent, "SELECT old FROM items LIMIT 0"); err == nil {
		t.Fatal("dependent migration did not drop the old column")
	} else {
		assertSQLState(t, err, "42703")
	}
	assertDependentBatchAuditOrder(t, db, done.RunID, cleanup.RunID)
	assertLargeBatchRows(t, parent, db, largeBatchHighKey, true)
}

func assertLargeBatchCheckpoint(t *testing.T, ctx context.Context, m *holgut.Migrator, state string, key, processed, batches int64) *holgut.BatchProgress {
	t.Helper()
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 2 || rows[0].Version != batchVersion || rows[0].Batch == nil ||
		rows[1].Version != largeBatchDependentVersion || rows[1].Status != holgut.StatusPending {
		t.Fatalf("read checkpoint: %+v, %v", rows, err)
	}
	p := rows[0].Batch
	if p.State != state || p.Direction != "up" || p.Cursor == nil || *p.Cursor != key ||
		p.HighWater == nil || *p.HighWater != largeBatchHighKey || p.Processed != processed || p.Batches != batches || p.Failures != 0 {
		t.Fatalf("checkpoint = %+v, want state=%s cursor=%d processed=%d batches=%d", p, state, key, processed, batches)
	}
	return p
}

func assertDependentBatchNotStarted(t *testing.T, ctx context.Context, db *sql.DB, m *holgut.Migrator) {
	t.Helper()
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 2 || rows[1].Version != largeBatchDependentVersion ||
		rows[1].Status != holgut.StatusPending || rows[1].LatestEvent != nil {
		t.Fatalf("dependent step must be pending without an audit event: %+v %v", rows, err)
	}
	if _, err := db.ExecContext(ctx, "SELECT old FROM items LIMIT 0"); err != nil {
		t.Fatalf("old column must still exist: %v", err)
	}
}

func assertDependentBatchAuditOrder(t *testing.T, db *sql.DB, batchRun, dependentRun string) {
	t.Helper()
	var batchSucceeded bool
	var dependent []string
	for _, event := range readAudit(t, db) {
		switch {
		case event.Version == batchVersion && event.RunID == batchRun && event.Result == "succeeded":
			batchSucceeded = true
		case event.Version == largeBatchDependentVersion:
			if !batchSucceeded || event.RunID != dependentRun {
				t.Fatalf("dependent attempt began before batch success or in another run: %+v", event)
			}
			dependent = append(dependent, event.Result)
		}
	}
	if len(dependent) != 2 || dependent[0] != "started" || dependent[1] != "succeeded" {
		t.Fatalf("expected one successful dependent attempt, got %v", dependent)
	}
}

func assertLargeBatchRows(t *testing.T, ctx context.Context, db *sql.DB, updatedThrough int64, laterRow bool) {
	t.Helper()
	// Compare every expected key and value. Totals alone can hide a skipped
	// row and a duplicate update elsewhere.
	const query = `WITH expected AS (
		SELECT (i - $1) * $2 AS id FROM generate_series(1, $3::integer) AS i
		UNION ALL SELECT $4 WHERE $5::boolean
	)
	SELECT count(*) FILTER (
		WHERE e.id IS NULL OR a.id IS NULL
		   OR a.n IS DISTINCT FROM CASE WHEN e.id <= $6 THEN 1 ELSE 0 END
	), min(coalesce(e.id, a.id)) FILTER (
		WHERE e.id IS NULL OR a.id IS NULL
		   OR a.n IS DISTINCT FROM CASE WHEN e.id <= $6 THEN 1 ELSE 0 END
	) FROM expected e FULL JOIN items a USING (id)`
	var mismatches int
	var first sql.NullInt64
	if err := db.QueryRowContext(ctx, query, largeBatchKeyBase, largeBatchKeyStep, largeBatchRows,
		largeBatchLaterKey, laterRow, updatedThrough).Scan(&mismatches, &first); err != nil {
		t.Fatal(err)
	}
	if mismatches != 0 {
		t.Fatalf("%d missing, extra or wrongly updated rows through cursor %d; first key=%d", mismatches, updatedThrough, first.Int64)
	}
}
