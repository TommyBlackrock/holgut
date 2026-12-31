package sqlparser

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

const (
	upDirective       = "-- +holgut Up"
	downDirective     = "-- +holgut Down"
	noTxDirective     = "-- +holgut NoTransaction"
	batchDirective    = "-- +holgut Batch"
	requiresDirective = "-- +holgut RequiresBatch"
)

var ErrInvalidFormat = errors.New("invalid SQL migration format")

type Sections struct {
	Batch         *domain.Batch
	RequiresBatch []string
	Up            string
	Down          string
	NoTransaction bool
}

// Problem locates a structural error in the original file, using one-based coordinates.
type Problem struct {
	Line, Column  int
	Code, Message string
}

func (p Problem) Error() string {
	return fmt.Sprintf("%s at %d:%d: %s", ErrInvalidFormat, p.Line, p.Column, p.Message)
}

func (p Problem) Unwrap() error { return ErrInvalidFormat }

func Parse(input string) (Sections, error) {
	sections, problems := Inspect(input)
	if len(problems) != 0 {
		return Sections{}, problems[0]
	}
	return sections, nil
}

// Inspect returns all structural problems without splitting SQL statements.
func Inspect(input string) (Sections, []Problem) {
	return InspectStatements(input, nil)
}

// Token holds an unquoted keyword or punctuation and one-based source coordinates.
// Quoted identifiers and literal values are represented by a placeholder.
type Token struct {
	Text         string
	Line, Column int
	spelling     string
}

// Identifier returns a normalized PostgreSQL name for a token at a known
// identifier position. Unknown spellings must not be used for catalog lookups.
func (t Token) Identifier() string {
	if t.spelling != "" {
		return identifierName(t.spelling)
	}
	return identifierName(t.Text)
}

