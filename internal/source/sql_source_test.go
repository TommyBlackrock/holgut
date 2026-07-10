package source

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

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

func writeFile(t *testing.T, dir string, name string, content string) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write file %q: %v", name, err)
	}
}
