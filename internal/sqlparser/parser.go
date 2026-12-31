package sqlparser

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	upDirective   = "-- +holgut Up"
	downDirective = "-- +holgut Down"
)

var ErrInvalidFormat = errors.New("invalid SQL migration format")

type Sections struct {
	Up   string
	Down string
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
	lines := strings.Split(strings.ReplaceAll(input, "\r\n", "\n"), "\n")
	var problems []Problem
	add := func(line int, code, message string) {
		text := lines[line-1]
		indent := len(text) - len(strings.TrimLeftFunc(text, unicode.IsSpace))
		problems = append(problems, Problem{line, utf8.RuneCountInString(text[:indent]) + 1, code, message})
	}

	var state lexicalState
	var up, down int
	var before, upSQL, downSQL bool
	for i, line := range lines {
		n := i + 1
		if state.outside() {
			switch strings.TrimSpace(line) {
			case "":
				continue
			case upDirective:
				if up != 0 {
					add(n, "HG_DUPLICATE_UP", "duplicate "+upDirective+" directive")
				} else {
					up = n
				}
				continue
			case downDirective:
				switch {
				case up == 0:
					add(n, "HG_DIRECTIVE_ORDER", downDirective+" must follow "+upDirective)
				case down != 0:
					add(n, "HG_DUPLICATE_DOWN", "duplicate "+downDirective+" directive")
				default:
					down = n
				}
				continue
			}
		}

		if !state.scan(line) {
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

	return Sections{
		Up:   strings.TrimSpace(strings.Join(lines[up:down-1], "\n")),
		Down: strings.TrimSpace(strings.Join(lines[down:], "\n")),
	}, nil
}
