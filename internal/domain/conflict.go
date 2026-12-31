package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrDuplicateMigrationVersion = errors.New("duplicate migration version")
	ErrChangedMigration          = errors.New("changed migration")
	ErrOrphanedMigration         = errors.New("orphaned migration")
	ErrOutOfOrderMigration       = errors.New("out-of-order migration")
)

// MigrationConflict describes a rejected comparison, never an executed step.
// For duplicates OtherName is the other local migration. For history conflicts
// it is the recorded name. SuggestedVersion is advisory and is not reserved.
type MigrationConflict struct {
	Version, LocalName, OtherName   string
	CurrentVersion                  string
	LocalChecksum, RecordedChecksum string
	SuggestedVersion                string
	cause                           error
}

func (c *MigrationConflict) Unwrap() error { return c.cause }

func (c *MigrationConflict) Code() string {
	switch {
	case errors.Is(c.cause, ErrDuplicateMigrationVersion):
		return "HG_DUPLICATE_VERSION"
	case errors.Is(c.cause, ErrChangedMigration):
		return "HG_CHANGED_MIGRATION"
	case errors.Is(c.cause, ErrOrphanedMigration):
		return "HG_ORPHANED_MIGRATION"
	case errors.Is(c.cause, ErrOutOfOrderMigration):
		return "HG_OUT_OF_ORDER"
	default:
		return "MIGRATION_ERROR"
	}
}

func (c *MigrationConflict) Error() string {
	var detail string
	switch {
	case errors.Is(c.cause, ErrDuplicateMigrationVersion):
		detail = fmt.Sprintf("duplicate migration version %q: %q and %q", c.Version, c.LocalName, c.OtherName)
	case errors.Is(c.cause, ErrChangedMigration):
		return fmt.Sprintf("changed migration %q: local %q%s, recorded %q%s; restore the original migration and put changes in a new one",
			c.Version, c.LocalName, checksumLabel(c.LocalChecksum), c.OtherName, checksumLabel(c.RecordedChecksum))
	case errors.Is(c.cause, ErrOrphanedMigration):
		return fmt.Sprintf("orphaned migration %q: recorded %q is missing from source; restore the original migration from version control",
			c.Version, c.OtherName)
	case errors.Is(c.cause, ErrOutOfOrderMigration):
		detail = fmt.Sprintf("out-of-order migration: local %q %q precedes applied %q %q",
			c.Version, c.LocalName, c.CurrentVersion, c.OtherName)
	default:
		return "migration conflict"
	}
	if c.SuggestedVersion != "" {
		return detail + "; only for an unpublished change never applied anywhere, consider UTC version " + c.SuggestedVersion + " after checking all environments"
	}
	return detail + "; do not renumber published migrations"
}

// A legacy history column can contain arbitrary text, not necessarily a digest.
func checksumLabel(sum string) string {
	if len(sum) != 64 || strings.Trim(sum, "0123456789abcdefABCDEF") != "" {
		return ""
	}
	return " sha256=" + sum
}

// NextVersion uses calendar arithmetic. Legacy 14-digit identifiers need
// not represent a timestamp; never invent a suggestion for those.
func NextVersion(latest string) string {
	const layout = "20060102150405"
	at, err := time.Parse(layout, latest)
	if err != nil || at.Format(layout) != latest || latest == "99991231235959" {
		return ""
	}
	return at.Add(time.Second).Format(layout)
}

func DuplicateVersion(version, first, second, suggested string) *MigrationConflict {
	return &MigrationConflict{cause: ErrDuplicateMigrationVersion, Version: version,
		LocalName: first, OtherName: second, SuggestedVersion: suggested}
}

func OutOfOrder(local Migration, current VersionRecord, suggested string) *MigrationConflict {
	return &MigrationConflict{cause: ErrOutOfOrderMigration, Version: local.Version, LocalName: local.Name,
		CurrentVersion: current.Version, OtherName: current.Name, SuggestedVersion: suggested}
}

func HistoryConflict(record VersionRecord, local Migration) *MigrationConflict {
	c := &MigrationConflict{cause: ErrChangedMigration, Version: record.Version, LocalName: local.Name,
		OtherName: record.Name, LocalChecksum: local.Checksum, RecordedChecksum: record.Checksum}
	if local.Version == "" {
		c.cause = ErrOrphanedMigration
	}
	return c
}
