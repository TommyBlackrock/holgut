package generator

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCreateSQLCreatesMigrationFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrations")
	clock := ClockFunc(func() time.Time {
		return time.Date(2026, 7, 21, 3, 4, 5, 0, time.FixedZone("ALMT", 5*60*60))
	})

	got, err := New(dir, clock).CreateSQL("Add Users-Table")
	if err != nil {
		t.Fatalf("CreateSQL() error = %v", err)
	}

	const wantVersion = "20260720220405"
	if got.Version != wantVersion {
		t.Fatalf("version = %q, want %q", got.Version, wantVersion)
	}

	if got.Name != "add_users_table" {
		t.Fatalf("name = %q, want %q", got.Name, "add_users_table")
	}

	wantPath := filepath.Join(dir, "20260720220405_add_users_table.sql")
	if got.Path != wantPath {
		t.Fatalf("path = %q, want %q", got.Path, wantPath)
	}

	content, err := os.ReadFile(got.Path)
	if err != nil {
		t.Fatalf("read generated migration: %v", err)
	}

	if string(content) != sqlTemplate {
		t.Fatalf("content = %q, want %q", string(content), sqlTemplate)
	}
}

func TestCreateSQLReturnsVersionCollision(t *testing.T) {
	dir := t.TempDir()
	clock := ClockFunc(func() time.Time {
		return time.Date(2026, 7, 21, 3, 4, 5, 0, time.UTC)
	})

	existingPath := filepath.Join(dir, "20260721030405_existing.sql")
	if err := os.WriteFile(existingPath, []byte("already here"), 0o600); err != nil {
		t.Fatalf("write existing migration: %v", err)
	}

	_, err := New(dir, clock).CreateSQL("create_users")
	if !errors.Is(err, ErrMigrationVersionExists) {
		t.Fatalf("CreateSQL() error = %v, want ErrMigrationVersionExists", err)
	}
}

func TestNormalizeMigrationName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "lowercase", in: "create_users", want: "create_users"},
		{name: "uppercase", in: "CreateUsers", want: "createusers"},
		{name: "spaces and hyphens", in: "Add Users-Table", want: "add_users_table"},
		{name: "repeated separators", in: "add---users___table", want: "add_users_table"},
		{name: "tabs", in: "add\tindex", want: "add_index"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeMigrationName(tt.in)
			if err != nil {
				t.Fatalf("NormalizeMigrationName() error = %v", err)
			}

			if got != tt.want {
				t.Fatalf("name = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNormalizeMigrationNameRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{name: "empty", in: ""},
		{name: "only separators", in: "---___"},
		{name: "absolute path", in: "/tmp/create_users"},
		{name: "slash", in: "nested/create_users"},
		{name: "backslash", in: `nested\create_users`},
		{name: "dot", in: "."},
		{name: "dot dot", in: ".."},
		{name: "path traversal", in: "../create_users"},
		{name: "contains traversal", in: "create..users"},
		{name: "unsupported character", in: "create$users"},
		{name: "starts with digit", in: "123_create_users"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NormalizeMigrationName(tt.in)
			if !errors.Is(err, ErrInvalidMigrationName) {
				t.Fatalf("NormalizeMigrationName() error = %v, want ErrInvalidMigrationName", err)
			}
		})
	}
}
