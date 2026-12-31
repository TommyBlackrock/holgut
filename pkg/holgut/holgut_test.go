package holgut

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
)

func TestMigrationTimeoutOptions(t *testing.T) {
	for _, limit := range []time.Duration{-1, time.Microsecond, time.Millisecond + 1, 24*time.Hour + time.Millisecond} {
		for _, opts := range []Options{{StatementTimeout: limit}, {LockTimeout: limit}} {
			if _, err := New(new(sql.DB), opts); !errors.Is(err, ErrInvalidMigrationTimeout) {
				t.Errorf("New with %s: %v", limit, err)
			}
			if _, err := OpenWithGoMigrations(t.Context(), "", opts, nil); !errors.Is(err, ErrInvalidMigrationTimeout) {
				t.Errorf("OpenWithGoMigrations with %s: %v", limit, err)
			}
		}
	}
	if _, err := New(new(sql.DB), Options{StatementTimeout: 24 * time.Hour, LockTimeout: time.Millisecond}); err != nil {
		t.Fatalf("valid bounds: %v", err)
	}
}

func TestAdvisoryLockTimeoutOptions(t *testing.T) {
	if got := (Options{}).withDefaults().AdvisoryLockTimeout; got != 30*time.Second {
		t.Fatalf("default timeout = %s, want 30s", got)
	}
	opts := Options{AdvisoryLockTimeout: -time.Second}
	if _, err := New(new(sql.DB), opts); !errors.Is(err, ErrInvalidAdvisoryLockTimeout) {
		t.Fatalf("New() error = %v, want ErrInvalidAdvisoryLockTimeout", err)
	}
	if _, err := OpenWithGoMigrations(t.Context(), "", opts, nil); !errors.Is(err, ErrInvalidAdvisoryLockTimeout) {
		t.Fatalf("OpenWithGoMigrations() error = %v, want timeout validation before connecting", err)
	}
}

func TestNewRejectsNilDB(t *testing.T) {
	_, err := New(nil, Options{})
	if !errors.Is(err, ErrNilDB) {
		t.Fatalf("New() error = %v, want ErrNilDB", err)
	}
}

func TestNewBuildsMigratorWithDefaults(t *testing.T) {
	migrator, err := New(new(sql.DB), Options{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if migrator.engine == nil {
		t.Fatal("engine is nil")
	}

	if err := migrator.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestNewWithGoMigrationsBuildsMigrator(t *testing.T) {
	migrator, err := NewWithGoMigrations(new(sql.DB), Options{}, []GoMigration{
		{
			Version: "20260701120000",
			Name:    "create_users",
			Up: func(context.Context, *sql.Tx) error {
				return nil
			},
			Down: func(context.Context, *sql.Tx) error {
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewWithGoMigrations() error = %v", err)
	}

	if migrator.engine == nil {
		t.Fatal("engine is nil")
	}
}

func TestOpenRejectsEmptyDSN(t *testing.T) {
	_, err := Open(context.Background(), " ", Options{})
	if !errors.Is(err, postgres.ErrEmptyDSN) {
		t.Fatalf("Open() error = %v, want postgres.ErrEmptyDSN", err)
	}
}

func TestNilMigratorMethodsReturnError(t *testing.T) {
	var migrator *Migrator

	if _, err := migrator.Plan(t.Context()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Plan() error = %v, want ErrNilMigrator", err)
	}

	if _, err := migrator.Preflight(t.Context()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Preflight() error = %v, want ErrNilMigrator", err)
	}

	if _, err := migrator.Up(context.Background()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Up() error = %v, want ErrNilMigrator", err)
	}

	if _, err := migrator.Down(context.Background()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Down() error = %v, want ErrNilMigrator", err)
	}

	if _, err := migrator.Redo(context.Background()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Redo() error = %v, want ErrNilMigrator", err)
	}

	if _, err := migrator.Status(context.Background()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Status() error = %v, want ErrNilMigrator", err)
	}

	if _, err := migrator.StatusVerbose(t.Context()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("StatusVerbose() error = %v, want ErrNilMigrator", err)
	}
	if _, err := migrator.DBVersion(context.Background()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("DBVersion() error = %v, want ErrNilMigrator", err)
	}

	if err := migrator.Close(); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Close() error = %v, want ErrNilMigrator", err)
	}
}
