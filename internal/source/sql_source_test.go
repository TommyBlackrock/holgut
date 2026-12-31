package source

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

const defaultFilePerm = 0o600

func TestRequiresBatchOffline(t *testing.T) {
	dir := t.TempDir()
	const plain = "-- +holgut Up\nSELECT 1;\n-- +holgut Down\nSELECT 2;\n"
	writeFile(t, dir, "20261231120000_regular.sql", plain)
	writeFile(t, dir, "20261231120001_later.sql",
		"-- +holgut RequiresBatch 20261231120000\n-- +holgut RequiresBatch 20261231110000\n"+plain)
	s := NewSQL(dir, false)
	report, err := s.Validate(t.Context())
	if err != nil || report.Errors != 2 || report.Findings[0].Code != "HG_BATCH_DEPENDENCY" {
		t.Fatalf("%+v: %v", report, err)
	}
	if _, err := s.All(t.Context()); err == nil {
		t.Fatal("unexpectedly accepted invalid dependencies")
	}
}

func TestSQLSourceAll(t *testing.T) {
	dir := t.TempDir()

	writeFile(t, dir, "20260701120001_create_posts.sql",
		`-- +holgut Up
CREATE TABLE posts (id bigint PRIMARY KEY);

-- +holgut Down
DROP TABLE posts;`)

	writeFile(t, dir, "20260701120000_create_users.sql",
		`-- +holgut Up
CREATE TABLE users (id bigint PRIMARY KEY);

-- +holgut Down
DROP TABLE users;`)

	src := NewSQL(dir, false)

	got, err := src.All(context.Background())
	if err != nil {
		t.Fatalf("All() error = %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}

	const needVer = "20260701120000"
	if got[0].Version != needVer {
		t.Errorf("first version = %q, but wait for %q", got[0].Version, needVer)
	}

	if got[0].Name != "create_users" {
		t.Errorf("first name = %q, but wait for %q", got[0].Name, "create_users")
	}

	if got[0].UpSQL == "" {
		t.Errorf("first UpSQL is empty")
	}

	if got[0].DownSQL == "" {
		t.Errorf("first DownSQL is empty")
	}

	if got[0].Checksum == "" {
		t.Error("first Checksum is empty")
	}
}

func TestSQLSourceAllReturnsInvalidFilename(t *testing.T) {
	dir := t.TempDir()

	writeFile(t, dir, "bad.sql",
		`-- +holgut Up
SELECT 1;

-- +holgut Down
SELECT2;
`)

	src := NewSQL(dir, false)

	_, err := src.All(context.Background())
	if !errors.Is(err, ErrInvalidMigrationFilename) {
		t.Fatalf("All() error = %v, want ErrInvalidMigrationFilename", err)
	}
}

func TestSQLSourceAllReturnsDuplicateVersion(t *testing.T) {
	dir := t.TempDir()

	writeFile(t, dir, "20260701120000_create_users.sql", `-- +holgut Up
SELECT 1;

-- +holgut Down
SELECT 2;`)

	writeFile(t, dir, "20260701120000_create_posts.sql", `-- +holgut Up
SELECT 3;

-- +holgut Down
SELECT 4;`)

	src := NewSQL(dir, false)

	_, err := src.All(context.Background())
	if !errors.Is(err, ErrInvalidMigrationFilename) {
		t.Fatalf("All() error = %v, want ErrInvalidMigrationFilename", err)
	}
}

func TestSQLSourceDuplicateSuggestions(t *testing.T) {
	for _, tc := range []struct {
		latest string
		want   []string
	}{
		{"20261231235959", []string{"20270101000000", "20270101000001", "20270101000002"}},
		{"99991231235958", []string{"99991231235959", "", ""}},
		{"20261301000000", []string{"", "", ""}},
	} {
		t.Run(tc.latest, func(t *testing.T) {
			dir := t.TempDir()
			const prefix = "20260101000000_"
			for _, name := range []string{"one", "two", "three", "four"} {
				writeFile(t, dir, prefix+name+".sql", validSQL)
			}
			writeFile(t, dir, tc.latest+"_last.sql", validSQL)
			src := NewSQL(dir, false)
			report, err := src.Validate(t.Context())
			if err != nil || len(report.Findings) != len(tc.want) {
				t.Fatalf("Validate() = %+v, %v", report, err)
			}
			for i, f := range report.Findings {
				var c *domain.MigrationConflict
				if !errors.As(f, &c) || c.SuggestedVersion != tc.want[i] {
					t.Errorf("finding %d: %v, want suggestion %q", i, f, tc.want[i])
				}
			}
			_, err = src.All(t.Context())
			var c *domain.MigrationConflict
			if !errors.Is(err, domain.ErrDuplicateMigrationVersion) || !errors.Is(err, ErrInvalidMigrationFilename) ||
				!errors.As(err, &c) || c.LocalName != prefix+"four.sql" || c.OtherName != prefix+"one.sql" || c.SuggestedVersion != tc.want[0] {
				t.Fatalf("All() = %v", err)
			}
		})
	}
}

func TestSQLSourceAllRejectsInvalidUTF8ByDefault(t *testing.T) {
	dir := t.TempDir()

	writeBytes(t, dir, "20260701120000_bad_encoding.sql", []byte("-- +holgut Up\nSELECT '\xff';\n\n-- +holgut Down\nSELECT 1;"))

	src := NewSQL(dir, false)

	_, err := src.All(context.Background())
	if !errors.Is(err, ErrInvalidMigrationFile) {
		t.Fatalf("All() error = %v, want ErrInvalidMigrationFile", err)
	}
}

func TestSQLSourceAllAllowsInvalidUTF8WhenEnabled(t *testing.T) {
	dir := t.TempDir()

	writeBytes(t, dir, "20260701120000_bad_encoding.sql", []byte("-- +holgut Up\nSELECT '\xff';\n\n-- +holgut Down\nSELECT 1;"))

	src := NewSQL(dir, true)

	got, err := src.All(context.Background())
	if err != nil {
		t.Fatalf("All() error = %v", err)
	}

	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
}

func TestSQLSourceAllRejectsNULByte(t *testing.T) {
	dir := t.TempDir()

	writeBytes(t, dir, "20260701120000_nul.sql", []byte("-- +holgut Up\nSELECT 1;\x00\n\n-- +holgut Down\nSELECT 2;"))

	src := NewSQL(dir, true)

	_, err := src.All(context.Background())
	if !errors.Is(err, ErrInvalidMigrationFile) {
		t.Fatalf("All() error = %v, want ErrInvalidMigrationFile", err)
	}
}

func TestSQLSourceAllAcceptsUTF8BOM(t *testing.T) {
	dir := t.TempDir()

	content := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`-- +holgut Up
SELECT 1;

-- +holgut Down
SELECT 2;`)...)

	writeBytes(t, dir, "20260701120000_with_bom.sql", content)

	src := NewSQL(dir, false)

	got, err := src.All(context.Background())
	if err != nil {
		t.Fatalf("All() error = %v", err)
	}

	if got[0].UpSQL != "SELECT 1;" {
		t.Errorf("UpSQL = %q, want %q", got[0].UpSQL, "SELECT 1;")
	}
}

func TestSQLSourceAllIgnoresNonSQLFilesAndDirectories(t *testing.T) {
	dir := t.TempDir()

	writeFile(t, dir, "README.md", "not a migration")

	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	writeFile(t, dir, "20260701120000_create_users.sql", `-- +holgut Up
SELECT 1;

-- +holgut Down
SELECT 2;`)

	src := NewSQL(dir, false)

	got, err := src.All(context.Background())
	if err != nil {
		t.Fatalf("All() error = %v", err)
	}

	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
}

func writeFile(t testing.TB, dir string, name string, content string) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), defaultFilePerm); err != nil {
		t.Fatalf("write file %q: %v", name, err)
	}
}

func writeBytes(t *testing.T, dir, name string, content []byte) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, defaultFilePerm); err != nil {
		t.Fatalf("write file %q: %v", name, err)
	}
}