// InspectStatements exposes a temporary token slice for static checks only.
// Retain only a bounded prefix of INSERT and VALUES statements.
// Execution always uses the original section, never the token stream.
func InspectStatements(input string, visit func(domain.Direction, []Token)) (Sections, []Problem) {
	lines := strings.Split(strings.ReplaceAll(input, "\r\n", "\n"), "\n")
	var problems []Problem
	add := func(line int, code, message string) {
		text := lines[line-1]
		indent := len(text) - len(strings.TrimLeftFunc(text, unicode.IsSpace))
		problems = append(problems, Problem{line, utf8.RuneCountInString(text[:indent]) + 1, code, message})
	}

	var state lexicalState
	var direction domain.Direction
	var statement statementTokens
	var noTx bool
	var batch *domain.Batch
	var dependencies []string
	var count int
	flush := func() {
		if (noTx || batch != nil) && len(statement.tokens) != 0 {
			count++
			if count == 2 {
				at := statement.tokens[0]
				problems = append(problems, Problem{at.Line, at.Column, "HG_MULTIPLE_STATEMENTS",
					"Batch and NoTransaction require exactly one statement per section"})
			}
		}
		if visit != nil && len(statement.tokens) != 0 {
			visit(direction, statement.tokens)
		}
		statement = statementTokens{tokens: statement.tokens[:0]}
	}
	var up, down int
	var before, upSQL, downSQL bool
	for i, line := range lines {
		n := i + 1
		if state.outside() && statement.atomicDepth == 0 {
			switch strings.TrimSpace(line) {
			case "":
				continue
			case noTxDirective:
				switch {
				case batch != nil:
					add(n, "HG_BATCH_DIRECTIVE", "Batch and NoTransaction cannot be combined")
				case up != 0:
					add(n, "HG_DIRECTIVE_ORDER", noTxDirective+" must precede "+upDirective)
				case noTx:
					add(n, "HG_DUPLICATE_NO_TRANSACTION", "duplicate "+noTxDirective+" directive")
				default:
					noTx = true
				}
				continue
			case upDirective:
				if up != 0 {
					add(n, "HG_DUPLICATE_UP", "duplicate "+upDirective+" directive")
				} else {
					up = n
					direction = domain.DirectionUp
				}
				continue
			case downDirective:
				switch {
				case up == 0:
					add(n, "HG_DIRECTIVE_ORDER", downDirective+" must follow "+upDirective)
				case down != 0:
					add(n, "HG_DUPLICATE_DOWN", "duplicate "+downDirective+" directive")
				default:
					flush()
					count = 0
					down = n
					direction = domain.DirectionDown
				}
				continue
			default:
				text := strings.TrimSpace(line)
				if strings.HasPrefix(text, "--") {
					fields := strings.Fields(strings.TrimPrefix(text, "--"))
					if len(fields) >= 2 && strings.EqualFold(fields[0], "+holgut") &&
						(strings.EqualFold(fields[1], "Batch") || strings.EqualFold(fields[1], "RequiresBatch")) &&
						!strings.HasPrefix(text, batchDirective) && !strings.HasPrefix(text, requiresDirective) {
						add(n, "HG_BATCH_DIRECTIVE", "expected -- +holgut Batch or -- +holgut RequiresBatch")
						continue
					}
				}
				if strings.HasPrefix(text, batchDirective) {
					fields := strings.Fields(text)
					if up != 0 || noTx || batch != nil || len(fields) != 5 || fields[2] != "Batch" ||
						!batchName.MatchString(fields[3]) || !batchName.MatchString(fields[4]) ||
						strings.HasPrefix(fields[3], "holgut_") {
						add(n, "HG_BATCH_DIRECTIVE", "expected one -- +holgut Batch <table> <key> before Up, without NoTransaction")
					} else {
						batch = &domain.Batch{Table: fields[3], Key: fields[4]}
					}
					continue
				}
				if strings.HasPrefix(text, requiresDirective) {
					fields := strings.Fields(text)
					if up != 0 || len(fields) != 4 || fields[2] != "RequiresBatch" || !batchVersion.MatchString(fields[3]) {
						add(n, "HG_BATCH_DEPENDENCY", "expected -- +holgut RequiresBatch <14-digit-version> before Up")
					} else {
						dependencies = append(dependencies, fields[3])
					}
					continue
				}
				if strings.HasPrefix(text, noTxDirective) {
					add(n, "HG_NO_TRANSACTION_DIRECTIVE", noTxDirective+" takes no arguments")
					continue
				}
			}
		}

		var emit func(int, string)
		if direction != "" {
			offset, column := 0, 1
			emit = func(start int, text string) {
				if text == ";" && statement.atomicDepth == 0 {
					flush()
					return
				}
				column += utf8.RuneCountInString(line[offset:start])
				offset = start
				t := Token{Text: text, Line: n, Column: column}
				if line[start] == '"' || line[start] >= utf8.RuneSelf {
					t.spelling = identifierToken(line, start, text)
				}
				statement.add(t)
			}
		}
		if !state.scan(line, emit) {
			continue
		}
		switch {
		case down != 0:
			downSQL = true
		case up != 0:
			upSQL = true
		case !before:
			add(n, "HG_BEFORE_UP", "SQL before "+upDirective)
			before = true
		}
	}

	flush()
	if up == 0 {
		add(1, "HG_MISSING_UP", "missing "+upDirective+" directive")
	} else if !upSQL {
		add(up, "HG_EMPTY_UP", "add SQL to the Up section")
	}
	if down == 0 {
		add(len(lines), "HG_MISSING_DOWN", "missing "+downDirective+" directive")
	} else if !downSQL {
		add(down, "HG_EMPTY_DOWN", "add SQL to the Down section")
	}
	if !state.outside() {
		add(len(lines), "HG_UNTERMINATED", "unterminated SQL quote or block comment")
	}
	if len(problems) != 0 {
		return Sections{}, problems
	}

	sections := Sections{
		Batch: batch, RequiresBatch: dependencies,
		NoTransaction: noTx,
		Up:            strings.TrimSpace(strings.Join(lines[up:down-1], "\n")),
		Down:          strings.TrimSpace(strings.Join(lines[down:], "\n")),
	}
	if batch != nil {
		for _, part := range []struct {
			line int
			sql  string
		}{{up + 1, sections.Up}, {down + 1, sections.Down}} {
			if !validBatchUpdate(part.sql, batch) {
				add(part.line, "HG_BATCH_SQL", "expected UPDATE <table> SET <column> = <expression> WHERE <key> = ANY($1::bigint[])")
			}
		}
	}
	if len(problems) > 0 {
		return Sections{}, problems
	}
	return sections, nil
}
