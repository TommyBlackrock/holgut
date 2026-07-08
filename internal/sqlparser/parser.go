package sqlparser

import (
	"errors"
	"fmt"
	"strings"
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

type section uint8

const (
	sectionNone section = iota
	sectionUp
	sectionDown
)

func Parse(input string) (Sections, error) {
	input = strings.ReplaceAll(input, "\r\n", "\n")
	lines := strings.Split(input, "\n")

	var (
		current     section
		upBuilder   strings.Builder
		downBuilder strings.Builder
		upFound     bool
		downFound   bool
	)

	for index, line := range lines {
		lineNumber := index + 1

		switch strings.TrimSpace(line) {
		case upDirective:
			if upFound {
				return Sections{}, fmt.Errorf(
					"%w: duplicate %q directive at line %d",
					ErrInvalidFormat,
					upDirective,
					lineNumber,
				)
			}
			if downFound {
				return Sections{}, fmt.Errorf(
					"%w: %q directive found after %q directive at line %d",
					ErrInvalidFormat,
					upDirective,
					downDirective,
					lineNumber,
				)
			}

			upFound = true
			current = sectionUp

		case downDirective:
			if !upFound {
				return Sections{}, fmt.Errorf(
					"%w: %q directive found before %q directive at line %d",
					ErrInvalidFormat,
					downDirective,
					upDirective,
					lineNumber,
				)
			}
			if downFound {
				return Sections{}, fmt.Errorf(
					"%w: duplicate %q directive at line %d",
					ErrInvalidFormat,
					downDirective,
					lineNumber,
				)
			}

			downFound = true
			current = sectionDown

		default:
			switch current {
			case sectionNone:
				if strings.TrimSpace(line) != "" {
					return Sections{}, fmt.Errorf(
						"%w: content before %q at line %d",
						ErrInvalidFormat,
						upDirective,
						lineNumber,
					)
				}
			case sectionUp:
				upBuilder.WriteString(line)
				upBuilder.WriteByte('\n')
			case sectionDown:
				downBuilder.WriteString(line)
				downBuilder.WriteByte('\n')
			}
		}
	}

	if !upFound {
		return Sections{}, fmt.Errorf(
			"%w: missing %q directive",
			ErrInvalidFormat,
			upDirective,
		)
	}

	if !downFound {
		return Sections{}, fmt.Errorf(
			"%w: missing %q directive",
			ErrInvalidFormat,
			downDirective,
		)
	}

	upSQL := strings.TrimSpace(upBuilder.String())
	if upSQL == "" {
		return Sections{}, fmt.Errorf(
			"%w: empty Up section",
			ErrInvalidFormat,
		)
	}

	downSQL := strings.TrimSpace(downBuilder.String())
	if downSQL == "" {
		return Sections{}, fmt.Errorf(
			"%w: empty Down section",
			ErrInvalidFormat,
		)
	}

	return Sections{
		Up:   upSQL,
		Down: downSQL,
	}, nil
}
