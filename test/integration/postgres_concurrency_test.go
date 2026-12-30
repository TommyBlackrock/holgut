package integration_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5"
)

type queryHook func(string)

func (h queryHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h(data.SQL)
	return ctx
}

func (queryHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresConcurrentUp(t *testing.T) {
	for _, command := range []string{"up", "redo"} {
		t.Run(command, func(t *testing.T) {
			testConcurrentUp(t, command)
		})
	}
}

func testConcurrentUp(t *testing.T, command string) {
	t.Helper()
	const (
		a = "20260701100000"
		b = "20260701100001"
		c = "20260701100002"
	)
	parent, db, schema := isolatedPostgres(t)
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()

	observer, key := lockTestSession(ctx, t, db)
	// No uniqueness constraint: a duplicate execution must be visible in the data.
	if _, err := observer.ExecContext(ctx, "CREATE TABLE effects (label text)"); err != nil {
		t.Fatal(err)
	}
	newSource := func() holgut.Options {
		dir := t.TempDir()
		writeSQL(t, dir, a, "INSERT INTO effects VALUES ('a');", "DELETE FROM effects WHERE label = 'a';")
		writeSQL(t, dir, b, "INSERT INTO effects VALUES ('b');", "DELETE FROM effects WHERE label = 'b';")
		return holgut.Options{MigrationsDir: dir, AdvisoryLockID: key}
	}
	firstOpts := newSource()
	secondOpts := firstOpts
	if command == "redo" {
		setup, err := holgut.New(db, firstOpts)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := setup.Up(ctx); err != nil {
			t.Fatal(err)
		}
		// Only the redo runner sees the newer, still pending migration.
		secondOpts = newSource()
		writeSQL(t, firstOpts.MigrationsDir, c, "INSERT INTO effects VALUES ('c');", "DELETE FROM effects WHERE label = 'c';")
	}

	// Stop before BEGIN, specifically between the two transactions for Redo.
	paused, resume := make(chan struct{}), make(chan struct{})
	begins := 0
	dsn := dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema)
	firstDB := openTracedDB(ctx, t, dsn, queryHook(func(query string) {
		if !strings.EqualFold(query, "begin") {
			return
		}
		begins++
		if (command == "up" && begins == 1) || (command == "redo" && begins == 2) {
			close(paused)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
	}))
	first, err := holgut.New(firstDB, firstOpts)
	if err != nil {
		t.Fatal(err)
	}
	run := first.Up
	if command == "redo" {
		run = first.Redo
	}
	done := make(chan struct{})
	var report holgut.Report
	var runErr error
	workers.Go(func() {
		defer close(done)
		report, runErr = run(ctx)
	})
	select {
	case <-paused:
	case <-done:
		t.Fatalf("%s ended before the transaction barrier: %v", command, runErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if command == "redo" {
		var status string
		if err := observer.QueryRowContext(ctx, "SELECT status FROM holgut_schema_migrations WHERE version=$1", b).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "rolled_back" {
			t.Fatalf("between redo transactions: status = %s, want rolled_back", status)
		}
	}

	// The second attempt proves the contender actually observed a busy lock.
	attempts := 0
	secondDB := openTracedDB(ctx, t, dsn, queryHook(func(query string) {
		if strings.Contains(query, "pg_try_advisory_lock") {
			attempts++
			if attempts == 2 {
				close(resume)
			}
		}
	}))
	second, err := holgut.New(secondDB, secondOpts)
	if err != nil {
		t.Fatal(err)
	}
	other, err := second.Up(ctx)
	if err != nil || attempts < 2 {
		t.Fatalf("concurrent Up: attempts = %d, err = %v", attempts, err)
	}
	<-done
	if runErr != nil {
		t.Fatalf("%s: %v", command, runErr)
	}
	assertVersions(t, "concurrent up planned", other.Planned, nil)
	assertVersions(t, "concurrent up applied", other.Applied, nil)
	if got, err := first.DBVersion(ctx); err != nil || got != b {
		t.Fatalf("DBVersion() = %q, %v; want %s", got, err, b)
	}
	if command == "redo" {
		assertVersions(t, "redo rolled back", report.RolledBack, []string{b})
		assertVersions(t, "redo applied", report.Applied, []string{b})
		rows, err := first.Status(ctx)
		if err != nil || len(rows) != 3 || rows[2].Version != c || rows[2].Status != holgut.StatusPending {
			t.Fatalf("expected pending C after redo: rows = %+v, err = %v", rows, err)
		}
	} else {
		assertVersions(t, "up applied", report.Applied, []string{a, b})
	}
	var labels string
	if err := observer.QueryRowContext(ctx, "SELECT string_agg(label, ',' ORDER BY label) FROM effects").Scan(&labels); err != nil {
		t.Fatal(err)
	}
	if labels != "a,b" {
		t.Fatalf("effects = %q, want exactly a,b", labels)
	}
	assertLockAvailable(ctx, t, observer, key)
}
