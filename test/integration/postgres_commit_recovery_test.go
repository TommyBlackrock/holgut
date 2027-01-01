package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresUpAfterLostCommitReply(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	observer, key := lockTestSession(ctx, t, db)
	dir := t.TempDir()
	const version = "20270102010101"
	writeSQL(t, dir, version, "CREATE TABLE commit_probe (id int PRIMARY KEY); INSERT INTO commit_probe VALUES (1);",
		"DROP TABLE commit_probe;")
	opts := holgut.Options{MigrationsDir: dir, AdvisoryLockID: key, ExpectedSchema: schema}

	writer, dropped := openCommitFaultDB(t, schema, false)
	m, err := holgut.New(writer, opts)
	if err != nil {
		t.Fatal(err)
	}
	report, err := m.Up(ctx)
	if !errors.Is(err, holgut.ErrOutcomeUnknown) || !dropped.Load() ||
		report.RunID == "" || len(report.Applied) != 0 {
		t.Fatalf("Up after dropped COMMIT response: dropped=%t report=%+v err=%v", dropped.Load(), report, err)
	}

	assertLockAvailable(ctx, t, observer, key)
	recovered, err := holgut.New(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	assertMigrationState(ctx, t, recovered, version, holgut.StatusApplied, version)
	if n := tableRowCount(ctx, t, db, schema, "commit_probe"); n != 1 {
		t.Fatalf("committed probe rows = %d, want 1", n)
	}
	before := historyRow(ctx, t, db, version)
	if events := readAudit(t, db); len(events) != 2 ||
		events[0].RunID != report.RunID || events[0].Result != "started" || events[0].Attempt != 1 ||
		events[1].RunID != report.RunID || events[1].Result != "succeeded" || events[1].Attempt != 1 ||
		events[1].Version != version || events[1].After != version || events[1].ErrorCode != "" {
		t.Fatalf("committed run should have one successful attempt and no synthetic failure: %+v", events)
	}

	retry, err := recovered.Up(ctx)
	if err != nil || len(retry.Applied) != 0 {
		t.Fatalf("already committed migration should not be replayed: report=%+v err=%v", retry, err)
	}
	if historyRow(ctx, t, db, version) != before || tableRowCount(ctx, t, db, schema, "commit_probe") != 1 ||
		len(readAudit(t, db)) != 2 {
		t.Fatal("retry changed committed history, data, or audit events")
	}
}

func openCommitFaultDB(t *testing.T, schema string, beforeCommit bool) (*sql.DB, *atomic.Bool) {
	t.Helper()
	dsn := dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	frame, err := (&pgproto3.Query{String: "commit"}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	var armed, dropped atomic.Bool
	armed.Store(true)
	config.AfterNetConnect = func(_ context.Context, _ *pgconn.Config, conn net.Conn) (net.Conn, error) {
		return &commitFaultConn{Conn: conn, commitFrame: frame, armed: &armed, dropped: &dropped, beforeCommit: beforeCommit}, nil
	}
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db, &dropped
}

// Inject one fault on the writer connection, after any TLS negotiation.
type commitFaultConn struct {
	net.Conn
	commitFrame  []byte
	armed        *atomic.Bool
	dropped      *atomic.Bool
	beforeCommit bool
	dropReply    atomic.Bool
}

func (c *commitFaultConn) Write(p []byte) (int, error) {
	if bytes.Equal(p, c.commitFrame) && c.armed.CompareAndSwap(true, false) {
		if c.beforeCommit {
			if err := c.Close(); err != nil {
				return 0, err
			}
			c.dropped.Store(true)
			return 0, io.ErrUnexpectedEOF
		}
		c.dropReply.Store(true)
	}
	return c.Conn.Write(p)
}

func (c *commitFaultConn) Read(p []byte) (int, error) {
	if !c.dropReply.Load() {
		return c.Conn.Read(p)
	}
	// The server must confirm COMMIT, but pgx must not see the reply.
	defer func() { _ = c.Close() }()
	frontend := pgproto3.NewFrontend(c.Conn, io.Discard)
	committed := false
	for {
		msg, err := frontend.Receive()
		if err != nil {
			return 0, err
		}
		switch msg := msg.(type) {
		case *pgproto3.CommandComplete:
			committed = string(msg.CommandTag) == "COMMIT"
		case *pgproto3.ReadyForQuery:
			if committed && msg.TxStatus == 'I' {
				c.dropped.Store(true)
				return 0, io.EOF
			}
			return 0, errors.New("test transport: missing successful COMMIT and idle session")
		case *pgproto3.ErrorResponse:
			return 0, pgconn.ErrorResponseToPgError(msg)
		}
	}
}
