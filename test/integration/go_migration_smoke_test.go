package integration_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

const (
	goSmokeVersion = "20260701130000"
	goSmokeTable   = "holgut_go_smoke_users"
)

func TestPostgresSmokeGoMigrationsUpDownDBVersion(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv(postgresDSNEnv))
	if baseDSN == "" {
		t.Skipf("set %s to run PostgreSQL integration tests", postgresDSNEnv)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminDB := openTestDB(ctx, t, baseDSN)

	schema := randomSchemaName(t)
	createSchema(ctx, t, adminDB, schema)

	dsn := dsnWithSearchPath(t, baseDSN, schema)
	migrator, err := holgut.OpenWithGoMigrations(ctx, dsn, holgut.Options{
		AdvisoryLockID: 0x686f6c67757402,
	}, goSmokeMigrations())
	if err != nil {
		t.Fatalf("OpenWithGoMigrations() error = %v", err)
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
	assertVersions(t, "go up applied", upReport.Applied, []string{goSmokeVersion})

	version, err := migrator.DBVersion(ctx)
	if err != nil {
		t.Fatalf("DBVersion() after go up error = %v", err)
	}
	if version != goSmokeVersion {
		t.Fatalf("DBVersion() after go up = %q, want %q", version, goSmokeVersion)
	}

	if got := tableRowCount(ctx, t, adminDB, schema, goSmokeTable); got != 1 {
		t.Fatalf("%s row count = %d, want 1", goSmokeTable, got)
	}

	downReport, err := migrator.Down(ctx)
	if err != nil {
		t.Fatalf("Down() error = %v", err)
	}
	assertVersions(t, "go down rolled back", downReport.RolledBack, []string{goSmokeVersion})

	version, err = migrator.DBVersion(ctx)
	if err != nil {
		t.Fatalf("DBVersion() after go down error = %v", err)
	}
	if version != "" {
		t.Fatalf("DBVersion() after go down = %q, want empty", version)
	}

	if tableExists(ctx, t, adminDB, schema, goSmokeTable) {
		t.Fatalf("%s still exists after Down()", goSmokeTable)
	}
}

func goSmokeMigrations() []holgut.GoMigration {
	return []holgut.GoMigration{
		{
			Version: goSmokeVersion,
			Name:    "create_holgut_go_smoke_users",
			Up: func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `
CREATE TABLE holgut_go_smoke_users (
    id bigint PRIMARY KEY,
    name text NOT NULL
);`); err != nil {
					return err
				}

				_, err := tx.ExecContext(ctx, `
INSERT INTO holgut_go_smoke_users (id, name)
VALUES (1, 'Grace');`)

				return err
			},
			Down: func(ctx context.Context, tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, "DROP TABLE holgut_go_smoke_users;")

				return err
			},
		},
	}
}
