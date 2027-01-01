package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5"
)

const rehearsalDatabase = "holgut_rehearsal"

func TestPostgresRecoveryRehearsal(t *testing.T) {
	cli := os.Getenv("HOLGUT_REHEARSAL_CLI")
	if cli == "" {
		t.Skip("run make rehearse-recovery for the isolated CLI rehearsal")
	}
	config, err := pgx.ParseConfig(os.Getenv(postgresDSNEnv))
	if err != nil || config.Host != "127.0.0.1" || config.Database != rehearsalDatabase || len(config.Fallbacks) != 0 {
		t.Fatal("rehearsal requires a direct connection to its disposable loopback PostgreSQL")
	}
	const version = "20270102010101"
	for _, tc := range []struct {
		name, state, dbVersion, decision string
		beforeCommit                     bool
		initialEvents                    int
	}{
		{"before_commit", "pending", "", "retry after confirming rollback", true, 1},
		{"lost_commit_reply", "applied", version, "do not replay; already applied", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, db, schema := isolatedPostgres(t)
			observer, key := lockTestSession(ctx, t, db)
			dir := t.TempDir()
			writeSQL(t, dir, version, "CREATE TABLE recovery_probe (id int PRIMARY KEY); INSERT INTO recovery_probe VALUES (1);",
				"DROP TABLE recovery_probe;")
			writer, injected := openCommitFaultDB(t, schema, tc.beforeCommit)
			var logs bytes.Buffer
			m, err := holgut.New(writer, holgut.Options{
				MigrationsDir: dir, ExpectedDatabase: rehearsalDatabase, ExpectedSchema: schema, AdvisoryLockID: key,
				Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
			})
			if err != nil {
				t.Fatal(err)
			}
			report, err := m.Up(ctx)
			if !errors.Is(err, holgut.ErrOutcomeUnknown) || !injected.Load() || len(report.Applied) != 0 {
				t.Fatalf("expected an injected disconnect and unknown outcome: report=%+v err=%v", report, err)
			}
			assertLockAvailable(ctx, t, observer, key)
			runID := rehearsalRunID(t, logs.Bytes())
			if runID == "" || runID != report.RunID {
				t.Fatalf("run ID from logs = %q, report = %q", runID, report.RunID)
			}
			t.Logf("run_id=%s version=%s target_schema=%s", runID, version, schema)

			dsn := dsnWithSearchPath(t, os.Getenv(postgresDSNEnv), schema)
			args := []string{"--dsn", dsn, "--expect-database", rehearsalDatabase, "--expect-schema", schema}
			page := rehearsalAudit(t, ctx, cli, args, version, runID)
			if len(page.Events) != tc.initialEvents || page.Events[len(page.Events)-1].Result != "started" ||
				(!tc.beforeCommit && page.Events[0].Result != "succeeded") {
				t.Fatalf("unexpected evidence for original run: %+v", page.Events)
			}
			status := rehearsalCLI(t, ctx, cli, "status", args, "--dir", dir, "--strict", "--verbose", "--format", "json")
			var rows struct {
				Migrations []struct {
					Version, Status, Checksum string
				}
			}
			if err := json.Unmarshal(status, &rows); err != nil || len(rows.Migrations) != 1 ||
				rows.Migrations[0].Version != version || rows.Migrations[0].Status != tc.state ||
				rows.Migrations[0].Checksum == "" || rows.Migrations[0].Checksum != page.Events[0].Checksum {
				t.Fatalf("unexpected strict history: %s (%v)", status, err)
			}
			dbVersion := strings.TrimSpace(string(rehearsalCLI(t, ctx, cli, "dbversion", args, "--dir", dir)))
			if dbVersion != tc.dbVersion {
				t.Fatalf("dbversion=%q, want %q", dbVersion, tc.dbVersion)
			}
			exists := tableExists(ctx, t, db, schema, "recovery_probe")
			historyCount := tableRowCount(ctx, t, db, schema, "holgut_schema_migrations")
			if exists == tc.beforeCommit || historyCount != tc.initialEvents-1 {
				t.Fatalf("probe exists=%t history rows=%d before commit=%t", exists, historyCount, tc.beforeCommit)
			}
			var before string
			if exists {
				assertRecoveryProbe(t, ctx, observer)
				before = historyRow(ctx, t, db, version)
			}
			t.Logf("status=%s dbversion=%q probe_exists=%t history_rows=%d; decision: %s",
				tc.state, dbVersion, exists, historyCount, tc.decision)

			if !tc.beforeCommit {
				t.Log("checking the no-op only in this sandbox with no other pending migrations")
			}
			rehearsalCLI(t, ctx, cli, "up", args, "--dir", dir)
			assertRecoveryProbe(t, ctx, observer)
			events := readAudit(t, db)
			if tc.beforeCommit {
				if len(events) != 3 || events[1].RunID == runID || events[1].RunID == "" ||
					events[1].Result != "started" || events[1].Attempt != 2 ||
					events[2].RunID != events[1].RunID || events[2].Result != "succeeded" || events[2].Attempt != 2 {
					t.Fatalf("expected exactly one successful retry: %+v", events)
				}
			} else if len(events) != 2 || historyRow(ctx, t, db, version) != before {
				t.Fatal("sandbox no-op changed committed history or audit")
			}
			t.Logf("verified final probe value and %d audit events", len(events))
		})
	}
}

