package integration_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const postgresDSNEnv = "HOLGUT_TEST_POSTGRES_DSN"

func TestPostgresSmokeUpDownDBVersion(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv(postgresDSNEnv))
	if baseDSN == "" {
		t.Skipf("set %s to run PostgreSQL integration tests", postgresDSNEnv)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminDB := openTestDB(ctx, t, baseDSN)

	schema := randomSchemaName(t)
	createSchema(ctx, t, adminDB, schema)

	migrationsDir := t.TempDir()
	writeMigration(t, migrationsDir)

	dsn := dsnWithSearchPath(t, baseDSN, schema)
	migrator, err := holgut.Open(ctx, dsn, holgut.Options{
		MigrationsDir:  migrationsDir,
		AdvisoryLockID: 0x686f6c67757401,
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := migrator.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})

	upReport, err := migrator.Up(ctx)
	if err != nil {
		t.Fatalf("Up() error = %v", err)
	}
	assertVersions(t, "up applied", upReport.Applied, []string{"20260701120000"})

	version, err := migrator.DBVersion(ctx)
	if err != nil {
		t.Fatalf("DBVersion() after up error = %v", err)
	}
	if version != "20260701120000" {
		t.Fatalf("DBVersion() after up = %q, want %q", version, "20260701120000")
	}

	if got := tableRowCount(ctx, t, adminDB, schema, "holgut_smoke_users"); got != 1 {
		t.Fatalf("holgut_smoke_users row count = %d, want 1", got)
	}

	downReport, err := migrator.Down(ctx)
	if err != nil {
		t.Fatalf("Down() error = %v", err)
	}
	assertVersions(t, "down rolled back", downReport.RolledBack, []string{"20260701120000"})

	version, err = migrator.DBVersion(ctx)
	if err != nil {
		t.Fatalf("DBVersion() after down error = %v", err)
	}
	if version != "" {
		t.Fatalf("DBVersion() after down = %q, want empty", version)
	}

	if tableExists(ctx, t, adminDB, schema, "holgut_smoke_users") {
		t.Fatal("holgut_smoke_users still exists after Down()")
	}
}

func openTestDB(ctx context.Context, t *testing.T, dsn string) *sql.DB {
	t.Helper()
	return openTracedDB(ctx, t, dsn, nil)
}

func openTracedDB(ctx context.Context, t *testing.T, dsn string, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()

	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse postgres dsn: %v", err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	config.Tracer = tracer

	db := stdlib.OpenDB(*config)
	if err := db.PingContext(ctx); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			t.Fatalf("ping postgres: %v; additionally failed to close database: %v", err, closeErr)
		}

		t.Fatalf("ping postgres: %v", err)
	}

	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close postgres: %v", err)
		}
	})

	return db
}

func createSchema(ctx context.Context, t *testing.T, db *sql.DB, schema string) {
	t.Helper()

	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+quoteIdent(schema)); err != nil {
		t.Fatalf("create schema %q: %v", schema, err)
	}

	t.Cleanup(func() {
		query := "DROP SCHEMA IF EXISTS " + quoteIdent(schema) + " CASCADE"
		if _, err := db.ExecContext(context.Background(), query); err != nil {
			t.Fatalf("drop schema %q: %v", schema, err)
		}
	})
}

func writeSQL(t *testing.T, dir, version, up, down string) {
	t.Helper()
	body := "-- +holgut Up\n" + up + "\n-- +holgut Down\n" + down + "\n"
	if err := os.WriteFile(filepath.Join(dir, version+"_test.sql"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeMigration(t *testing.T, dir string) {
	t.Helper()

	const migration = `-- +holgut Up
CREATE TABLE holgut_smoke_users (
    id bigint PRIMARY KEY,
    name text NOT NULL
);

INSERT INTO holgut_smoke_users (id, name) VALUES (1, 'Ada');

-- +holgut Down
DROP TABLE holgut_smoke_users;`

	path := filepath.Join(dir, "20260701120000_create_holgut_smoke_users.sql")
	if err := os.WriteFile(path, []byte(migration), 0o600); err != nil {
		t.Fatalf("write migration: %v", err)
	}
}

func dsnWithSearchPath(t *testing.T, dsn string, schema string) string {
	t.Helper()

	trimmed := strings.TrimSpace(dsn)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			t.Fatalf("parse postgres url dsn: %v", err)
		}

		values := parsed.Query()
		values.Set("search_path", schema)
		parsed.RawQuery = values.Encode()

		return parsed.String()
	}

	return trimmed + " search_path=" + schema
}

func randomSchemaName(t *testing.T) string {
	t.Helper()

	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		t.Fatalf("read random schema suffix: %v", err)
	}

	return "holgut_it_" + hex.EncodeToString(bytes[:])
}

func tableRowCount(ctx context.Context, t *testing.T, db *sql.DB, schema string, table string) int {
	t.Helper()

	query := fmt.Sprintf("SELECT count(*) FROM %s.%s", quoteIdent(schema), quoteIdent(table))

	var count int
	if err := db.QueryRowContext(ctx, query).Scan(&count); err != nil {
		t.Fatalf("count rows in %s.%s: %v", schema, table, err)
	}

	return count
}

func tableExists(ctx context.Context, t *testing.T, db *sql.DB, schema string, table string) bool {
	t.Helper()

	const query = `
SELECT EXISTS (
    SELECT 1
    FROM information_schema.tables
    WHERE table_schema = $1
      AND table_name = $2
);
`

	var exists bool
	if err := db.QueryRowContext(ctx, query, schema, table).Scan(&exists); err != nil {
		t.Fatalf("check table existence %s.%s: %v", schema, table, err)
	}

	return exists
}

func assertVersions(t *testing.T, label string, got []holgut.MigrationSummary, want []string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("%s len = %d, want %d", label, len(got), len(want))
	}

	for index := range want {
		if got[index].Version != want[index] {
			t.Fatalf("%s[%d] = %q, want %q", label, index, got[index].Version, want[index])
		}
	}
}

func quoteIdent(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}
