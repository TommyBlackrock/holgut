package engine

import (
	"errors"
	"fmt"
	"sort"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

var (
	ErrDuplicateMigrationVersion = errors.New("duplicate migration version")
	ErrChangedMigration          = errors.New("changed migration")
	ErrOrphanedMigration         = errors.New("orphaned migration")
	ErrOutOfOrderMigration       = errors.New("out-of-order migration")
	ErrNoAppliedMigrations       = errors.New("no applied migrations")
)

func planUp(
	migrations []domain.Migration,
	appliedMigrations []domain.VersionRecord,
) ([]domain.Migration, error) {
	sortedMigrations := append([]domain.Migration(nil), migrations...)
	sort.Slice(sortedMigrations, func(i, j int) bool {
		return sortedMigrations[i].Version < sortedMigrations[j].Version
	})

	migrationsByVersion := make(map[string]domain.Migration, len(sortedMigrations))
	for _, migration := range sortedMigrations {
		previous, ok := migrationsByVersion[migration.Version]
		if ok {
			return nil, fmt.Errorf(
				"%w: version %q in %q and %q",
				ErrDuplicateMigrationVersion,
				migration.Version,
				previous.Name,
				migration.Name,
			)
		}

		migrationsByVersion[migration.Version] = migration
	}

	appliedByVersion := make(map[string]domain.VersionRecord, len(appliedMigrations))
	maxAppliedVersion := ""

	for _, record := range appliedMigrations {
		previous, ok := appliedByVersion[record.Version]
		if ok {
			return nil, fmt.Errorf(
				"%w: applied version %q in %q and %q",
				ErrDuplicateMigrationVersion,
				record.Version,
				previous.Name,
				record.Name,
			)
		}

		appliedByVersion[record.Version] = record

		if record.Version > maxAppliedVersion {
			maxAppliedVersion = record.Version
		}
	}

	for version, record := range appliedByVersion {
		migration, ok := migrationsByVersion[version]
		if !ok {
			return nil, fmt.Errorf(
				"%w: applied version %q is missing from source",
				ErrOrphanedMigration,
				record.Version,
			)
		}

		if migration.Checksum != record.Checksum {
			return nil, fmt.Errorf(
				"%w: version %q checksum mismatch",
				ErrChangedMigration,
				version,
			)
		}
	}

	pending := make([]domain.Migration, 0)

	for _, migration := range sortedMigrations {
		if _, ok := appliedByVersion[migration.Version]; ok {
			continue
		}

		if maxAppliedVersion != "" && migration.Version < maxAppliedVersion {
			return nil, fmt.Errorf(
				"%w: version %q is lower than current DB version %q",
				ErrOutOfOrderMigration,
				migration.Version,
				maxAppliedVersion,
			)
		}

		pending = append(pending, migration)
	}

	return pending, nil
}

func planDown(
	migrations []domain.Migration,
	appliedMigrations []domain.VersionRecord,
) (domain.Migration, error) {
	if len(appliedMigrations) == 0 {
		return domain.Migration{}, ErrNoAppliedMigrations
	}

	sortedMigrations := append([]domain.Migration(nil), migrations...)
	sort.Slice(sortedMigrations, func(i, j int) bool {
		return sortedMigrations[i].Version < sortedMigrations[j].Version
	})

	migrationsByVersion := make(map[string]domain.Migration, len(sortedMigrations))
	for _, migration := range sortedMigrations {
		previous, ok := migrationsByVersion[migration.Version]
		if ok {
			return domain.Migration{}, fmt.Errorf(
				"%w: version %q in %q and %q",
				ErrDuplicateMigrationVersion,
				migration.Version,
				previous.Name,
				migration.Name,
			)
		}

		migrationsByVersion[migration.Version] = migration
	}

	appliedByVersion := make(map[string]domain.VersionRecord, len(appliedMigrations))
	maxAppliedVersion := ""

	for _, record := range appliedMigrations {
		previous, ok := appliedByVersion[record.Version]
		if ok {
			return domain.Migration{}, fmt.Errorf(
				"%w: applied version %q in %q and %q",
				ErrDuplicateMigrationVersion,
				record.Version,
				previous.Name,
				record.Name,
			)
		}

		appliedByVersion[record.Version] = record

		if record.Version > maxAppliedVersion {
			maxAppliedVersion = record.Version
		}
	}

	for version, record := range appliedByVersion {
		migration, ok := migrationsByVersion[version]
		if !ok {
			return domain.Migration{}, fmt.Errorf(
				"%w: applied version %q is missing from source",
				ErrOrphanedMigration,
				record.Version,
			)
		}

		if migration.Checksum != record.Checksum {
			return domain.Migration{}, fmt.Errorf(
				"%w: version %q checksum mismatch",
				ErrChangedMigration,
				version,
			)
		}
	}

	return migrationsByVersion[maxAppliedVersion], nil
}
