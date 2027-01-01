package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/generator"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestRunWithoutArgsPrintsUsage(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := newTestApp(&stdout, &stderr).run(context.Background(), nil)
	if code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Fatalf("stderr = %q, want usage", stderr.String())
	}
}

func TestRunCreateUsesGenerator(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	app := newTestApp(&stdout, &stderr)
	app.createSQL = func(dir string, name string) (generator.MigrationFile, error) {
		if dir != "./db/migrations" {
			t.Fatalf("dir = %q, want ./db/migrations", dir)
		}
		if name != "add-users" {
			t.Fatalf("name = %q, want add-users", name)
		}

		return generator.MigrationFile{
			Path:    "db/migrations/20260720000000_add_users.sql",
			Version: "20260720000000",
			Name:    "add_users",
		}, nil
	}

	code := app.run(context.Background(), []string{
		"create",
		"--dir", "./db/migrations",
		"add-users",
	})
	if code != exitSuccess {
		t.Fatalf("exit code = %d, want %d; stderr = %q", code, exitSuccess, stderr.String())
	}
	if stdout.String() != "created db/migrations/20260720000000_add_users.sql\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestCreateVersionCollision(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	app := newTestApp(&stdout, &stderr)
	app.open = func(context.Context, string, holgut.Options) (migrator, error) {
		t.Fatal("create must not open a database")
		return nil, nil
	}
	clock := generator.ClockFunc(func() time.Time {
		return time.Date(2026, 7, 21, 3, 4, 5, 0, time.UTC)
	})
	app.createSQL = func(dir, name string) (generator.MigrationFile, error) {
		return generator.New(dir, clock).CreateSQL(name)
	}
	run := func(name string) int {
		stdout.Reset()
		stderr.Reset()
		return app.run(t.Context(), []string{"create", "--dir", dir, name})
	}
	want := "created " + filepath.Join(dir, "20260721030405_first.sql") + "\n"
	if code := run("first"); code != exitSuccess || stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("first create: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if code := run("second"); code != exitError || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "20260721030405") || !strings.Contains(stderr.String(), "retry") {
		t.Fatalf("second create: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestCreateHelpExplainsDraft(t *testing.T) {
	code, out, diag := runOffline(t, "create", "--help")
	if code != exitSuccess || out != "" || !strings.Contains(diag, "Up and Down") || !strings.Contains(diag, "holgut validate") {
		t.Fatalf("create help: exit %d, stdout %q, stderr %q", code, out, diag)
	}
}

func TestRunDBVersionPrintsBareVersion(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	app := newTestApp(&stdout, &stderr)
	app.open = func(_ context.Context, dsn string, opts holgut.Options) (migrator, error) {
		if dsn != "postgres://db" {
			t.Fatalf("dsn = %q, want postgres://db", dsn)
		}
		if opts.MigrationsDir != "./migrations" {
			t.Fatalf("MigrationsDir = %q, want ./migrations", opts.MigrationsDir)
		}

		return &fakeMigrator{dbVersion: "20260720000000"}, nil
	}

	code := app.run(context.Background(), []string{"dbversion", "--dsn", "postgres://db"})
	if code != exitSuccess {
		t.Fatalf("exit code = %d, want %d; stderr = %q", code, exitSuccess, stderr.String())
	}
	if stdout.String() != "20260720000000\n" {
		t.Fatalf("stdout = %q, want bare version", stdout.String())
	}
}

func TestRunUpPassesConfigAndPrintsReport(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	app := newTestApp(&stdout, &stderr)
	app.open = func(_ context.Context, dsn string, opts holgut.Options) (migrator, error) {
		if dsn != "postgres://db" {
			t.Fatalf("dsn = %q, want postgres://db", dsn)
		}
		if opts.MigrationsDir != "./custom" {
			t.Fatalf("MigrationsDir = %q, want ./custom", opts.MigrationsDir)
		}
		if opts.ExpectedDatabase != "db" || opts.ExpectedSchema != "app" {
			t.Fatalf("unexpected target %q.%q", opts.ExpectedDatabase, opts.ExpectedSchema)
		}
		if !opts.AllowNonUTF8 {
			t.Fatal("AllowNonUTF8 = false, want true")
		}
		if opts.AdvisoryLockTimeout != 750*time.Millisecond {
			t.Fatalf("AdvisoryLockTimeout = %v, want 750ms", opts.AdvisoryLockTimeout)
		}
		if opts.StatementTimeout != 20*time.Second || opts.LockTimeout != 100*time.Millisecond {
			t.Fatalf("transaction timeouts: %v, %v", opts.StatementTimeout, opts.LockTimeout)
		}

		return &fakeMigrator{
			upReport: holgut.Report{
				Applied: []holgut.MigrationSummary{{
					Version: "20260720000000",
					Name:    "init_schema",
				}},
			},
		}, nil
	}

	code := app.run(context.Background(), []string{
		"up",
		"--dsn", "postgres://db",
		"--dir", "./custom",
		"--expect-database", "db", "--expect-schema", "app",
		"--validate-utf8=false",
		"--advisory-lock-timeout", "750ms",
		"--statement-timeout", "20s", "--lock-timeout=100ms",
	})
	if code != exitSuccess {
		t.Fatalf("exit code = %d, want %d; stderr = %q", code, exitSuccess, stderr.String())
	}
	if stdout.String() != "applied 20260720000000 init_schema\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestTransactionTimeoutUsage(t *testing.T) {
	for _, args := range []string{
		"up --lock-timeout 0s", "down --statement-timeout 1ns", "redo --statement-timeout -1s",
		"up --dir --statement-timeout=10s", "up --lock-timeout=1s --lock-timeout=2s",
		"up --dry-run --statement-timeout=10s", "down --resume-run id --lock-timeout 3s",
		"status --lock-timeout 1s", "resume --version 20261231120000 --lock-timeout 1s",
		"up --statement-timeout $SECRET",
	} {
		t.Run(args, func(t *testing.T) {
			var out, stderr bytes.Buffer
			app := newTestApp(&out, &stderr)
			app.lookupEnv = func(key string) (string, bool) { return "private-value", key == "SECRET" }
			app.open = func(context.Context, string, holgut.Options) (migrator, error) {
				t.Fatal("opened a database for invalid timeout flags")
				return nil, nil
			}
			code := app.run(t.Context(), strings.Fields(args+" --dsn test"))
			if code != exitUsage || out.Len() != 0 || strings.Contains(stderr.String(), "private-value") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
		})
	}
}

func TestRunLockTimeout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	app := newTestApp(&stdout, &stderr)
	app.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
		if opts.AdvisoryLockTimeout != holgut.DefaultAdvisoryLockTimeout {
			t.Fatalf("unexpected default timeout: %s", opts.AdvisoryLockTimeout)
		}
		return &fakeMigrator{upErr: holgut.ErrAdvisoryLockTimeout}, nil
	}
	code := app.run(t.Context(), []string{"up", "--dsn", "postgres://db"})
	if code != exitError || stdout.Len() != 0 || !strings.Contains(stderr.String(), "advisory lock timeout") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestRunStatusFormatsUTC(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	location := time.FixedZone("ALMT", 6*60*60)
	updatedAt := time.Date(2026, 7, 20, 12, 30, 0, 12, location)

	app := newTestApp(&stdout, &stderr)
	app.open = func(context.Context, string, holgut.Options) (migrator, error) {
		return &fakeMigrator{
			statusRows: []holgut.StatusRow{{
				Version:    "20260720000000",
				Name:       "init_schema",
				Status:     holgut.StatusApplied,
				UpdatedAt:  updatedAt,
				DurationMS: 42,
			}},
		}, nil
	}

	code := app.run(context.Background(), []string{"status", "--dsn", "postgres://db"})
	if code != exitSuccess {
		t.Fatalf("exit code = %d, want %d; stderr = %q", code, exitSuccess, stderr.String())
	}

	output := stdout.String()
	if !strings.Contains(output, "UPDATED_AT") {
		t.Fatalf("stdout = %q, want table header", output)
	}
	if !strings.Contains(output, "2026-07-20T06:30:00.000000012Z") {
		t.Fatalf("stdout = %q, want UTC RFC3339Nano timestamp", output)
	}
}

func TestRunMissingDSNReturnsUsageCode(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := newTestApp(&stdout, &stderr).run(context.Background(), []string{"up"})
	if code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "missing dsn") {
		t.Fatalf("stderr = %q, want missing dsn", stderr.String())
	}
}

