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
	largeBatchRows     = 100_003
	largeBatchKeyBase  = 50_001
	largeBatchKeyStep  = 7
	largeBatchHighKey  = (largeBatchRows - largeBatchKeyBase) * largeBatchKeyStep
	largeBatchLaterKey = largeBatchHighKey + largeBatchKeyStep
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

	// A new key beyond the saved high-water mark belongs to the application,
	// not to this resumed backfill.
	if _, err := db.ExecContext(parent, "INSERT INTO items(id) VALUES ($1)", largeBatchLaterKey); err != nil {
		t.Fatal(err)
	}
	done, err := resumed.Resume(parent, batchVersion)
	if err != nil {
		t.Fatalf("resume: %+v %v", done, err)
	}
	assertVersions(t, "completed resume", done.Applied, []string{batchVersion})
	checkpoint = assertLargeBatchCheckpoint(t, parent, resumed, holgut.BatchCompleted, largeBatchHighKey, largeBatchRows, totalBatches)
	if done.RunID == "" || done.RunID == stopped.RunID || checkpoint.RunID != done.RunID || checkpoint.ErrorCode != "" {
		t.Fatalf("unexpected resumed attempt: report=%+v checkpoint=%+v", done, checkpoint)
	}
	assertMigrationState(parent, t, resumed, batchVersion, holgut.StatusApplied, batchVersion)
	assertLargeBatchRows(t, parent, db, largeBatchHighKey, true)
}

func assertLargeBatchCheckpoint(t *testing.T, ctx context.Context, m *holgut.Migrator, state string, key, processed, batches int64) *holgut.BatchProgress {
	t.Helper()
	rows, err := m.StatusVerbose(ctx)
	if err != nil || len(rows) != 1 || rows[0].Version != batchVersion || rows[0].Batch == nil {
		t.Fatalf("read checkpoint: %+v, %v", rows, err)
	}
	p := rows[0].Batch
	if p.State != state || p.Direction != "up" || p.Cursor == nil || *p.Cursor != key ||
		p.HighWater == nil || *p.HighWater != largeBatchHighKey || p.Processed != processed || p.Batches != batches || p.Failures != 0 {
		t.Fatalf("checkpoint = %+v, want state=%s cursor=%d processed=%d batches=%d", p, state, key, processed, batches)
	}
	return p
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
