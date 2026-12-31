package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func runOffline(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	app := newTestApp(&out, &diagnostic)
	app.open = func(context.Context, string, holgut.Options) (migrator, error) {
		t.Fatal("unexpected database connection")
		return nil, nil
	}
	code := app.run(t.Context(), args)
	return code, out.String(), diagnostic.String()
}

func TestValidateMergeConflict(t *testing.T) {
	dir := t.TempDir()
	const first = "20261231120000_orders.sql"
	const second = "20261231120000_users.sql"
	for _, name := range []string{second, first, "20261231235959_later.sql"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("-- +holgut Up\nSELECT 'private';\n-- +holgut Down\nSELECT 1;"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []string{"text", "json", "sarif"} {
		code, out, diag := runOffline(t, "validate", "--dir", dir, "--format", format)
		if code != exitError || diag != "" || strings.Contains(out, "private") || format != "text" && !json.Valid([]byte(out)) {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", format, code, out, diag)
		}
		for _, want := range []string{"HG_DUPLICATE_VERSION", first, second, "20270101000000", "never applied"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in %s", want, out)
			}
		}
	}
}

func TestValidateOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "20260701120000_users.sql")
	cfg := filepath.Join(dir, "holgut.yaml")
	if err := os.WriteFile(cfg, []byte("dsn: not-a-database\nmigrations_dir: "+dir+"\nvalidate_utf8: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("-- +holgut Up\nSELECT '\xff';\n-- +holgut Down\nSELECT 1;"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, diag := runOffline(t, "validate", "--strict", "--config", cfg, "--format=json")
	if code != exitSuccess || out != "{\"files\":1,\"errors\":0,\"warnings\":0,\"findings\":[]}\n" || diag != "" {
		t.Fatalf("validate: exit %d, stdout %q, stderr %q", code, out, diag)
	}
	code, out, diag = runOffline(t, "validate", "--config", cfg, "--validate-utf8=true")
	want := path + ":2:9: error HG_UTF8: invalid UTF-8 encoding\nfiles: 1, errors: 1, warnings: 0\n"
	if code != exitError || out != want || diag != "" {
		t.Fatalf("override: exit %d, stdout %q, stderr %q", code, out, diag)
	}
}

func TestValidateSafetyExceptions(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const file = "20261231000001_users.sql"
	const second = "20261231000002_items.sql"
	const up = "-- +holgut Up\nCREATE TABLE users(id int);\n"
	const down = "-- +holgut Down\nDROP TABLE users;"
	write(file, up+down)
	args := []string{"validate", "--dir", dir}
	code, out, diag := runOffline(t, args...)
	if code != exitSuccess || diag != "" || !strings.Contains(out, file+":4:1: warn HG001_DROP_TABLE [down]:") {
		t.Fatalf("warning: %d, %q, %q", code, out, diag)
	}
	args = append(args, "--strict", "--format=json")
	if code, _, _ = runOffline(t, args...); code != exitError {
		t.Fatalf("strict: code %d", code)
	}
	write("holgut.yaml", "safety_exceptions:\n  - file: "+file+"\n    direction: down\n    code: HG001_DROP_TABLE\n    reason: Undo table creation\n")
	args = append(args, "--config", filepath.Join(dir, "holgut.yaml"))
	code, out, diag = runOffline(t, args...)
	if code != exitSuccess || diag != "" || out != "{\"files\":1,\"errors\":0,\"warnings\":0,\"findings\":[]}\n" {
		t.Fatalf("approved warning: %d, %q, %q", code, out, diag)
	}
	write(file, "-- +holgut Up\nDROP TABLE t;\n"+down+"\nCOMMIT;")
	write(second, up+down)
	code, out, diag = runOffline(t, args...)
	var report struct {
		Errors, Warnings int
		Findings         []struct{ Direction, Code, Path string }
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if code != exitError || diag != "" || report.Errors != 1 || report.Warnings != 2 ||
		len(report.Findings) != 3 || report.Findings[0].Direction != "up" ||
		report.Findings[1].Code != "HG010_TRANSACTION_CONTROL" || report.Findings[1].Direction != "down" ||
		filepath.Base(report.Findings[2].Path) != second {
		t.Fatalf("exception scope: %d, %q, %q", code, out, diag)
	}
}

func TestValidateSameFindingsInTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "20260701120000_draft.sql")
	if err := os.WriteFile(path, []byte("-- +holgut Up\n\n-- +holgut Down\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := runOffline(t, "validate", "--format", "json", "--dir", dir)
	if code != exitError || diag != "" {
		t.Fatalf("exit %d, stderr %q", code, diag)
	}
	var report struct {
		Files, Errors, Warnings int
		Findings                []struct {
			Path, Severity, Code, Message string
			Line, Column                  int
		}
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("JSON stdout: %v", err)
	}
	if report.Files != 1 || report.Errors != 2 || report.Warnings != 0 || len(report.Findings) != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
	var want bytes.Buffer
	for i, f := range report.Findings {
		if f.Path != path || f.Line != 2*i+1 || f.Column != 1 || f.Severity != "error" ||
			f.Code != []string{"HG_EMPTY_UP", "HG_EMPTY_DOWN"}[i] || f.Message == "" {
			t.Fatalf("unexpected finding: %+v", f)
		}
		fmt.Fprintf(&want, "%s:%d:%d: %s %s: %s\n", f.Path, f.Line, f.Column, f.Severity, f.Code, f.Message)
	}
	want.WriteString("files: 1, errors: 2, warnings: 0\n")
	code, out, diag = runOffline(t, "validate", "--dir", dir)
	if code != exitError || out != want.String() || diag != "" {
		t.Fatalf("text: exit %d, stdout %q, stderr %q", code, out, diag)
	}
}

func TestValidateStrictOnlyChangesExitCode(t *testing.T) {
	dir := t.TempDir()
	for _, format := range []string{"text", "json", "sarif"} {
		args := []string{"validate", "--dir", dir, "--format", format}
		code, out, diag := runOffline(t, args...)
		if code != exitSuccess || out == "" || diag != "" {
			t.Fatalf("warning: exit %d, stdout %q, stderr %q", code, out, diag)
		}
		strictCode, strictOut, strictDiag := runOffline(t, append(args, "--strict")...)
		if strictCode != exitError || strictOut != out || strictDiag != "" {
			t.Fatalf("strict: exit %d, stdout %q, stderr %q", strictCode, strictOut, strictDiag)
		}
	}
}

func TestValidateUsage(t *testing.T) {
	for _, args := range [][]string{
		{"validate", "--format", "yaml"},
		{"validate", "--format", "help"},
		{"validate", "--format"},
		{"validate", "--strict=bad"},
		{"validate", "--dir="},
		{"validate", "--type", "go"},
		{"validate", "file.sql"},
		{"create", "--format=json", "demo"},
		{"plan", "--format=sarif", "--dsn", "unused"},
		{"status", "--format=sarif", "--dsn", "unused"},
		{"up", "--strict", "--dsn", "unused"},
	} {
		code, out, diag := runOffline(t, args...)
		if code != exitUsage || out != "" || diag == "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, diag)
		}
	}
}

func TestValidateHelp(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "help"} {
		code, out, diag := runOffline(t, "validate", arg)
		if code != exitSuccess || out != "" || !strings.Contains(diag, "holgut validate [flags] [--format text|json|sarif]") {
			t.Errorf("validate %s: exit %d, stdout %q, stderr %q", arg, code, out, diag)
		}
	}
}

type brokenOutput struct{ err error }

func (w brokenOutput) Write([]byte) (int, error) { return 0, w.err }

func TestValidateOutputFailure(t *testing.T) {
	dir := t.TempDir()
	for _, format := range []string{"text", "json", "sarif"} {
		var stdout, stderr bytes.Buffer
		app := newTestApp(&stdout, &stderr)
		app.stdout = brokenOutput{errors.New("broken pipe")}
		code := app.run(t.Context(), []string{"validate", "--dir", dir, "--format", format})
		if code != exitError || stderr.String() != "write validation report: broken pipe\n" {
			t.Errorf("%s: exit %d, stderr %q", format, code, stderr.String())
		}
	}
}