func TestRunOpenErrorReturnsExecutionCode(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	app := newTestApp(&stdout, &stderr)
	app.open = func(context.Context, string, holgut.Options) (migrator, error) {
		return nil, errors.New("boom")
	}

	code := app.run(context.Background(), []string{"up", "--dsn", "postgres://db"})
	if code != exitError {
		t.Fatalf("exit code = %d, want %d", code, exitError)
	}
	if !strings.Contains(stderr.String(), "open database") || strings.Contains(stderr.String(), "boom") {
		t.Fatalf("stderr = %q, want safe open error", stderr.String())
	}
}

func TestRunRejectsGoMigrationTypeForNow(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := newTestApp(&stdout, &stderr).run(context.Background(), []string{
		"up",
		"--dsn", "postgres://db",
		"--type", "go",
	})
	if code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "go migrations are not implemented in CLI yet") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func newTestApp(stdout *bytes.Buffer, stderr *bytes.Buffer) app {
	testApp := newApp(stdout, stderr)
	testApp.lookupEnv = func(string) (string, bool) {
		return "", false
	}
	testApp.open = func(context.Context, string, holgut.Options) (migrator, error) {
		return &fakeMigrator{}, nil
	}
	testApp.createSQL = func(string, string) (generator.MigrationFile, error) {
		return generator.MigrationFile{}, errors.New("unexpected createSQL call")
	}

	return testApp
}

