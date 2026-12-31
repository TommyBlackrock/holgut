package source

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestGoSourceAllSortsAndConvertsMigrations(t *testing.T) {
	src := NewGo([]domain.GoMigration{
		{
			Version: "20260701120001",
			Name:    "create_posts",
			Up:      noopMigrationFunc,
			Down:    noopMigrationFunc,
		},
		{
			Version: "20260701120000",
			Name:    "create_users",
			Up:      noopMigrationFunc,
			Down:    noopMigrationFunc,
		},
	})

	got, err := src.All(context.Background())
	if err != nil {
		t.Fatalf("All() error = %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}

	if got[0].Version != "20260701120000" {
		t.Fatalf("first version = %q", got[0].Version)
	}

	if got[0].Name != "create_users" {
		t.Fatalf("first name = %q", got[0].Name)
	}

	if got[0].Type != domain.MigrationTypeGo {
		t.Fatalf("type = %q, want %q", got[0].Type, domain.MigrationTypeGo)
	}

	if got[0].Checksum == "" {
		t.Fatal("checksum is empty")
	}

	if got[0].UpFunc == nil {
		t.Fatal("UpFunc is nil")
	}

	if got[0].DownFunc == nil {
		t.Fatal("DownFunc is nil")
	}
}

func TestGoSourceAllReturnsDuplicateVersion(t *testing.T) {
	src := NewGo([]domain.GoMigration{
		{
			Version: "20260701120000",
			Name:    "one",
			Up:      noopMigrationFunc,
			Down:    noopMigrationFunc,
		},
		{
			Version: "20260701120000",
			Name:    "two",
			Up:      noopMigrationFunc,
			Down:    noopMigrationFunc,
		},
		{Version: "20260701125959", Name: "later", Up: noopMigrationFunc, Down: noopMigrationFunc},
	})

	_, err := src.All(context.Background())
	if !errors.Is(err, ErrInvalidGoMigration) {
		t.Fatalf("All() error = %v, want ErrInvalidGoMigration", err)
	}
	var c *domain.MigrationConflict
	if !errors.Is(err, domain.ErrDuplicateMigrationVersion) || !errors.As(err, &c) ||
		c.LocalName != "one" || c.OtherName != "two" || c.SuggestedVersion != "20260701130000" {
		t.Fatalf("unexpected Go migration conflict: %v", err)
	}
}

func TestGoSourceAllRejectsInvalidMigration(t *testing.T) {
	tests := []struct {
		name      string
		migration domain.GoMigration
	}{
		{
			name: "bad version",
			migration: domain.GoMigration{
				Version: "bad",
				Name:    "create_users",
				Up:      noopMigrationFunc,
				Down:    noopMigrationFunc,
			},
		},
		{
			name: "empty name",
			migration: domain.GoMigration{
				Version: "20260701120000",
				Name:    " ",
				Up:      noopMigrationFunc,
				Down:    noopMigrationFunc,
			},
		},
		{
			name: "nil up",
			migration: domain.GoMigration{
				Version: "20260701120000",
				Name:    "create_users",
				Down:    noopMigrationFunc,
			},
		},
		{
			name: "nil down",
			migration: domain.GoMigration{
				Version: "20260701120000",
				Name:    "create_users",
				Up:      noopMigrationFunc,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := NewGo([]domain.GoMigration{tt.migration})

			_, err := src.All(context.Background())
			if !errors.Is(err, ErrInvalidGoMigration) {
				t.Fatalf("All() error = %v, want ErrInvalidGoMigration", err)
			}
		})
	}
}

func TestGoSourceAllReturnsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	src := NewGo([]domain.GoMigration{{
		Version: "20260701120000",
		Name:    "create_users",
		Up:      noopMigrationFunc,
		Down:    noopMigrationFunc,
	}})

	_, err := src.All(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("All() error = %v, want context.Canceled", err)
	}
}

func noopMigrationFunc(context.Context, *sql.Tx) error {
	return nil
}
