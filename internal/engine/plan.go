package engine

import (
	"errors"
	"sort"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

var (
	ErrDuplicateMigrationVersion = domain.ErrDuplicateMigrationVersion
	ErrChangedMigration          = domain.ErrChangedMigration
	ErrOrphanedMigration         = domain.ErrOrphanedMigration
	ErrOutOfOrderMigration       = domain.ErrOutOfOrderMigration
	ErrNoAppliedMigrations       = errors.New("no applied migrations")
)

type historyIndex struct {
	local    map[string]domain.Migration
	recorded map[string]domain.VersionRecord
	current  domain.VersionRecord
	latest   string
}

// Both directions must reject the same conflict. Check records in history
// order rather than iterating over a map with an arbitrary first mismatch.
func indexHistory(files []domain.Migration, records []domain.VersionRecord) (historyIndex, error) {
	h := historyIndex{
		local:    make(map[string]domain.Migration, len(files)),
		recorded: make(map[string]domain.VersionRecord, len(records)),
	}
	for _, file := range files {
		if previous, ok := h.local[file.Version]; ok {
			return historyIndex{}, domain.DuplicateVersion(file.Version, previous.Name, file.Name, "")
		}
		h.local[file.Version] = file
	}
	for _, record := range records {
		if previous, ok := h.recorded[record.Version]; ok {
			return historyIndex{}, domain.DuplicateVersion(record.Version, previous.Name, record.Name, "")
		}
		h.recorded[record.Version] = record
		// Failed and rolled-back versions still occupy their identifiers.
		h.latest = max(h.latest, record.Version)
		if record.Status == domain.StatusApplied && record.Version > h.current.Version {
			h.current = record
		}
	}
	for _, record := range records {
		if record.Status != domain.StatusApplied {
			continue
		}
		file, ok := h.local[record.Version]
		if !ok || file.Checksum != record.Checksum {
			return historyIndex{}, domain.HistoryConflict(record, file)
		}
	}
	return h, nil
}

func planUp(
	migrations []domain.Migration,
	records []domain.VersionRecord,
) ([]domain.Migration, error) {
	h, err := indexHistory(migrations, records)
	if err != nil {
		return nil, err
	}
	pending := make([]domain.Migration, 0)
	for _, file := range migrations {
		if h.recorded[file.Version].Status != domain.StatusApplied {
			pending = append(pending, file)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].Version < pending[j].Version
	})
	if len(pending) > 0 && pending[0].Version < h.current.Version {
		var suggestion string
		if _, attempted := h.recorded[pending[0].Version]; !attempted {
			suggestion = domain.NextVersion(max(h.latest, pending[len(pending)-1].Version))
		}
		return nil, domain.OutOfOrder(pending[0], h.current, suggestion)
	}
	return pending, nil
}

func planDown(
	migrations []domain.Migration,
	records []domain.VersionRecord,
) (domain.Migration, error) {
	h, err := indexHistory(migrations, records)
	if err != nil {
		return domain.Migration{}, err
	}
	if h.current.Version == "" {
		return domain.Migration{}, ErrNoAppliedMigrations
	}
	return h.local[h.current.Version], nil
}