type fakeMigrator struct {
	resumed, cancelled             string
	verboseCalls                   int
	plan                           holgut.Plan
	planErr                        error
	planCalls, upCalls, closeCalls int
	preflightCalls                 int
	upReport                       holgut.Report
	downReport                     holgut.Report
	redoReport                     holgut.Report
	statusRows                     []holgut.StatusRow
	dbVersion                      string
	closeErr                       error
	upErr                          error
	downErr                        error
	redoErr                        error
	statusErr                      error
	dbVersionErr                   error
}

func (m *fakeMigrator) Plan(context.Context) (holgut.Plan, error) {
	m.planCalls++
	return m.plan, m.planErr
}

func (m *fakeMigrator) Preflight(context.Context) (holgut.Plan, error) {
	m.preflightCalls++
	return m.plan, m.planErr
}

func (m *fakeMigrator) Up(context.Context) (holgut.Report, error) {
	m.upCalls++
	return m.upReport, m.upErr
}

func (m *fakeMigrator) Down(context.Context) (holgut.Report, error) {
	return m.downReport, m.downErr
}

func (m *fakeMigrator) Redo(context.Context) (holgut.Report, error) {
	return m.redoReport, m.redoErr
}

func (m *fakeMigrator) Resume(_ context.Context, v string) (holgut.Report, error) {
	m.resumed = v
	return m.upReport, m.upErr
}

func (m *fakeMigrator) CancelBatch(_ context.Context, v string) (holgut.Report, error) {
	m.cancelled = v
	return holgut.Report{}, m.upErr
}

func (m *fakeMigrator) Status(context.Context) ([]holgut.StatusRow, error) {
	return m.statusRows, m.statusErr
}

func (m *fakeMigrator) StatusVerbose(context.Context) ([]holgut.StatusRow, error) {
	m.verboseCalls++
	return m.statusRows, m.statusErr
}

func (m *fakeMigrator) AuditHistory(context.Context, holgut.AuditHistoryQuery) (holgut.AuditHistoryPage, error) {
	return holgut.AuditHistoryPage{SchemaVersion: 1, Events: []holgut.AuditEvent{}}, nil
}

func (m *fakeMigrator) DBVersion(context.Context) (string, error) {
	return m.dbVersion, m.dbVersionErr
}

func (m *fakeMigrator) Close() error {
	m.closeCalls++
	return m.closeErr
}
