package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Decode the wire format independently of the writer's JSON tags.
type validationRun struct {
	Tool struct {
		Driver struct {
			Name  string
			Rules []struct{ ID string }
		}
	}
	ColumnKind string
	Properties struct{ Files, Errors, Warnings int }
	Results    []struct {
		RuleID     string
		RuleIndex  *int
		Level      string
		Message    struct{ Text string }
		Properties struct{ Direction string }
		Locations  []struct {
			PhysicalLocation struct {
				ArtifactLocation struct{ URI, URIBaseID string }
				Region           *struct{ StartLine, StartColumn int }
			}
		}
	}
}

func validateSARIF(t *testing.T, want int, args ...string) validationRun {
	t.Helper()
	code, out, diag := runOffline(t, append([]string{"validate", "--format=sarif"}, args...)...)
	if code != want || diag != "" || strings.Contains(out, "private") {
		t.Fatalf("validate: exit=%d stderr=%q stdout=%q", code, diag, out)
	}
	var log struct {
		Schema  string `json:"$schema"`
		Version string
		Runs    []validationRun
	}
	if err := json.Unmarshal([]byte(out), &log); err != nil {
		t.Fatal(err)
	}
	if log.Version != "2.1.0" || !strings.HasSuffix(log.Schema, "/sarif-schema-2.1.0.json") || len(log.Runs) != 1 {
		t.Fatalf("invalid SARIF header: %s", out)
	}
	run := log.Runs[0]
	if run.Tool.Driver.Name != "holgut" || run.ColumnKind != "unicodeCodePoints" || run.Results == nil || run.Tool.Driver.Rules == nil {
		t.Fatalf("invalid run: %s", out)
	}
	for i, r := range run.Results {
		if r.RuleIndex == nil || *r.RuleIndex < 0 || *r.RuleIndex >= len(run.Tool.Driver.Rules) ||
			run.Tool.Driver.Rules[*r.RuleIndex].ID != r.RuleID || r.Message.Text == "" || len(r.Locations) != 1 {
			t.Fatalf("invalid result %d: %+v", i, r)
		}
	}
	return run
}

func TestValidateSARIFFileLocations(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	const dir = "db changes"
	const file = "20270101120000_表#50%.sql"
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const sql = "-- +holgut Up\n/*𐐀*/ DROP TABLE private_data;\n-- +holgut Down\nDROP TABLE private_archive;\nCOMMIT;"
	if err := os.WriteFile(filepath.Join(dir, file), []byte(sql), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Join(root, dir)} {
		run := validateSARIF(t, exitError, "--dir", path, "--dsn", "private-dsn")
		if run.Properties.Files != 1 || run.Properties.Errors != 1 || run.Properties.Warnings != 2 ||
			len(run.Results) != 3 || len(run.Tool.Driver.Rules) != 2 {
			t.Fatalf("invalid totals: %+v", run)
		}
		for i, want := range []struct {
			code, level, direction string
			line, col              int
		}{
			{"HG001_DROP_TABLE", "warning", "up", 2, 7},
			{"HG001_DROP_TABLE", "warning", "down", 4, 1},
			{"HG010_TRANSACTION_CONTROL", "error", "down", 5, 1},
		} {
			r := run.Results[i]
			at := r.Locations[0].PhysicalLocation
			if r.RuleID != want.code || r.Level != want.level || r.Properties.Direction != want.direction ||
				!strings.HasPrefix(r.Message.Text, "["+want.direction+"] ") ||
				at.Region == nil || at.Region.StartLine != want.line || at.Region.StartColumn != want.col ||
				at.ArtifactLocation.URI != "db%20changes/20270101120000_%E8%A1%A8%2350%25.sql" || at.ArtifactLocation.URIBaseID != "" {
				t.Errorf("result %d: %+v, region %+v", i, r, at.Region)
			}
		}
	}
}

func TestValidateSARIFExceptionsAndCleanRun(t *testing.T) {
	dir := t.TempDir()
	const file = "20270101120000_users.sql"
	const sql = "-- +holgut Up\nSELECT 1;\n-- +holgut Down\nDROP TABLE users;"
	if err := os.WriteFile(filepath.Join(dir, file), []byte(sql), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "holgut.yaml")
	if err := os.WriteFile(cfg, []byte("safety_exceptions:\n  - file: "+file+"\n    direction: down\n    code: HG001_DROP_TABLE\n    reason: private approval\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := validateSARIF(t, exitError, "--strict", "--dir", dir)
	if len(run.Results) != 1 || run.Results[0].Level != "warning" {
		t.Fatalf("strict should not promote warnings: %+v", run)
	}
	at := run.Results[0].Locations[0].PhysicalLocation.ArtifactLocation
	if at.URI != file || at.URIBaseID != "%MIGRATIONSDIR%" {
		t.Fatalf("external path: %+v", at)
	}
	run = validateSARIF(t, exitSuccess, "--dir", dir, "--strict", "--config", cfg)
	if len(run.Results) != 0 || len(run.Tool.Driver.Rules) != 0 || run.Properties.Files != 1 || run.Properties.Warnings != 0 {
		t.Fatalf("acknowledged rule was included: %+v", run)
	}
}

func TestValidateSARIFDirectoryFindings(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		dir, rule, uri string
		exit           int
	}{
		{".", "HG_NO_FILES", "./", exitSuccess},
		{"not found", "HG_READ_DIR", "not%20found/", exitError},
	} {
		run := validateSARIF(t, tc.exit, "--dir", tc.dir)
		if len(run.Results) != 1 || run.Results[0].RuleID != tc.rule {
			t.Fatalf("directory findings: %+v", run.Results)
		}
		at := run.Results[0].Locations[0].PhysicalLocation
		if at.Region != nil || at.ArtifactLocation.URI != tc.uri {
			t.Fatalf("directory must not point to a source line: %+v", at)
		}
	}
}

func TestValidateSARIFLiteralBracesAndSymlink(t *testing.T) {
	t.Chdir(t.TempDir())
	// The second file gets the duplicate finding and must resolve to the first.
	const original = "20270101120000_a{0}.sql"
	const link = "20270101120000_zlink.sql"
	if err := os.WriteFile(original, []byte("-- +holgut Up\nSELECT 1;\n-- +holgut Down\nSELECT 2;"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	run := validateSARIF(t, exitError, "--dir", ".")
	if len(run.Results) != 1 || !strings.Contains(run.Results[0].Message.Text, "{{0}}") {
		t.Fatalf("literal braces: %+v", run.Results)
	}
	uri := run.Results[0].Locations[0].PhysicalLocation.ArtifactLocation.URI
	if uri != url.PathEscape(original) {
		t.Fatalf("symlink URI: %s", uri)
	}
}

func TestValidateSARIFExternalSymlink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "private-target.sql")
	if err := os.WriteFile(outside, []byte("-- +holgut Up\nDROP TABLE t;\n-- +holgut Down\nSELECT 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	const name = "20270101120000_local.sql"
	if err := os.Symlink(outside, name); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	run := validateSARIF(t, exitSuccess, "--dir", ".")
	if len(run.Results) != 1 || run.Results[0].Locations[0].PhysicalLocation.ArtifactLocation.URI != name {
		t.Fatalf("unexpected external location: %+v", run.Results)
	}
}
