package generator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if data, err := os.ReadFile(existingPath); err != nil || string(data) != "already here" {
		t.Fatalf("existing file changed: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected files after collision: %v, %v", entries, err)
	}
}

func TestCreateSQLConcurrentNames(t *testing.T) {
	const workers = 8
	dir := t.TempDir()
	at := time.Date(2026, 7, 21, 3, 4, 5, 0, time.UTC)
	ready := make(chan struct{}, workers)
	start := make(chan struct{})
	clock := ClockFunc(func() time.Time { return at })
	type result struct {
		file MigrationFile
		err  error
	}
	results := make(chan result, workers)
	for i := range workers {
		go func() {
			g := New(dir, clock)
			name := fmt.Sprintf("users_%d", i)
			ready <- struct{}{}
			<-start
			file, err := g.CreateSQL(name)
			results <- result{file, err}
		}()
	}
	for range workers {
		<-ready
	}
	close(start)

	var winner MigrationFile
	var successes int
	for range workers {
		r := <-results
		if r.err == nil {
			successes++
			winner = r.file
		} else if !errors.Is(r.err, ErrMigrationVersionExists) || r.file != (MigrationFile{}) {
			t.Errorf("unexpected collision: %+v, %v", r.file, r.err)
		}
	}
	if successes != 1 || winner.Version != "20260721030405" {
		t.Fatalf("got %d successful creates, want one for 20260721030405", successes)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(winner.Path) {
		t.Fatalf("expected only the winning migration, got %v, %v", entries, err)
	}
	if data, err := os.ReadFile(winner.Path); err != nil || string(data) != sqlTemplate {
		t.Fatalf("winning draft: %q, %v", data, err)
	}
}

func TestCreateSQLReleasesReservationAfterOpenError(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 7, 21, 3, 4, 5, 0, time.UTC)
	g := New(dir, ClockFunc(func() time.Time { return at }))
	// The reservation fits, but the final filename exceeds the filesystem limit.
	_, err := g.CreateSQL(strings.Repeat("x", 4096))
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || errors.Is(err, ErrMigrationVersionExists) {
		t.Fatalf("expected a filesystem error, got %v", err)
	}
	file, err := g.CreateSQL("short")
	if err != nil || file.Version != "20260721030405" {
		t.Fatalf("retry after open error: %+v, %v", file, err)
	}
}

func TestCreateSQLRespectsExistingReservation(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 7, 21, 3, 4, 5, 0, time.UTC)
	// Simulate another process after it reserved the version but before it
	// created its SQL file. A losing create must not release that reservation.
	reservation := filepath.Join(dir, ".holgut-20260721030405.lock")
	if err := os.Mkdir(reservation, 0o700); err != nil {
		t.Fatal(err)
	}
	g := New(dir, ClockFunc(func() time.Time { return at }))
	if _, err := g.CreateSQL("first"); !errors.Is(err, ErrMigrationVersionExists) ||
		!strings.Contains(err.Error(), "20260721030405") || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("expected a retryable version collision, got %v", err)
	}
	if info, err := os.Stat(reservation); err != nil || !info.IsDir() {
		t.Fatalf("foreign reservation lost: %v", err)
	}
	at = at.Add(time.Second)
	file, err := g.CreateSQL("next")
	if err != nil || file.Version != "20260721030406" {
		t.Fatalf("unrelated timestamp blocked: %+v, %v", file, err)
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
