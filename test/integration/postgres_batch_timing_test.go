package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5"
)

func resumeLargeBatchWithLock(t *testing.T, ctx context.Context, db *sql.DB, dsn, dir string, size int, key int64, chunks int) holgut.Report {
	t.Helper()
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	release := func() {
		if err := blocker.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}
	defer release()
	var blockerPID int
	if err := blocker.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM items WHERE id=$1 FOR UPDATE", key).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}

	trace := &batchTimingTrace{firstSelection: make(chan uint32, 1)}
	pool := openTracedDB(ctx, t, dsn, trace)
	m, err := holgut.New(pool, holgut.Options{MigrationsDir: dir, Batch: holgut.BatchOptions{
		Size: size, LockTimeout: 10 * time.Second,
	}})
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		report holgut.Report
		err    error
	}
	result := make(chan outcome, 1)
	exited := make(chan struct{})
	runCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		release()
		<-exited
	}()
	go func() {
		defer close(exited)
		r, err := m.Resume(runCtx, batchVersion)
		result <- outcome{r, err}
	}()
	var sampledWait time.Duration
	select {
	case pid := <-trace.firstSelection:
		sampledWait, err = observeBatchLock(ctx, db, pid, blockerPID)
		if err != nil {
			t.Fatal(err)
		}
	case finished := <-result:
		t.Fatalf("resume finished before attempting the locked key: %+v %v", finished.report, finished.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	finished := <-result
	if finished.err != nil {
		t.Fatalf("resume after unlocking: %+v %v", finished.report, finished.err)
	}
	trace.log(t, chunks, sampledWait)
	return finished.report
}

func observeBatchLock(ctx context.Context, db *sql.DB, waiting uint32, blocker int) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	const query = `SELECT (extract(epoch FROM clock_timestamp() - min(waitstart)) * 1000000)::bigint
		FROM pg_catalog.pg_locks
		WHERE pid = $1::integer AND NOT granted AND waitstart IS NOT NULL
		  AND $2::integer = ANY(pg_catalog.pg_blocking_pids($1::integer))`
	for {
		var micros sql.NullInt64
		if err := db.QueryRowContext(ctx, query, waiting, blocker).Scan(&micros); err != nil {
			return 0, fmt.Errorf("observe row lock: %w", err)
		}
		if micros.Valid {
			return time.Duration(micros.Int64) * time.Microsecond, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("expected PostgreSQL to report the row lock wait: %w", ctx.Err())
		case <-poll.C:
		}
	}
}

// The test runner uses one locked session; the samples are consumed only
// after Resume returns. Measure from BEGIN to acknowledged COMMIT.
type batchTimingTrace struct {
	firstSelection chan uint32
	begin          time.Time
	selecting      bool
	selectStart    time.Time
	firstSelect    time.Duration
	chunk          bool
	durations      []time.Duration
}

func (b *batchTimingTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.EqualFold(data.SQL, "begin"):
		b.begin = time.Now()
		b.chunk = false
	case strings.HasPrefix(data.SQL, `SELECT "id" FROM `) && strings.HasSuffix(data.SQL, "FOR UPDATE"):
		if b.selectStart.IsZero() {
			b.selectStart = time.Now()
			b.selecting = true
			b.firstSelection <- conn.PgConn().PID()
		}
	case strings.HasPrefix(data.SQL, "UPDATE items SET n = n + 1"):
		b.chunk = true
	}
	return ctx
}

func (b *batchTimingTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if b.selecting {
		b.selecting = false
		b.firstSelect = time.Since(b.selectStart)
	}
	if b.chunk && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		b.durations = append(b.durations, time.Since(b.begin))
	}
}

func (b *batchTimingTrace) log(t *testing.T, chunks int, sampledWait time.Duration) {
	t.Helper()
	if len(b.durations) != chunks || chunks < 2 || b.firstSelect <= 0 {
		t.Fatalf("expected %d committed chunks and a lock-contended selection, got %d chunks and %s",
			chunks, len(b.durations), b.firstSelect)
	}
	rest := slices.Clone(b.durations[1:])
	slices.Sort(rest)
	t.Logf("batch timings: server lock wait sampled=%s (lower bound); client wall clock: first key selection=%s, first chunk=%s; "+
		"remaining chunks=%d min=%s median=%s max=%s",
		sampledWait, b.firstSelect, b.durations[0], len(rest), rest[0], rest[len(rest)/2], rest[len(rest)-1])
}
