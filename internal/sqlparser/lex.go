package sqlparser

import "strings"

// Only track constructs that can hide a directive on the next line. PostgreSQL
// still parses and executes the complete section.
type lexicalState struct {
	commentDepth int
	quote        byte
	escape       bool
	dollar       string
}

func (s lexicalState) outside() bool {
	return s.commentDepth == 0 && s.quote == 0 && s.dollar == ""
}

// scan reports whether the line contains anything beyond comments, whitespace
// and empty statements. Always scan the entire line to update multiline state.
func (s *lexicalState) scan(line string) bool {
	content := false
	for i := 0; i < len(line); i++ {
		rest := line[i:]
		switch {
		case s.commentDepth > 0:
			if strings.HasPrefix(rest, "/*") {
				s.commentDepth++
				i++
			} else if strings.HasPrefix(rest, "*/") {
				s.commentDepth--
				i++
			}
		case s.dollar != "":
			end := strings.Index(rest, s.dollar)
			if end < 0 {
				return content
			}
			i += end + len(s.dollar) - 1
			s.dollar = ""
		case s.quote != 0:
			if s.escape && line[i] == '\\' {
				i++
			} else if line[i] == s.quote {
				if len(rest) > 1 && rest[1] == s.quote {
					i++ // doubled quote
				} else {
					s.quote = 0
				}
			}
		case strings.HasPrefix(rest, "--"):
			return content
		case strings.HasPrefix(rest, "/*"):
			s.commentDepth = 1
			i++
		case strings.HasPrefix(rest, "E'") || strings.HasPrefix(rest, "e'"):
			content = true
			s.quote, s.escape = '\'', true
			i++
		case line[i] == '\'' || line[i] == '"':
			content = true
			s.quote, s.escape = line[i], false
		case line[i] == '$':
			content = true
			if delim := dollarDelimiter(rest); delim != "" {
				s.dollar = delim
				i += len(delim) - 1
			}
		case identifierStart(line[i]):
			// A dollar sign within an unquoted identifier is not a delimiter.
			content = true
			for i+1 < len(line) && (identifierPart(line[i+1]) || line[i+1] == '$') {
				i++
			}
		case !strings.ContainsRune(" \t\r\f\v;", rune(line[i])):
			content = true
		}
	}
	return content
}

func dollarDelimiter(text string) string {
	for i := 1; i < len(text); i++ {
		if text[i] == '$' {
			return text[:i+1]
		}
		if !identifierPart(text[i]) || (i == 1 && !identifierStart(text[i])) {
			break
		}
	}
	return ""
}

func identifierStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

func identifierPart(b byte) bool {
	return identifierStart(b) || b >= '0' && b <= '9'
}
