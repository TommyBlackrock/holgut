package source

import (
	"errors"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlsafety"
)

func TestSQLSafetyBeforeExecution(t *testing.T) {
	dir := t.TempDir()
	const filename = "20261231123456_users.sql"
	src := NewSQL(dir, false)
	writeFile(t, dir, filename, "-- +holgut Up\nSELECT 1;\n  COMMIT;\n-- +holgut Down\nDROP TABLE users;")
	report, err := src.Validate(t.Context())
	if err != nil || report.Errors != 1 || report.Warnings != 1 || len(report.Findings) != 2 {
		t.Fatalf("validate: %+v, %v", report, err)
	}
	first, second := report.Findings[0], report.Findings[1]
	if first.Direction != domain.DirectionUp || first.Line != 3 || first.Column != 3 ||
		!errors.Is(first, sqlsafety.ErrTransactionControl) || second.Direction != domain.DirectionDown ||
		second.Code != "HG001_DROP_TABLE" || second.Severity != "warn" {
		t.Fatalf("unexpected safety report: %+v", report)
	}
	migrations, err := src.All(t.Context())
	if err != nil || len(migrations) != 1 || !errors.Is(migrations[0].UpBlocked, sqlsafety.ErrTransactionControl) ||
		migrations[0].DownBlocked != nil {
		t.Fatalf("expected only up blocked: %+v, %v", migrations, err)
	}
}

func TestOnlyPlanCollectsUpRisks(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20261231123456_users.sql",
		"-- +holgut Up\nUPDATE users SET active = true;\n-- +holgut Down\nDROP TABLE users;")
	src := NewSQL(dir, false)
	exec, err := src.All(t.Context())
	if err != nil || len(exec) != 1 || len(exec[0].UpRisks) != 0 {
		t.Fatalf("execution: %+v, %v", exec, err)
	}
	plan, err := src.AllForPlan(t.Context())
	if err != nil || len(plan) != 1 || len(plan[0].UpRisks) != 1 {
		t.Fatalf("preview: %+v, %v", plan, err)
	}
	if r := plan[0].UpRisks[0]; r.Operation != "UPDATE" || r.Level != "high" || r.Line != 2 {
		t.Fatalf("up risk: %+v", r)
	}
	if exec[0].Checksum != plan[0].Checksum || exec[0].UpSQL != plan[0].UpSQL || exec[0].DownSQL != plan[0].DownSQL {
		t.Fatal("assessment changed migration content")
	}
}

func TestSafetyUsesExecutedSectionAndFileCoordinates(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20261231123456_users.sql",
		"\ufeff-- +holgut Up\r\n\u00a0COMMIT;\r\n-- +holgut Down\r\nSELECT '日本'; DELETE FROM users;")
	report, err := NewSQL(dir, false).Validate(t.Context())
	if err != nil || len(report.Findings) != 2 {
		t.Fatalf("Validate() = %+v, %v", report, err)
	}
	up, down := report.Findings[0], report.Findings[1]
	if up.Line != 2 || up.Column != 2 || up.Code != "HG010_TRANSACTION_CONTROL" ||
		down.Line != 4 || down.Column != 14 || down.Code != "HG006_DELETE_WITHOUT_WHERE" {
		t.Fatalf("unexpected findings: %+v", report.Findings)
	}
}
