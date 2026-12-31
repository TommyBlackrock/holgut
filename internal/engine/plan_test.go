package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestPlanExplainsBranchConflict(t *testing.T) {
	hotfix := newMigration("20260228080000", "hotfix", "patch")
	current := newMigration("20260228100000", "users", "users")
	future := newMigration("20260228235959", "orders", "orders")
	records := []domain.VersionRecord{newAppliedRecord(current.Version, current.Name, current.Checksum)}
	pending, err := planUp([]domain.Migration{future, hotfix, current}, records)
	if !errors.Is(err, ErrOutOfOrderMigration) || pending != nil {
		t.Fatalf("unexpected plan: %+v %v", pending, err)
	}
	for _, want := range []string{hotfix.Version, hotfix.Name, current.Version, current.Name, "20260301000000", "never applied"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestPlanHistoryConflictInBothDirections(t *testing.T) {
	const first = "20261231000000"
	files := []domain.Migration{newMigration(first, "local", "modified")}
	records := []domain.VersionRecord{
		newAppliedRecord(first, "recorded", "original"),
		newAppliedRecord("20261231000001", "missing", "original"),
	}
	_, up := planUp(files, records)
	_, down := planDown(files, records)
	for _, err := range []error{up, down} {
		var c *domain.MigrationConflict
		if !errors.Is(err, ErrChangedMigration) || !errors.As(err, &c) || c.Version != first ||
			c.LocalName != "local" || c.OtherName != "recorded" || c.SuggestedVersion != "" ||
			c.LocalChecksum != "modified" || c.RecordedChecksum != "original" {
			t.Fatalf("inconsistent conflict: %v", err)
		}
	}
}

func TestInactiveRecordsReserveVersionsWithoutBecomingApplied(t *testing.T) {
	head := newMigration("20260101000000", "current", "a")
	later := newMigration("20260101000001", "later", "b")
	early := newMigration("20251231000000", "earlier", "c")
	for _, status := range []domain.Status{domain.StatusFailed, domain.StatusRolledBack} {
		t.Run(string(status), func(t *testing.T) {
			records := []domain.VersionRecord{
				newAppliedRecord(head.Version, head.Name, head.Checksum),
				{Version: later.Version, Name: later.Name, Checksum: "previous", Status: status},
			}
			files := []domain.Migration{head, later}
			pending, err := planUp(files, records)
			if err != nil || len(pending) != 1 || pending[0].Version != later.Version {
				t.Fatalf("expected retry, got %+v, %v", pending, err)
			}
			down, err := planDown(files, records)
			if err != nil || down.Version != head.Version {
				t.Fatalf("wrong rollback target: %+v, %v", down, err)
			}
			if _, err := planDown(files, records[1:]); !errors.Is(err, ErrNoAppliedMigrations) {
				t.Fatalf("unexpected rollback with no applied versions: %v", err)
			}
			_, err = planUp([]domain.Migration{early, head}, records)
			var c *domain.MigrationConflict
			if !errors.As(err, &c) || c.SuggestedVersion != "20260101000002" {
				t.Fatalf("suggestion reused a recorded version: %v", err)
			}
		})
	}
}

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
