package source

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/generator"
	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

const validSQL = "-- +holgut Up\nSELECT 1;\n-- +holgut Down\nSELECT 2;\n"

func TestValidateReportsAllFilesInOrder(t *testing.T) {
	dir := t.TempDir()
	const first = "20260701120000_a.sql"
	const second = "20260701120000_b.sql"
	writeFile(t, dir, "not-a-migration.sql", validSQL)
	writeFile(t, dir, second, "-- +holgut Up\nSELECT 1;\n  -- +holgut Up\n-- +holgut Down\n-- TODO")
	writeFile(t, dir, first, "-- +holgut Up\nSELECT 1;")
	writeFile(t, dir, "README.md", "")
	src := NewSQL(dir, false)
	report, err := src.Validate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		file, code   string
		line, column int
		cause        error
	}{
		{first, "HG_MISSING_DOWN", 2, 1, sqlparser.ErrInvalidFormat},
		{second, "HG_DUPLICATE_VERSION", 1, 1, ErrInvalidMigrationFilename},
		{second, "HG_DUPLICATE_UP", 3, 3, sqlparser.ErrInvalidFormat},
		{second, "HG_EMPTY_DOWN", 4, 1, sqlparser.ErrInvalidFormat},
		{"not-a-migration.sql", "HG_FILENAME", 1, 1, ErrInvalidMigrationFilename},
	}
	if report.Files != 3 || report.Errors != len(want) || report.Warnings != 0 || len(report.Findings) != len(want) {
		t.Fatalf("unexpected report: %+v", report)
	}
	for i, w := range want {
		got := report.Findings[i]
		if got.Path != filepath.Join(dir, w.file) || got.Code != w.code || got.Line != w.line ||
			got.Column != w.column || got.Severity != "error" || got.Message == "" || !errors.Is(got, w.cause) {
			t.Errorf("finding %d = %+v, want %+v", i, got, w)
		}
	}
	if got := report.Findings[1].Message; !strings.Contains(got, first) || !strings.Contains(got, second) || !strings.Contains(got, "20260701120001") {
		t.Errorf("missing conflicting file in %q", got)
	}
	if migrations, err := src.All(t.Context()); migrations != nil || !errors.Is(err, sqlparser.ErrInvalidFormat) {
		t.Fatalf("All = %v, %v; want no partial migrations and first format error", migrations, err)
	}
}

func TestValidateGeneratedDraftThenLoad(t *testing.T) {
	dir := t.TempDir()
	file, err := generator.New(dir, nil).CreateSQL("users")
	if err != nil {
		t.Fatal(err)
	}
	src := NewSQL(dir, false)
	report, err := src.Validate(t.Context())
	if err != nil || len(report.Findings) != 2 || report.Findings[0].Code != "HG_EMPTY_UP" ||
		report.Findings[1].Code != "HG_EMPTY_DOWN" {
		t.Fatalf("draft report = %+v, %v", report, err)
	}
	if _, err := src.All(t.Context()); !errors.Is(err, sqlparser.ErrInvalidFormat) {
		t.Fatalf("All(draft) error = %v", err)
	}

	writeFile(t, dir, filepath.Base(file.Path), validSQL)
	report, err = src.Validate(t.Context())
	if err != nil || report.Files != 1 || len(report.Findings) != 0 {
		t.Fatalf("completed report = %+v, %v", report, err)
	}
	got, err := src.All(t.Context())
	if err != nil || len(got) != 1 || got[0].Version != file.Version || got[0].UpSQL != "SELECT 1;" {
		t.Fatalf("All(completed) = %+v, %v", got, err)
	}
}

func TestValidateBytePositions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260701120000_encoding.sql",
		"\ufeff-- +holgut Up\r\nSELECT '東я\xff';\r\n-- +holgut Down\r\nSELECT '\x00';")
	for _, tt := range []struct {
		allowNonUTF8 bool
		want         []string
	}{
		{false, []string{"HG_UTF8", "HG_NUL"}},
		{true, []string{"HG_NUL"}},
	} {
		report, err := NewSQL(dir, tt.allowNonUTF8).Validate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, f := range report.Findings {
			codes = append(codes, f.Code)
			if !errors.Is(f, ErrInvalidMigrationFile) ||
				(f.Code == "HG_UTF8" && (f.Line != 2 || f.Column != 11)) ||
				(f.Code == "HG_NUL" && (f.Line != 4 || f.Column != 9)) {
				t.Errorf("bad position or cause: %+v", f)
			}
		}
		if !slices.Equal(codes, tt.want) {
			t.Errorf("allowNonUTF8=%v: codes %v, want %v", tt.allowNonUTF8, codes, tt.want)
		}
	}
}

func TestValidateDirectoryAndCancellation(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "absent")
	report, err := NewSQL(missing, false).Validate(t.Context())
	if err != nil || report.Errors != 1 || len(report.Findings) != 1 ||
		report.Findings[0].Code != "HG_READ_DIR" || !errors.Is(report.Findings[0], fs.ErrNotExist) {
		t.Fatalf("missing directory = %+v, %v", report, err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("directory must not be created: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewSQL(dir, false).Validate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Validate(canceled) error = %v", err)
	}
}

func TestValidateLinkedSQLAndOriginalChecksum(t *testing.T) {
	dir := t.TempDir()
	const raw = "\ufeff-- +holgut Up\r\nSELECT 1;\r\n-- +holgut Down\r\nSELECT 2;"
	writeFile(t, dir, "template", raw)
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	link("template", "20260701120000_link.sql")
	src := NewSQL(dir, false)
	got, err := src.All(t.Context())
	if err != nil || len(got) != 1 || got[0].Checksum != fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) {
		t.Fatalf("All(link) = %+v, %v", got, err)
	}
	link("missing", "20260701120001_broken.sql")
	report, err := src.Validate(t.Context())
	if err != nil || report.Files != 2 || len(report.Findings) != 1 ||
		report.Findings[0].Code != "HG_READ_FILE" || !errors.Is(report.Findings[0], fs.ErrNotExist) {
		t.Fatalf("broken link report = %+v, %v", report, err)
	}
}
