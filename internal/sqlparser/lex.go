package sqlparser

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The directive parser and safety checks share the same quoting rules.
type lexicalState struct {
	commentDepth int
	quote        byte
	escape       bool
	dollar       string
}

func (s lexicalState) outside() bool {
	return s.commentDepth == 0 && s.quote == 0 && s.dollar == ""
}

// scan never emits the contents of strings, quoted identifiers or comments.
func (s *lexicalState) scan(line string, emit func(offset int, text string)) bool {
	content := false
	token := func(offset int, text string) {
		if text != ";" {
			content = true
		}
		if emit != nil {
			emit(offset, text)
		}
	}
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
			end := strings.IndexByte(rest, '\r')
			if end < 0 {
				return content
			}
			i += end
		case strings.HasPrefix(rest, "/*"):
			s.commentDepth = 1
			i++
		case strings.HasPrefix(rest, "E'") || strings.HasPrefix(rest, "e'"):
			token(i, "?")
			s.quote, s.escape = '\'', true
			i++
		case line[i] == '\'' || line[i] == '"':
			token(i, "?")
			s.quote, s.escape = line[i], false
		case line[i] == '$':
			token(i, "?")
			if delim := dollarDelimiter(rest); delim != "" {
				s.dollar = delim
				i += len(delim) - 1
			}
		case identifierStart(line[i]):
			// Section execution trims Unicode whitespace, not just ASCII.
			// Keep offsets in the original line when skipping that whitespace.
			if line[i] >= utf8.RuneSelf {
				if r, n := utf8.DecodeRuneInString(rest); unicode.IsSpace(r) {
					i += n - 1
					continue
				}
			}
			// A dollar sign within an unquoted identifier is not a delimiter.
			start := i
			for i+1 < len(line) && (identifierPart(line[i+1]) || line[i+1] == '$') {
				i++
			}
			token(start, strings.ToUpper(strings.TrimSpace(line[start:i+1])))
		case line[i] >= '0' && line[i] <= '9':
			start := i
			for i+1 < len(line) && line[i+1] >= '0' && line[i+1] <= '9' {
				i++
			}
			token(start, "?")
		case !strings.ContainsRune(" \t\r\f\v", rune(line[i])):
			token(i, line[i:i+1])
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

type statementTokens struct {
	tokens      []Token
	atomicDepth int
}

// SQL-language function bodies can use BEGIN ATOMIC instead of dollar quotes.
// CASE expressions have their own END, which must not close the function.
func (s *statementTokens) add(t Token) {
	n := len(s.tokens)
	// Large seed files may contain millions of VALUES. Only the command
	// matters here; the lexer still tracks quotes and statement boundaries.
	if n == 1 && (s.tokens[0].Text == "INSERT" || s.tokens[0].Text == "VALUES") {
		return
	}
	switch {
	case t.Text == "ATOMIC" && n > 0 && s.tokens[n-1].Text == "BEGIN" && s.isRoutine():
		s.atomicDepth++
	case s.atomicDepth > 0 && t.Text == "CASE":
		s.atomicDepth++
	case s.atomicDepth > 0 && t.Text == "END":
		s.atomicDepth--
	}
	s.tokens = append(s.tokens, t)
}

func (s *statementTokens) isRoutine() bool {
	t := s.tokens
	if t[0].Text != "CREATE" {
		return false
	}
	i := 1
	if len(t) > 2 && t[1].Text == "OR" && t[2].Text == "REPLACE" {
		i = 3
	}
	return i < len(t) && (t[i].Text == "FUNCTION" || t[i].Text == "PROCEDURE")
}
