package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func samplePlan() holgut.Plan {
	return holgut.Plan{
		Database: "db", Schema: "app", SearchPath: []string{"pg_catalog", "app"},
		HasHistory: true, CurrentVersion: "20261231000001", TargetVersion: "20261231000002",
		Pending: []holgut.PlanStep{{
			Version: "20261231000002", Name: "cleanup", Type: holgut.MigrationTypeSQL, Checksum: "abc",
			Findings: []holgut.PlanFinding{{
				Path: "migrations/20261231000002_cleanup.sql", Line: 2, Column: 1,
				Code: "HG004_TRUNCATE", Direction: "up", Severity: "warn", Message: "all rows",
			}},
		}},
	}
}

func runPreview(t *testing.T, m *fakeMigrator, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	app := newTestApp(&stdout, &stderr)
	app.open = func(_ context.Context, dsn string, _ holgut.Options) (migrator, error) {
		if dsn != "private-target" {
			t.Fatal("unexpected DSN")
		}
		return m, nil
	}
	code := app.run(t.Context(), append(args, "--dsn", "private-target"))
	if m.planCalls+m.preflightCalls != 1 || (m.preflightCalls == 1) != (args[0] == "preflight") || m.upCalls != 0 || m.closeCalls != 1 {
		t.Fatalf("%v: Plan=%d Preflight=%d Up=%d Close=%d", args, m.planCalls, m.preflightCalls, m.upCalls, m.closeCalls)
	}
	if strings.Contains(stdout.String()+stderr.String(), "private-target") {
		t.Fatal("DSN leaked")
	}
	return code, stdout.String(), stderr.String()
}

func TestRiskReportInAllPreviews(t *testing.T) {
	plan := samplePlan()
	size, rows := int64(32768), int64(0)
	plan.Pending[0].RiskLevel = "critical"
	plan.Pending[0].Findings = nil
	r := holgut.OperationRisk{
		Operation: "TRUNCATE", Line: 2, Level: "critical", Lock: "ACCESS EXCLUSIVE",
		Rewrite: "not_expected", Statistics: "estimated", EstimatedBytes: &size,
		EstimatedRows: &rows, Recommendation: "Review recovery.",
		DependenciesPartial: true,
		Dependencies: []holgut.Dependency{
			{Kind: "foreign_key", Schema: "sales", Name: "orders", Constraint: "fk_item"},
			{Kind: "view", Schema: "app", Name: "stock\nreport"},
		},
	}
	r.Schema, r.Table = "app", "items"
	plan.Pending[0].Risks = []holgut.OperationRisk{r}
	for _, args := range [][]string{{"plan", "--strict"}, {"up", "--dry-run", "--strict"}, {"preflight", "--strict"}} {
		code, out, diag := runPreview(t, &fakeMigrator{plan: plan}, args...)
		if code != exitSuccess || diag != "" {
			t.Fatalf("%v: %d %q", args, code, diag)
		}
		for _, part := range []string{
			"risk: critical", `schema="app" table="items"`, "lock=ACCESS EXCLUSIVE",
			"estimated_bytes=32768 estimated_rows=0", "Review recovery.", "dependencies: 2 visible (partial)",
			`foreign_key schema="sales" name="orders" constraint="fk_item"`, `view schema="app" name="stock\nreport"`,
		} {
			if !strings.Contains(out, part) {
				t.Errorf("%v: missing %q in %q", args, part, out)
			}
		}
		code, out, diag = runPreview(t, &fakeMigrator{plan: plan}, append(args, "--format=json")...)
		var decoded holgut.Plan
		if code != exitSuccess || diag != "" || json.Unmarshal([]byte(out), &decoded) != nil || len(decoded.Pending) != 1 ||
			decoded.Pending[0].RiskLevel != "critical" || len(decoded.Pending[0].Risks) != 1 || decoded.Pending[0].Risks[0].Table != "items" {
			t.Fatalf("%v: %d %q %q", args, code, out, diag)
		}
		got := decoded.Pending[0].Risks[0]
		if !got.DependenciesPartial || !slices.Equal(got.Dependencies, r.Dependencies) ||
			!strings.Contains(out, `"dependencies_partial":true`) || !strings.Contains(out, `"constraint":"fk_item"`) {
			t.Errorf("%v: incomplete dependency report: %s", args, out)
		}
	}
}

