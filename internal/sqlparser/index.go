package sqlparser

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// Keep the accepted grammar narrow enough to verify against pg_get_indexdef.
// Only this pass retains identifier spelling. Literal placeholders cannot match.
var identifier = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_$]*|"(?:[^"]|"")+")$`)

type indexTokens []string

func indexWords(sql string) indexTokens {
	var state lexicalState
	var words indexTokens
	for line := range strings.SplitSeq(sql, "\n") {
		state.scan(line, func(offset int, text string) {
			switch {
			case text == ";":
				return
			case line[offset] == '"':
				// The lexer masks quoted identifiers. Recover a single-line
				// name including doubled quotes; reject multiline names.
				for i := offset + 1; i < len(line); i++ {
					if line[i] != '"' {
						continue
					}
					if i+1 < len(line) && line[i+1] == '"' {
						i++
						continue
					}
					text = line[offset : i+1]
					break
				}
			case line[offset] >= utf8.RuneSelf:
				text = "?"
			}
			words = append(words, text)
		})
	}
	return words
}

func (w *indexTokens) take(word string) bool {
	if len(*w) == 0 || (*w)[0] != word {
		return false
	}
	*w = (*w)[1:]
	return true
}

func (w *indexTokens) name() string {
	if len(*w) == 0 || !identifier.MatchString((*w)[0]) {
		return ""
	}
	name := (*w)[0]
	*w = (*w)[1:]
	if name[0] == '"' {
		name = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	} else {
		name = strings.ToLower(name)
	}
	if len(name) > 63 || !utf8.ValidString(name) {
		return ""
	}
	return name
}

func (w *indexTokens) qualified() (schema, name string) {
	name = w.name()
	if name != "" && w.take(".") {
		schema, name = name, w.name()
	}
	return schema, name
}

// ConcurrentIndex is only called after Inspect has enforced one statement
// per section. Never derive executable SQL from these tokens.
func (s Sections) ConcurrentIndex() (*domain.Index, bool) {
	up := indexWords(s.Up)
	if !up.take("CREATE") {
		return nil, false
	}
	idx := &domain.Index{Unique: up.take("UNIQUE")}
	if !up.take("INDEX") || !up.take("CONCURRENTLY") {
		return nil, false
	}
	if up.take("IF") {
		if !up.take("NOT") || !up.take("EXISTS") {
			return nil, false
		}
		idx.IfNotExists = true
	}
	idx.Name = up.name()
	if idx.Name == "" || !up.take("ON") {
		return nil, false
	}
	idx.Schema, idx.Table = up.qualified()
	if idx.Table == "" || up.take("USING") && !up.take("BTREE") || !up.take("(") {
		return nil, false
	}
	for {
		col := up.name()
		if col == "" {
			return nil, false
		}
		idx.Columns = append(idx.Columns, col)
		if !up.take(",") {
			break
		}
	}
	if !up.take(")") || len(up) != 0 {
		return nil, false
	}
	down := indexWords(s.Down)
	if !down.take("DROP") || !down.take("INDEX") || !down.take("CONCURRENTLY") {
		return nil, false
	}
	if down.take("IF") && !down.take("EXISTS") {
		return nil, false
	}
	schema, name := down.qualified()
	if schema != idx.Schema || name != idx.Name || len(down) != 0 {
		return nil, false
	}
	return idx, true
}
