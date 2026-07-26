package holgut

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/adapter/postgres"
)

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

	if _, err := migrator.DBVersion(context.Background()); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("DBVersion() error = %v, want ErrNilMigrator", err)
	}

	if err := migrator.Close(); !errors.Is(err, ErrNilMigrator) {
		t.Fatalf("Close() error = %v, want ErrNilMigrator", err)
	}
}
