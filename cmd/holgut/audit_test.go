package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestAuditJSONLogs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	app := newTestApp(&stdout, &stderr)
	app.open = func(ctx context.Context, dsn string, opts holgut.Options) (migrator, error) {
		if opts.Actor != "ci" || opts.Environment != "dev" || opts.TraceID != "request" || opts.GitSHA != "abc1234" || opts.Logger == nil {
			t.Fatal("missing logger or audit metadata")
		}
		e := audit.Event{RunID: "run", Result: audit.Failed, ErrorCode: "22012", Direction: "up"}
		e.Log(ctx, opts.Logger)
		return &fakeMigrator{upErr: errors.New(dsn + " SELECT private_value")}, nil
	}
	code := app.run(t.Context(), []string{"up", "--dsn", "private-dsn", "--log-format=json", "--actor", "ci", "--environment", "dev", "--trace-id", "request", "--git-sha", "abc1234"})
	if code != exitError || stdout.Len() != 0 || strings.Contains(stderr.String(), "private") {
		t.Fatalf("unsafe execution output or wrong code: %d", code)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("logs: %q", lines)
	}
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		at, ok := record["time"].(string)
		if !ok || !strings.HasSuffix(at, "Z") || record["level"] != "ERROR" || record["error_code"] == nil {
			t.Fatalf("unexpected record: %v", record)
		}
	}
}

func TestLifecycleFailureCorrelatesCLIDiagnostic(t *testing.T) {
	var stdout, stderr bytes.Buffer
	a := newTestApp(&stdout, &stderr)
	a.logger = newAuditLogger(&stderr, "json")
	code := a.printReport("up", holgut.Report{InvocationID: "invocation"}, holgut.ErrAdvisoryLockTimeout)
	var record map[string]any
	if err := json.Unmarshal(stderr.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if code != exitError || stdout.Len() != 0 || record["invocation_id"] != "invocation" || record["run_id"] != nil ||
		record["error_code"] != "ADVISORY_LOCK_TIMEOUT" {
		t.Fatalf("code=%d stdout=%q record=%v", code, stdout.String(), record)
	}
}

func TestConflictDiagnosticsDoNotEchoDriverErrors(t *testing.T) {
	const version = "20260101000000"
	conflict := domain.HistoryConflict(
		domain.VersionRecord{Version: version, Name: "previous", Checksum: "private invalid checksum"},
		domain.Migration{Version: version, Name: "edited"},
	)
	err := errors.Join(conflict, errors.New("private-target: SELECT private_data"))
	code, out, diag := runPreview(t, &fakeMigrator{planErr: err}, "plan", "--format=json")
	if code != exitError || out != "" || strings.Contains(diag, "private") ||
		!strings.Contains(diag, "HG_CHANGED_MIGRATION") || !strings.Contains(diag, "previous") || !strings.Contains(diag, "edited") {
		t.Fatalf("plan: %d %q %q", code, out, diag)
	}
	var stdout, stderr bytes.Buffer
	a := newTestApp(&stdout, &stderr)
	a.open = func(context.Context, string, holgut.Options) (migrator, error) {
		return &fakeMigrator{upErr: err}, nil
	}
	code = a.run(t.Context(), []string{"up", "--dsn", "private-target", "--log-format=json"})
	var record map[string]string
	if code != exitError || stdout.Len() != 0 || strings.Contains(stderr.String(), "private") ||
		json.Unmarshal(stderr.Bytes(), &record) != nil || record["error_code"] != "HG_CHANGED_MIGRATION" ||
		!strings.Contains(record["msg"], version) {
		t.Fatalf("up: %d %q %q", code, stdout.String(), stderr.String())
	}
	stderr.Reset()
	a.databaseError("up", errors.Join(err, holgut.ErrOutcomeUnknown))
	if !strings.Contains(stderr.String(), "outcome unknown") || strings.Contains(stderr.String(), "edited") {
		t.Fatalf("outcome ambiguity must take precedence: %s", stderr.String())
	}
}

func TestRedoPrintsOnlyCommittedStepsInOrder(t *testing.T) {
	step := holgut.MigrationSummary{Version: "20261231001000", Name: "example"}
	for _, failed := range []bool{false, true} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		report := holgut.Report{RolledBack: []holgut.MigrationSummary{step}}
		want := "rolled back 20261231001000 example\n"
		code := exitSuccess
		var err error
		if failed {
			code, err = exitError, errors.New("private failure")
		} else {
			report.Applied = []holgut.MigrationSummary{step}
			want += "applied 20261231001000 example\n"
		}
		if got := a.printReport("redo", report, err); got != code || out.String() != want || strings.Contains(diag.String(), "private") {
			t.Fatalf("redo output: %d %q %q", got, out.String(), diag.String())
		}
	}
}

func TestTargetMismatchHidesUserSuppliedValue(t *testing.T) {
	var out, diag bytes.Buffer
	a := newTestApp(&out, &diag)
	a.databaseError("preflight failed", &engine.TargetError{Kind: "schema", Expected: "private-value", Actual: "public"})
	if !strings.Contains(diag.String(), "unexpected schema") || !strings.Contains(diag.String(), "public") ||
		strings.Contains(diag.String(), "private-value") {
		t.Fatalf("unexpected mismatch diagnostic: %q", diag.String())
	}
}

func TestInvalidAuditArgsBeforeOpen(t *testing.T) {
	for _, args := range [][]string{
		{"up", "--log-format=xml"}, {"redo", "--actor", "postgres://db"}, {"down", "--git-sha", "broken"},
		{"status", "--format", "bad"}, {"plan", "--verbose"}, {"up", "--actor", "--dry-run"},
	} {
		code, out, diag := runOffline(t, append(args, "--dsn", "db")...)
		if code != exitUsage || out != "" || diag == "" {
			t.Fatalf("%v: %d %q %q", args, code, out, diag)
		}
	}
}

func TestStatusVerbose(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		var stdout, stderr bytes.Buffer
		app := newTestApp(&stdout, &stderr)
		m := &fakeMigrator{statusRows: []holgut.StatusRow{{
			Version: "20261231001000", Name: "test", Checksum: "checksum", Status: holgut.StatusApplied,
			ErrorMessage: "legacy private query", LatestEvent: &holgut.AuditEvent{
				RunID: "run-id", Direction: "down", Result: "failed", ErrorCode: "22012", Attempt: 2, Time: time.Now().UTC(),
			},
		}}}
		app.open = func(context.Context, string, holgut.Options) (migrator, error) { return m, nil }
		code := app.run(t.Context(), []string{"status", "--dsn", "db", "--verbose", "--format", format})
		out := stdout.String()
		if code != exitSuccess || stderr.Len() != 0 || m.verboseCalls != 1 || m.closeCalls != 1 || strings.Contains(out, "private") {
			t.Fatalf("status: %d %q %q", code, out, stderr.String())
		}
		for _, part := range []string{"applied", "failed", "run-id", "checksum", "22012"} {
			if !strings.Contains(out, part) {
				t.Errorf("missing %s in %s", part, out)
			}
		}
		if format == "json" && (!json.Valid(stdout.Bytes()) || !strings.Contains(out, `"schema_version":1`)) {
			t.Fatal(out)
		}
	}
	want := errors.New("pipe")
	if err := writeVerboseStatus(brokenOutput{want}, nil); !errors.Is(err, want) {
		t.Fatalf("verbose write: %v", err)
	}
	if err := writeStatusJSON(brokenOutput{want}, nil); !errors.Is(err, want) {
		t.Fatalf("JSON write: %v", err)
	}
}
