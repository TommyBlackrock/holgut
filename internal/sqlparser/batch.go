package sqlparser

import (
	"regexp"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// A closed grammar, not a SQL rewriter. The sole parameter is the exact set
// of locked keys. In particular an extra OR, subquery or key update cannot
// broaden the batch. The lexer separately enforces one statement per section.
const batchIdent = `[a-z_][a-z0-9_]{0,62}`

var (
	batchName    = regexp.MustCompile("^" + batchIdent + "$")
	batchVersion = regexp.MustCompile("^[0-9]{14}$")
	batchUpdate  = regexp.MustCompile(`(?i)^UPDATE\s+(` + batchIdent + `)\s+SET\s+(` + batchIdent + `)\s*=\s*` +
		`(?:` + batchIdent + `(?:\s*[+-]\s*[0-9]+)?|(?:lower|upper|btrim)\(\s*` + batchIdent + `\s*\)|-?[0-9]+)` +
		`\s+WHERE\s+(` + batchIdent + `)\s*=\s*ANY\s*\(\s*\$1\s*::\s*bigint\[\]\s*\)\s*;?$`)
)

func validBatchUpdate(sql string, b *domain.Batch) bool {
	for _, r := range sql {
		if r > 127 {
			return false
		}
	}
	m := batchUpdate.FindStringSubmatch(sql)
	return m != nil && strings.ToLower(m[1]) == b.Table && strings.ToLower(m[2]) != b.Key &&
		strings.ToLower(m[3]) == b.Key
}
