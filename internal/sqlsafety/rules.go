// Package sqlsafety checks the unquoted tokens of a PostgreSQL migration.
// It does not rewrite SQL or attempt to validate PostgreSQL syntax.
package sqlsafety

import (
	"errors"

	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

// ErrTransactionControl means a statement can interfere with the transaction
// managed by Holgut. Unlike warnings, it cannot be suppressed.
var ErrTransactionControl = errors.New("migration controls its own transaction")

var ErrRequiresNoTransaction = errors.New("concurrent index operation requires NoTransaction")

func ConcurrentIndex(tokens []sqlparser.Token) bool {
	s := statement(tokens)
	return s.starts("CREATE", "INDEX", "CONCURRENTLY") ||
		s.starts("CREATE", "UNIQUE", "INDEX", "CONCURRENTLY") ||
		s.starts("DROP", "INDEX", "CONCURRENTLY")
}

const (
	TransactionControl = "HG010_TRANSACTION_CONTROL"
	dropTable          = "HG001_DROP_TABLE"
	alterType          = "HG002_ALTER_TYPE"
	dropColumn         = "HG003_DROP_COLUMN"
	truncate           = "HG004_TRUNCATE"
	updateAll          = "HG005_UPDATE_WITHOUT_WHERE"
	deleteAll          = "HG006_DELETE_WITHOUT_WHERE"
	createIndex        = "HG007_CREATE_INDEX"
	notNull            = "HG008_NOT_NULL"
	exclusiveLock      = "HG009_EXCLUSIVE_LOCK"
)

var warnings = map[string]string{
	dropTable:     "DROP TABLE removes the table and its data; verify the recovery plan",
	alterType:     "changing a column type may rewrite the table; check casts and lock duration",
	dropColumn:    "dropping a column discards its data; check readers and backups",
	truncate:      "TRUNCATE removes all rows and takes an exclusive lock",
	updateAll:     "UPDATE has no outer WHERE clause; check the target rows",
	deleteAll:     "DELETE has no outer WHERE clause; check the target rows",
	createIndex:   "CREATE INDEX can block writes; consider CREATE INDEX CONCURRENTLY in a separate -- +holgut NoTransaction migration",
	notNull:       "adding NOT NULL may require a table scan; backfill and validate existing rows first",
	exclusiveLock: "ACCESS EXCLUSIVE blocks reads and writes; limit lock duration",
}

// IsWarning reports whether a code can be explicitly acknowledged in config.
func IsWarning(code string) bool {
	_, ok := warnings[code]
	return ok
}

type Report func(at sqlparser.Token, code, message string)

type statement []sqlparser.Token

func (s statement) at(i int) string {
	if i >= len(s) {
		return ""
	}
	return s[i].Text
}

func (s statement) starts(words ...string) bool {
	for i, word := range words {
		if s.at(i) != word {
			return false
		}
	}
	return true
}

// Check is called once per statement, including the final one without a semicolon.
func Check(tokens []sqlparser.Token, report Report) {
	s := statement(tokens)
	if len(s) == 0 {
		return
	}
	if s.controlsTransaction() {
		report(s[0], TransactionControl, s[0].Text+" is not allowed: Holgut manages the transaction")
		return
	}

	switch s[0].Text {
	case "DROP":
		if s.at(1) == "TABLE" {
			report(s[0], dropTable, warnings[dropTable])
		}
	case "TRUNCATE":
		report(s[0], truncate, warnings[truncate])
	case "CREATE":
		i := 1
		if s.at(i) == "UNIQUE" {
			i++
		}
		if s.at(i) == "INDEX" && s.at(i+1) != "CONCURRENTLY" {
			report(s[0], createIndex, warnings[createIndex])
		}
	case "ALTER":
		if s.at(1) == "TABLE" {
			s.checkAlter(report)
		}
	case "LOCK":
		for i, t := range s {
			if t.Text == "IN" {
				if s[i:].starts("IN", "ACCESS", "EXCLUSIVE") {
					report(t, exclusiveLock, warnings[exclusiveLock])
				}
				return
			}
		}
		// LOCK TABLE without a mode defaults to ACCESS EXCLUSIVE.
		report(s[0], exclusiveLock, warnings[exclusiveLock])
	case "WITH", "UPDATE", "DELETE":
		s.checkDML(report)
	}
}

func (s statement) controlsTransaction() bool {
	switch s[0].Text {
	case "BEGIN", "COMMIT", "END", "ABORT":
		return true
	case "START", "PREPARE":
		return s.at(1) == "TRANSACTION"
	case "ROLLBACK":
		i := 1
		if s.at(i) == "WORK" || s.at(i) == "TRANSACTION" {
			i++
		}
		return s.at(i) != "TO"
	}
	return false
}

// Inspect the outer command and any data-modifying CTEs. A WHERE inside
// parentheses cannot restrict the rows of an enclosing UPDATE or DELETE.
func (s statement) checkDML(report Report) {
	if s.at(0) == "WITH" {
		s.checkWith(report)
		return
	}
	for i := 0; i < len(s); i++ {
		switch s[i].Text {
		case "(":
			i = s.groupEnd(i)
		case "WHERE":
			return
		}
	}
	code := updateAll
	if s[0].Text == "DELETE" {
		code = deleteAll
	}
	report(s[0], code, warnings[code])
}

func (s statement) checkWith(report Report) {
	for i := 1; i < len(s); i++ {
		switch s[i].Text {
		case "(":
			end := s.groupEnd(i)
			if s.at(i+1) == "UPDATE" || s.at(i+1) == "DELETE" {
				s[i+1 : end].checkDML(report)
			}
			i = end
		case "SELECT", "INSERT", "MERGE", "VALUES":
			return
		case "UPDATE", "DELETE":
			s[i:].checkDML(report)
			return
		}
	}
}

// groupEnd returns the matching closing parenthesis or len(s) for incomplete SQL.
func (s statement) groupEnd(start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i].Text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(s)
}