func TestObjectChecksAreAdvisory(t *testing.T) {
	plan := samplePlan()
	plan.Pending[0].Findings = nil
	r := holgut.OperationRisk{
		Operation: "CREATE INDEX", IndexName: "idx\nitems", Guard: "IF NOT EXISTS",
		ObjectCheck: &holgut.ObjectCheck{Status: "missing", Message: "Target not found.", Planned: true},
	}
	r.Table = "items"
	plan.Pending[0].Risks = []holgut.OperationRisk{r}
	for _, args := range [][]string{{"plan", "--strict"}, {"up", "--dry-run", "--strict"}, {"preflight", "--strict"}} {
		code, out, diag := runPreview(t, &fakeMigrator{plan: plan}, args...)
		if code != exitSuccess || diag != "" || !strings.Contains(out, `index="idx\nitems" guard="IF NOT EXISTS"`) ||
			!strings.Contains(out, "object: missing (planned): Target not found.") {
			t.Fatalf("%v: %d %q %q", args, code, out, diag)
		}
		code, out, diag = runPreview(t, &fakeMigrator{plan: plan}, append(args, "--format=json")...)
		if code != exitSuccess || diag != "" || !json.Valid([]byte(out)) ||
			!strings.Contains(out, `"object_check":{"status":"missing"`) || !strings.Contains(out, `"planned":true`) ||
			!strings.Contains(out, `"index_name":"idx\nitems"`) || !strings.Contains(out, `"guard":"IF NOT EXISTS"`) {
			t.Fatalf("%v: %d %q %q", args, code, out, diag)
		}
	}
}

func TestDependencyCoverageInPlan(t *testing.T) {
	for _, tc := range []struct {
		deps       []holgut.Dependency
		text, json string
	}{
		{nil, "dependencies: not checked", `"dependencies":null`},
		{[]holgut.Dependency{}, "dependencies: 0", `"dependencies":[]`},
	} {
		plan := samplePlan()
		r := holgut.OperationRisk{Operation: "DROP TABLE", Dependencies: tc.deps}
		r.Table = "orders"
		plan.Pending[0].Risks = []holgut.OperationRisk{r}
		for format, want := range map[string]string{"text": tc.text, "json": tc.json} {
			var out bytes.Buffer
			if err := writePlan(&out, format, plan); err != nil || !strings.Contains(out.String(), want) {
				t.Errorf("want %s in %s: %v", want, out.String(), err)
			}
		}
	}
}

func TestPlanAndDryRunAreEquivalent(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		code, out, diag := runPreview(t, &fakeMigrator{plan: samplePlan()}, "plan", "--format", format)
		if code != exitSuccess || diag != "" || !strings.Contains(out, "HG004_TRUNCATE") {
			t.Fatalf("plan: %d %q %q", code, out, diag)
		}
		for _, args := range [][]string{
			{"up", "--format", format, "--dry-run"},
			{"up", "--dry-run", "--strict", "--format", format},
			{"plan", "--strict", "--format", format},
		} {
			got, text, stderr := runPreview(t, &fakeMigrator{plan: samplePlan()}, args...)
			want := exitSuccess
			if slices.Contains(args, "--strict") {
				want = exitError
			}
			if text != out || stderr != "" || got != want {
				t.Fatalf("%v: %d %q %q", args, got, text, stderr)
			}
		}
		if format == "json" {
			var plan holgut.Plan
			if err := json.Unmarshal([]byte(out), &plan); err != nil || len(plan.Pending) != 1 ||
				plan.Pending[0].Version != plan.TargetVersion || plan.CurrentVersion != "20261231000001" {
				t.Fatalf("JSON plan: %s, %v", out, err)
			}
		}
	}
}

func TestPlanSafetyException(t *testing.T) {
	path := filepath.Join(t.TempDir(), "holgut.yaml")
	const yaml = "safety_exceptions:\n  - file: 20261231000002_cleanup.sql\n    direction: up\n    code: HG004_TRUNCATE\n    reason: Clear staging\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := runPreview(t, &fakeMigrator{plan: samplePlan()}, "plan", "--config", path, "--strict")
	if code != exitSuccess || diag != "" || strings.Contains(out, "HG004_TRUNCATE") {
		t.Fatalf("unexpected exception output: %d %q %q", code, out, diag)
	}
}

func TestPlanFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    fakeMigrator
		want string
	}{
		{"read", fakeMigrator{planErr: errors.New("unavailable")}, "plan failed: MIGRATION_ERROR\n"},
		{"close", fakeMigrator{plan: samplePlan(), closeErr: errors.New("close")}, "close database: MIGRATION_ERROR\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, diag := runPreview(t, &tc.m, "up", "--dry-run")
			if code != exitError || diag != tc.want || tc.m.planErr != nil && out != "" {
				t.Fatalf("exit %d output %q diagnostics %q", code, out, diag)
			}
		})
	}
	m := &fakeMigrator{plan: samplePlan(), planErr: holgut.ErrTransactionControl}
	m.plan.Pending[0].Findings[0].Code = "HG010_TRANSACTION_CONTROL"
	m.plan.Pending[0].Findings[0].Severity = "error"
	code, out, diag := runPreview(t, m, "plan", "--format=json")
	if code != exitError || diag != "" || !json.Valid([]byte(out)) || !strings.Contains(out, "HG010_TRANSACTION_CONTROL") {
		t.Fatalf("blocked plan: %d %q %q", code, out, diag)
	}
	untracked := holgut.Plan{UntrackedSchema: true}
	code, out, diag = runPreview(t, &fakeMigrator{plan: untracked}, "plan", "--strict")
	if code != exitError || diag != "" || !strings.Contains(out, "no baseline assumed") {
		t.Fatalf("untracked schema: %d %q %q", code, out, diag)
	}
}

func TestPlanUsageBeforeOpen(t *testing.T) {
	for _, args := range [][]string{
		{"preflight"}, {"preflight", "--dsn", "db", "--format", "xml"},
		{"preflight", "--dsn", "db", "--dry-run"}, {"preflight", "--dsn", "db", "--expect-schema="},
		{"plan"}, {"up", "--dry-run"}, {"plan", "--dsn", "db", "extra"},
		{"plan", "--dsn", "db", "--format", "help"}, {"up", "--dsn", "db", "--dry-run=false"},
		{"up", "--dsn", "db", "--dry-run", "--format", "xml"},
		{"up", "--dsn", "db", "--format", "json"}, {"down", "--dsn", "db", "--dry-run"},
		{"up", "--dsn", "db", "--dir", "--dry-run"},
		{"plan", "--dsn", "db", "--type", "go"}, {"plan", "--dsn", "db", "--dir="},
	} {
		code, out, diag := runOffline(t, args...)
		if code != exitUsage || out != "" || diag == "" {
			t.Errorf("%v: %d %q %q", args, code, out, diag)
		}
	}
}

func TestPreflightOutput(t *testing.T) {
	plan := samplePlan()
	plan.Preflight = &holgut.PreflightReport{Role: "reader", WriteIssues: []string{"missing INSERT"}}
	for _, format := range []string{"text", "json"} {
		m := &fakeMigrator{plan: plan, planErr: holgut.ErrPreflight}
		code, out, diag := runPreview(t, m, "preflight", "--format", format)
		if code != exitError || diag != "" || !strings.Contains(out, "reader") ||
			!strings.Contains(out, "missing INSERT") || !strings.Contains(out, "HG004_TRUNCATE") {
			t.Fatalf("blocked preflight: %d %q %q", code, out, diag)
		}
		if format == "json" && !json.Valid([]byte(out)) {
			t.Fatalf("invalid JSON: %s", out)
		}
	}
	plan.Preflight.WriteIssues = []string{}
	code, out, diag := runPreview(t, &fakeMigrator{plan: plan}, "preflight", "--format=json")
	if code != exitSuccess || diag != "" || !strings.Contains(out, `"write_issues":[]`) {
		t.Fatalf("preflight: %d %q %q", code, out, diag)
	}
	code, out, diag = runPreview(t, &fakeMigrator{plan: plan}, "preflight", "--strict")
	if code != exitError || diag != "" || !strings.Contains(out, "HG004_TRUNCATE") {
		t.Fatalf("strict preflight: %d %q %q", code, out, diag)
	}
	code, out, diag = runPreview(t, &fakeMigrator{planErr: holgut.ErrPreflight}, "preflight")
	if code != exitError || out != "" || !strings.Contains(diag, "preflight failed:") {
		t.Fatalf("unreadable target: %d %q %q", code, out, diag)
	}
}

func TestPlanWriteError(t *testing.T) {
	want := errors.New("broken output")
	for _, format := range []string{"text", "json"} {
		if err := writePlan(brokenOutput{want}, format, samplePlan()); !errors.Is(err, want) {
			t.Errorf("%s write error = %v", format, err)
		}
	}
}
