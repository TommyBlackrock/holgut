package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

var bomPrefix = []byte("\xef\xbb\xbf")

var (
	ErrInvalidMigrationFilename = errors.New("invalid migration file name")
	ErrInvalidMigrationFile     = errors.New("invalid migration file")
)

var sqlFilenamePattern = regexp.MustCompile(`^([0-9]{14})_(.+)\.sql$`)

type SQLSource struct {
	dir          string
	allowNonUTF8 bool
}

func NewSQL(dir string, allowNonUTF8 bool) *SQLSource {
	return &SQLSource{
		dir:          dir,
		allowNonUTF8: allowNonUTF8,
	}
}

func (s *SQLSource) All(ctx context.Context) ([]domain.Migration, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}

	migrations := make([]domain.Migration, 0, len(entries))
	seenVersions := make(map[string]string)

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		if entry.IsDir() {
			continue
		}

		filename := entry.Name()
		if !strings.HasSuffix(filename, ".sql") {
			continue
		}

		version, name, err := parseSQLFilename(filename)
		if err != nil {
			return nil, fmt.Errorf("parse migration filename %q: %w", filename, err)
		}

		if previousName, ok := seenVersions[version]; ok {
			return nil, fmt.Errorf(
				"%w: duplicate. version %q in %q and %q",
				ErrInvalidMigrationFilename,
				version,
				previousName,
				filename,
			)
		}
		seenVersions[version] = filename

		migration, err := s.loadMigration(filepath.Join(s.dir, filename), version, name)
		if err != nil {
			return nil, err
		}

		migrations = append(migrations, migration)
	}

	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version < migrations[j].Version
	})

	return migrations, nil
}

func (s *SQLSource) loadMigration(path, version, name string) (domain.Migration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return domain.Migration{}, fmt.Errorf("read migration file %q: %w", path, err)
	}

	if bytes.Contains(data, []byte{0}) {
		return domain.Migration{}, fmt.Errorf(
			"%w: %q contains NUL byte",
			ErrInvalidMigrationFile,
			path,
		)
	}

	if !s.allowNonUTF8 && !utf8.Valid(data) {
		return domain.Migration{}, fmt.Errorf(
			"%w: %q is not valid UTF-8",
			ErrInvalidMigrationFile,
			path,
		)
	}

	parseData := bytes.TrimPrefix(data, bomPrefix) // Remove BOM if present

	sections, err := sqlparser.Parse(string(parseData))
	if err != nil {
		return domain.Migration{}, fmt.Errorf("parse migration file %q: %w", path, err)
	}

	sum := sha256.Sum256(data)

	return domain.Migration{
		Version:  version,
		Name:     name,
		Type:     domain.MigrationTypeSQL,
		Checksum: hex.EncodeToString(sum[:]),
		UpSQL:    sections.Up,
		DownSQL:  sections.Down,
	}, nil
}

func parseSQLFilename(filename string) (version, name string, err error) {
	matches := sqlFilenamePattern.FindStringSubmatch(filename)
	if matches == nil {
		return "", "", fmt.Errorf(
			"%w: %q, expected <14-digit-version>_<name>.sql",
			ErrInvalidMigrationFilename,
			filename,
		)
	}
	return matches[1], matches[2], nil
}