func rehearsalRunID(t *testing.T, logs []byte) string {
	t.Helper()
	for line := range bytes.SplitSeq(bytes.TrimSpace(logs), []byte("\n")) {
		var record struct {
			Event   string
			Result  string
			RunID   string `json:"run_id"`
			Code    string `json:"error_code"`
			Applied int
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if record.Event == "migration_run_finished" {
			if record.Result != "unknown" || record.Code != "OUTCOME_UNKNOWN" || record.Applied != 0 {
				t.Fatalf("unexpected lifecycle result: %+v", record)
			}
			return record.RunID
		}
	}
	t.Fatal("expected a migration_run_finished log")
	return ""
}

func rehearsalAudit(t *testing.T, ctx context.Context, cli string, args []string, version, runID string) holgut.AuditHistoryPage {
	t.Helper()
	out := rehearsalCLI(t, ctx, cli, "audit", args, "--run-id", runID, "--version", version, "--format", "json")
	var page holgut.AuditHistoryPage
	if err := json.Unmarshal(out, &page); err != nil || !page.JournalExists || page.NextBeforeEventID != 0 {
		t.Fatalf("unexpected audit page: %s (%v)", out, err)
	}
	for _, e := range page.Events {
		if e.RunID != runID || e.Version != version || e.Direction != "up" || e.Attempt != 1 {
			t.Fatalf("unrelated audit event: %+v", e)
		}
		t.Logf("audit event_id=%d attempt=%d result=%s", e.EventID, e.Attempt, e.Result)
	}
	return page
}

func rehearsalCLI(t *testing.T, ctx context.Context, cli, command string, common []string, flags ...string) []byte {
	t.Helper()
	args := append([]string{command}, common...)
	cmd := exec.CommandContext(ctx, cli, append(args, flags...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("holgut %s failed: %v: %s", command, err, &stderr)
	}
	return out
}

func assertRecoveryProbe(t *testing.T, ctx context.Context, conn *sql.Conn) {
	t.Helper()
	var n, expected int
	if err := conn.QueryRowContext(ctx, "SELECT count(*), count(*) FILTER (WHERE id = 1) FROM recovery_probe").Scan(&n, &expected); err != nil {
		t.Fatal(err)
	}
	if n != 1 || expected != 1 {
		t.Fatalf("expected exactly the probe row with id=1, got total=%d matching=%d", n, expected)
	}
}
