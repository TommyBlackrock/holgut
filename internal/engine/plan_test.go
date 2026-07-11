package engine

import (
	"errors"
	"slices"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestPlanUpReturnsPendingMigrations(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
	}

	got, err := planUp(migrations, applied)
	if err != nil {
		t.Fatalf("planUp() error = %v", err)
	}

	want := []string{"20260701120002", "20260701120003"}
	if !slices.Equal(migrationVersions(got), want) {
		t.Fatalf("versions = %v, want %v", migrationVersions(got), want)
	}
}

func TestPlanUpReturnsEmptyPendingWhenEverythingApplied(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
	}

	got, err := planUp(migrations, applied)
	if err != nil {
		t.Fatalf("planUp() error = %v", err)
	}

	if len(got) != 0 {
		t.Fatalf("len = %d, want 0", len(got))
	}
}

func TestPlanUpReturnsChangedMigrationError(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "new-checksum"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "old-checksum"),
	}

	_, err := planUp(migrations, applied)
	if !errors.Is(err, ErrChangedMigration) {
		t.Fatalf("planUp() error = %v, want ErrChangedMigration", err)
	}
}

func TestPlanUpReturnsOrphanedMigrationError(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120002", "create_posts", "checksum-2"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
	}

	_, err := planUp(migrations, applied)
	if !errors.Is(err, ErrOrphanedMigration) {
		t.Fatalf("planUp() error = %v, want ErrOrphanedMigration", err)
	}
}

func TestPlanUpReturnsOutOfOrderMigrationError(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120003", "create_comments", "checksum-3"),
	}

	_, err := planUp(migrations, applied)
	if !errors.Is(err, ErrOutOfOrderMigration) {
		t.Fatalf("planUp() error = %v, want ErrOutOfOrderMigration", err)
	}
}

func TestPlanUpReturnsDuplicateMigrationVersionError(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120001", "create_posts", "checksum-2"),
	}

	_, err := planUp(migrations, nil)
	if !errors.Is(err, ErrDuplicateMigrationVersion) {
		t.Fatalf("planUp() error = %v, want ErrDuplicateMigrationVersion", err)
	}
}

func TestPlanDownReturnsLatestAppliedMigration(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120002", "create_posts", "checksum-2"),
	}

	got, err := planDown(migrations, applied)
	if err != nil {
		t.Fatalf("planDown() error = %v", err)
	}

	if got.Version != "20260701120002" {
		t.Fatalf("version = %q, want %q", got.Version, "20260701120002")
	}
}

func TestPlanDownReturnsNoAppliedMigrationsError(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
	}

	_, err := planDown(migrations, nil)
	if !errors.Is(err, ErrNoAppliedMigrations) {
		t.Fatalf("planDown() error = %v, want ErrNoAppliedMigrations", err)
	}
}

func TestPlanDownReturnsChangedMigrationError(t *testing.T) {
	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "new-checksum"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "old-checksum"),
	}

	_, err := planDown(migrations, applied)
	if !errors.Is(err, ErrChangedMigration) {
		t.Fatalf("planDown() error = %v, want ErrChangedMigration", err)
	}
}

func TestPlanDownReturnsOrphanedMigrationError(t *testing.T) {
	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
	}

	_, err := planDown(nil, applied)
	if !errors.Is(err, ErrOrphanedMigration) {
		t.Fatalf("planDown() error = %v, want ErrOrphanedMigration", err)
	}
}

func newMigration(version string, name string, checksum string) domain.Migration {
	return domain.Migration{
		Version:  version,
		Name:     name,
		Type:     domain.MigrationTypeSQL,
		Checksum: checksum,
	}
}

func newAppliedRecord(version string, name string, checksum string) domain.VersionRecord {
	return domain.VersionRecord{
		Version:  version,
		Name:     name,
		Status:   domain.StatusApplied,
		Checksum: checksum,
	}
}

func migrationVersions(migrations []domain.Migration) []string {
	versions := make([]string, 0, len(migrations))

	for _, migration := range migrations {
		versions = append(versions, migration.Version)
	}

	return versions
}
