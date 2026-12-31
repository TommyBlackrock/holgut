package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

var (
	ErrInvalidGoMigration = errors.New("invalid go migration")
)

var goVersionPattern = regexp.MustCompile(`^[0-9]{14}$`)

type GoSource struct {
	migrations []domain.GoMigration
}

func NewGo(migrations []domain.GoMigration) *GoSource {
	return &GoSource{
		migrations: append([]domain.GoMigration(nil), migrations...),
	}
}

func (s *GoSource) All(ctx context.Context) ([]domain.Migration, error) {
	result := make([]domain.Migration, 0, len(s.migrations))
	seenVersions := make(map[string]string, len(s.migrations))

	for _, migration := range s.migrations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		normalized, err := normalizeGoMigration(migration)
		if err != nil {
			return nil, err
		}

		if previousName, ok := seenVersions[normalized.Version]; ok {
			var latest string
			for _, m := range s.migrations {
				latest = max(latest, strings.TrimSpace(m.Version))
			}
			conflict := domain.DuplicateVersion(normalized.Version, previousName, normalized.Name, domain.NextVersion(latest))
			return nil, fmt.Errorf("%w: %w", ErrInvalidGoMigration, conflict)
		}
		seenVersions[normalized.Version] = normalized.Name

		result = append(result, normalized)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Version < result[j].Version
	})

	return result, nil
}

func normalizeGoMigration(migration domain.GoMigration) (domain.Migration, error) {
	version := strings.TrimSpace(migration.Version)
	if !goVersionPattern.MatchString(version) {
		return domain.Migration{}, fmt.Errorf(
			"%w: version %q must be 14 digits",
			ErrInvalidGoMigration,
			migration.Version,
		)
	}

	name := strings.TrimSpace(migration.Name)
	if name == "" {
		return domain.Migration{}, fmt.Errorf("%w: empty name", ErrInvalidGoMigration)
	}

	if migration.Up == nil {
		return domain.Migration{}, fmt.Errorf("%w: migration %s has nil up function", ErrInvalidGoMigration, version)
	}

	if migration.Down == nil {
		return domain.Migration{}, fmt.Errorf("%w: migration %s has nil down function", ErrInvalidGoMigration, version)
	}

	return domain.Migration{
		Version:  version,
		Name:     name,
		Type:     domain.MigrationTypeGo,
		Checksum: goMigrationChecksum(version, name),
		UpFunc:   migration.Up,
		DownFunc: migration.Down,
	}, nil
}

func goMigrationChecksum(version string, name string) string {
	sum := sha256.Sum256([]byte("go\x00" + version + "\x00" + name))

	return hex.EncodeToString(sum[:])
}
