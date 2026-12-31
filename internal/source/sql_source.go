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
	"strings"
	"unicode/utf8"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlparser"
	"github.com/TommyBlackrock/holgut/internal/sqlsafety"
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
	return s.load(ctx, false)
}

func (s *SQLSource) AllForPlan(ctx context.Context) ([]domain.Migration, error) {
	return s.load(ctx, true)
}

func (s *SQLSource) load(ctx context.Context, assess bool) ([]domain.Migration, error) {
	migrations := make([]domain.Migration, 0)
	err := s.walk(ctx, assess, func(file sqlFile) error {
		var upBlocked, downBlocked error
		var findings []domain.SafetyFinding
		for _, f := range file.problems {
			if f.Direction == domain.DirectionUp {
				findings = append(findings, domain.SafetyFinding{
					Path: f.Path, Line: f.Line, Column: f.Column,
					Code: f.Code, Severity: f.Severity, Message: f.Message,
				})
			}
			if f.Severity != "error" {
				continue
			}
			switch f.Direction {
			case domain.DirectionUp:
				if upBlocked == nil {
					upBlocked = f
				}
			case domain.DirectionDown:
				if downBlocked == nil {
					downBlocked = f
				}
			default:
				return f
			}
		}
		sum := sha256.Sum256(file.data)
		migrations = append(migrations, domain.Migration{
			Batch: file.sections.Batch, RequiresBatch: file.sections.RequiresBatch,
			Version:         file.version,
			Name:            file.name,
			Type:            domain.MigrationTypeSQL,
			Checksum:        hex.EncodeToString(sum[:]),
			UpSQL:           file.sections.Up,
			DownSQL:         file.sections.Down,
			ConcurrentIndex: file.index,
			UpBlocked:       upBlocked,
			UpFindings:      findings,
			UpRisks:         file.upRisks,
			DownBlocked:     downBlocked,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return migrations, nil
}

type sqlFile struct {
	path, version, name string
	data                []byte
	sections            sqlparser.Sections
	index               *domain.Index
	problems            []Finding
	upRisks             []domain.OperationRisk
}

func (f *sqlFile) problem(line, column int, code, message string, cause error) {
	f.problems = append(f.problems, Finding{
		Path: f.path, Line: line, Column: column, Code: code,
		Severity: "error", Message: message, cause: cause,
	})
}

// walk shares discovery and parsing between fail-fast execution and offline
// validation. ReadDir orders filenames by their fixed-width version prefix.
func (s *SQLSource) walk(ctx context.Context, assess bool, visit func(sqlFile) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("read migrations dir: %w", err)
	}
	seen := make(map[string]string)
	batches := make(map[string]bool)
	var suggestion string
	var suggestionsStarted bool
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		filename := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(filename, ".sql") {
			continue
		}

		file := sqlFile{path: filepath.Join(s.dir, filename)}
		if match := sqlFilenamePattern.FindStringSubmatch(filename); match == nil {
			file.problem(1, 1, "HG_FILENAME", "expected <14-digit-version>_<name>.sql", ErrInvalidMigrationFilename)
		} else {
			file.version, file.name = match[1], match[2]
			if previous, ok := seen[file.version]; ok {
				if !suggestionsStarted {
					suggestion = latestSQLVersion(entries)
					suggestionsStarted = true
				}
				suggestion = domain.NextVersion(suggestion)
				conflict := domain.DuplicateVersion(file.version, previous, filename, suggestion)
				file.problem(1, 1, conflict.Code(), conflict.Error(), errors.Join(ErrInvalidMigrationFilename, conflict))
			} else {
				seen[file.version] = filename
			}
		}

		file.read(entry.Type(), s.allowNonUTF8, assess)
		for _, v := range file.sections.RequiresBatch {
			if !batches[v] {
				file.problem(1, 1, "HG_BATCH_DEPENDENCY", "RequiresBatch must reference an earlier Batch version: "+v, sqlparser.ErrInvalidFormat)
			}
		}
		if file.sections.Batch != nil {
			batches[file.version] = true
		}
		if err := visit(file); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// ReadDir already sorted the entries. Only collisions need a look ahead.
func latestSQLVersion(entries []os.DirEntry) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if !entries[i].IsDir() {
			if match := sqlFilenamePattern.FindStringSubmatch(entries[i].Name()); match != nil {
				return match[1]
			}
		}
	}
	return ""
}

func (f *sqlFile) read(mode os.FileMode, allowNonUTF8, assess bool) {
	// Follow file symlinks as before, but do not block on named pipes.
	if mode&os.ModeSymlink != 0 {
		info, err := os.Stat(f.path)
		if err != nil {
			f.problem(1, 1, "HG_READ_FILE", "cannot resolve migration file", err)
			return
		}
		mode = info.Mode()
	}
	if !mode.IsRegular() {
		f.problem(1, 1, "HG_FILE_TYPE", "expected a regular SQL file", ErrInvalidMigrationFile)
		return
	}
	data, err := os.ReadFile(f.path)
	if err != nil {
		f.problem(1, 1, "HG_READ_FILE", "cannot read migration file", err)
		return
	}
	f.data = data // Checksum includes any BOM and the original line endings.
	body := bytes.TrimPrefix(data, bomPrefix)
	if i := bytes.IndexByte(body, 0); i >= 0 {
		line, column := position(body[:i])
		f.problem(line, column, "HG_NUL", "NUL bytes are not allowed", ErrInvalidMigrationFile)
	}
	if !allowNonUTF8 {
		if i := invalidUTF8Offset(body); i >= 0 {
			line, column := position(body[:i])
			f.problem(line, column, "HG_UTF8", "invalid UTF-8 encoding", ErrInvalidMigrationFile)
		}
	}
	var concurrent []Finding
	sections, problems := sqlparser.InspectStatements(string(body), func(direction domain.Direction, tokens []sqlparser.Token) {
		if sqlsafety.ConcurrentIndex(tokens) {
			concurrent = append(concurrent, Finding{
				Path: f.path, Line: tokens[0].Line, Column: tokens[0].Column, Direction: direction,
				Code: "HG011_REQUIRES_NO_TRANSACTION", Severity: "error", cause: sqlsafety.ErrRequiresNoTransaction,
				Message: "concurrent index operations require a separate -- +holgut NoTransaction file",
			})
		}
		var codes []string
		sqlsafety.Check(tokens, func(at sqlparser.Token, code, message string) {
			if assess && direction == domain.DirectionUp {
				codes = append(codes, code)
			}
			finding := Finding{
				Path: f.path, Line: at.Line, Column: at.Column, Direction: direction,
				Code: code, Severity: "warn", Message: message,
			}
			if code == sqlsafety.TransactionControl {
				finding.Severity = "error"
				finding.cause = sqlsafety.ErrTransactionControl
			}
			f.problems = append(f.problems, finding)
		})
		if assess && direction == domain.DirectionUp {
			f.upRisks = append(f.upRisks, sqlsafety.Assess(tokens, codes)...)
		}
	})
	for _, p := range problems {
		f.problem(p.Line, p.Column, p.Code, p.Message, p)
	}
	if len(problems) == 0 {
		if sections.NoTransaction {
			var ok bool
			f.index, ok = sections.ConcurrentIndex()
			if !ok {
				f.problem(1, 1, "HG_NO_TRANSACTION_INDEX",
					"expected CREATE [UNIQUE] INDEX CONCURRENTLY on plain B-tree columns and matching DROP INDEX CONCURRENTLY",
					sqlparser.ErrInvalidFormat)
			}
		} else {
			f.problems = append(f.problems, concurrent...)
		}
	}
	f.sections = sections
}

func invalidUTF8Offset(data []byte) int {
	if !utf8.Valid(data) {
		for i := 0; i < len(data); {
			r, n := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && n == 1 {
				return i
			}
			i += n
		}
	}
	return -1
}

func position(prefix []byte) (int, int) {
	return bytes.Count(prefix, []byte{'\n'}) + 1, utf8.RuneCount(prefix[bytes.LastIndexByte(prefix, '\n')+1:]) + 1
}
