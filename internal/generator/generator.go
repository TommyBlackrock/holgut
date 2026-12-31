package generator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const timestampLayout = "20060102150405"

const sqlTemplate = `-- +holgut Up

-- +holgut Down
`

var (
	// ErrInvalidMigrationName means a user supplied migration name cannot be safely used.
	ErrInvalidMigrationName = errors.New("invalid migration name")
	// ErrMigrationVersionExists means a timestamp is already reserved or in use.
	ErrMigrationVersionExists = errors.New("migration version already exists")
)

var normalizedNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Clock provides time for migration version generation.
type Clock interface {
	Now() time.Time
}

// ClockFunc adapts a function to Clock.
type ClockFunc func() time.Time

// Now returns the current time from f.
func (f ClockFunc) Now() time.Time {
	return f()
}

type realClock struct{}

func (realClock) Now() time.Time {
	return time.Now().UTC()
}

// Generator creates migration files.
type Generator struct {
	dir   string
	clock Clock
}

// MigrationFile describes a generated migration file.
type MigrationFile struct {
	Path    string
	Version string
	Name    string
}

// New returns a migration file generator.
func New(dir string, clock Clock) *Generator {
	if clock == nil {
		clock = realClock{}
	}

	return &Generator{
		dir:   dir,
		clock: clock,
	}
}

// CreateSQL creates a new SQL migration file from the default Holgut template.
func (g *Generator) CreateSQL(name string) (created MigrationFile, err error) {
	normalizedName, err := NormalizeMigrationName(name)
	if err != nil {
		return MigrationFile{}, err
	}

	if err := os.MkdirAll(g.dir, 0o755); err != nil {
		return MigrationFile{}, fmt.Errorf("create migrations dir: %w", err)
	}

	version := g.clock.Now().UTC().Format(timestampLayout)
	// O_EXCL on the final path alone cannot serialize different names. Reserve
	// the version across processes before scanning for an existing migration.
	reservation := filepath.Join(g.dir, ".holgut-"+version+".lock")
	if err := os.Mkdir(reservation, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return MigrationFile{}, versionCollision(version)
		}
		return MigrationFile{}, fmt.Errorf("reserve migration version %s: %w", version, err)
	}
	defer func() {
		releaseErr := os.Remove(reservation)
		if releaseErr == nil {
			return
		}
		if err == nil {
			err = fmt.Errorf("created %s but could not release version reservation: %w", created.Path, releaseErr)
			return
		}
		err = errors.Join(err, fmt.Errorf("release version reservation: %w", releaseErr))
	}()

	if err := ensureVersionDoesNotExist(g.dir, version); err != nil {
		return MigrationFile{}, err
	}

	filename := version + "_" + normalizedName + ".sql"
	path := filepath.Join(g.dir, filename)

	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return MigrationFile{}, versionCollision(version)
		}

		return MigrationFile{}, fmt.Errorf("create migration file: %w", err)
	}

	if err := writeAndClose(file, path); err != nil {
		return MigrationFile{}, err
	}

	return MigrationFile{
		Path:    path,
		Version: version,
		Name:    normalizedName,
	}, nil
}

// NormalizeMigrationName converts a user migration name to lowercase snake_case.
func NormalizeMigrationName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: empty name", ErrInvalidMigrationName)
	}

	if filepath.IsAbs(name) || strings.Contains(name, "/") || strings.Contains(name, `\`) {
		return "", fmt.Errorf("%w: path separators are not allowed", ErrInvalidMigrationName)
	}

	if name == "." || name == ".." || strings.Contains(name, "..") {
		return "", fmt.Errorf("%w: path traversal is not allowed", ErrInvalidMigrationName)
	}

	var builder strings.Builder
	previousUnderscore := false

	for _, char := range name {
		switch {
		case char >= 'a' && char <= 'z':
			builder.WriteRune(char)
			previousUnderscore = false
		case char >= 'A' && char <= 'Z':
			builder.WriteRune(char + ('a' - 'A'))
			previousUnderscore = false
		case char >= '0' && char <= '9':
			builder.WriteRune(char)
			previousUnderscore = false
		case char == '_' || char == '-' || char == ' ' || char == '\t':
			if !previousUnderscore {
				builder.WriteByte('_')
				previousUnderscore = true
			}
		default:
			return "", fmt.Errorf("%w: unsupported character %q", ErrInvalidMigrationName, char)
		}
	}

	normalized := strings.Trim(builder.String(), "_")
	if !normalizedNamePattern.MatchString(normalized) {
		return "", fmt.Errorf(
			"%w: normalized name %q must match %s",
			ErrInvalidMigrationName,
			normalized,
			normalizedNamePattern.String(),
		)
	}

	return normalized, nil
}

func versionCollision(version string) error {
	return fmt.Errorf("%w: %s is reserved or in use, retry in a second", ErrMigrationVersionExists, version)
}

func ensureVersionDoesNotExist(dir string, version string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read migrations dir: %w", err)
	}

	prefix := version + "_"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			return versionCollision(version)
		}
	}

	return nil
}

func writeAndClose(file *os.File, path string) (err error) {
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close migration file: %w", closeErr))
		}

		if err != nil {
			if removeErr := os.Remove(path); removeErr != nil {
				err = errors.Join(err, fmt.Errorf("remove incomplete migration file: %w", removeErr))
			}
		}
	}()

	if _, err := file.WriteString(sqlTemplate); err != nil {
		return fmt.Errorf("write migration template: %w", err)
	}

	return nil
}
