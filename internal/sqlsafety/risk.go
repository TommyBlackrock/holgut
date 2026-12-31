package sqlsafety

import (
	"strings"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

const accessExclusive = "ACCESS EXCLUSIVE"

// Assess uses the same masked tokens and warning codes as Check. Recognize
// direct targets only; do not guess names from expressions or routine bodies.
func Assess(tokens []sqlparser.Token, codes []string) []domain.OperationRisk {
	s := statement(tokens)
	if len(s) == 0 {
		return nil
	}
	r := domain.OperationRisk{
		Line: s[0].Line, Operation: "unclassified", Level: "unknown", Lock: "unknown", Rewrite: "unknown",
		Statistics: "not_applicable", Recommendation: "Review this statement manually; its effects were not classified.",
	}
	i := 1
	multiple := false
	switch {
	case s.starts("ALTER", "TABLE"):
		i = 2
		r.Operation, r.Lock, r.Level = "ALTER TABLE", accessExclusive, "medium"
		r.Recommendation = "Check the ALTER subcommand and set a short lock timeout."
	case s.starts("DROP", "TABLE"):
		i, multiple = 2, true
		r.Operation, r.Lock, r.Level, r.Rewrite = "DROP TABLE", accessExclusive, "critical", "not_expected"
		r.Recommendation = warnings[dropTable]
	case s.starts("TRUNCATE"):
		if s.at(i) == "TABLE" {
			i++
		}
		multiple = true
		r.Operation, r.Lock, r.Level, r.Rewrite = "TRUNCATE", accessExclusive, "critical", "not_expected"
		r.Recommendation = "Verify the recovery plan and schedule an exclusive maintenance window."
	case s.starts("CREATE", "INDEX") || s.starts("CREATE", "UNIQUE", "INDEX"):
		if s.at(i) == "UNIQUE" {
			i++
		}
		i++
		r.Operation, r.Lock, r.Level, r.Rewrite = "CREATE INDEX", "SHARE", "high", "not_expected"
		r.Recommendation = warnings[createIndex]
		if s.at(i) == "CONCURRENTLY" {
			i++
			r.Operation, r.Lock, r.Level = "CREATE INDEX CONCURRENTLY", "SHARE UPDATE EXCLUSIVE", "medium"
			r.Recommendation = "Monitor build progress and check index validity after interruption."
		}
		if s[i:].starts("IF", "NOT", "EXISTS") {
			r.Guard = "IF NOT EXISTS"
			i += 3
		}
		if s.at(i) != "ON" {
			if i < len(s) {
				r.IndexName = s[i].Identifier()
			}
			i++
		}
		if s.at(i) != "ON" {
			return []domain.OperationRisk{r}
		}
		i++
	case s.starts("CREATE", "TABLE"):
		i = 2
		if s[i:].starts("IF", "NOT", "EXISTS") {
			r.Guard = "IF NOT EXISTS"
			i += 3
		}
		r.Operation, r.Lock, r.Level, r.Rewrite = "CREATE TABLE", accessExclusive, "low", "not_expected"
		r.Recommendation = "Check references and dependent objects; the lock estimate is for the new table."
		for _, tok := range s[i:] {
			if tok.Text == "AS" || tok.Text == "REFERENCES" || tok.Text == "PARTITION" || tok.Text == "INHERITS" {
				r.Level = "medium"
				break
			}
		}
	case s.starts("UPDATE"), s.starts("DELETE", "FROM"), s.starts("INSERT", "INTO"):
		r.Operation, r.Lock, r.Level, r.Rewrite = s[0].Text, "ROW EXCLUSIVE", "medium", "not_expected"
		if r.Operation != "UPDATE" {
			i++
		}
		r.Recommendation = "Estimate affected rows and use bounded batches for large writes."
	case s.starts("LOCK"):
		if s.at(i) == "TABLE" {
			i++
		}
		multiple = true
		r.Operation, r.Lock, r.Level, r.Rewrite = "LOCK TABLE", accessExclusive, "high", "not_expected"
		r.Recommendation = "Keep the lock window short and configure lock_timeout."
		for pos, tok := range s {
			if tok.Text == "IN" {
				r.Lock = lockMode(s[pos+1:])
				break
			}
		}
	default:
		// A data-modifying CTE may have a known hazard but no single target.
		applyHazards(&r, codes)
		return []domain.OperationRisk{r}
	}
	if s[i:].starts("IF", "EXISTS") {
		r.Guard = "IF EXISTS"
		i += 2
	}
	var risks []domain.OperationRisk
	for {
		if s.at(i) == "ONLY" {
			i++
		}
		ref, next := s.tableRef(i)
		r.TableRef = ref
		if r.Operation == "ALTER TABLE" {
			alterRisk(&r, s[next:])
		}
		applyHazards(&r, codes)
		if ref.Table == "" {
			r.Statistics = "unresolved"
			if r.Level == "low" || r.Level == "medium" {
				r.Level = "unknown"
			}
			return append(risks, r)
		}
		risks = append(risks, r)
		if !multiple || s.at(next) != "," {
			return risks
		}
		i = next + 1
	}
}

func applyHazards(r *domain.OperationRisk, codes []string) {
	for _, code := range codes {
		switch code {
		case dropColumn, TransactionControl:
			r.Level, r.Recommendation = "critical", warnings[code]
			if code == TransactionControl {
				r.Recommendation = "Remove explicit transaction control; Holgut manages the transaction."
			}
		case alterType:
			r.Rewrite = "possible"
			if r.Level != "critical" {
				r.Level, r.Recommendation = "high", warnings[code]
			}
		case notNull, updateAll, deleteAll:
			if r.Level != "critical" && r.Level != "high" {
				r.Level, r.Recommendation = "high", warnings[code]
			}
		}
	}
}

func (s statement) tableRef(i int) (domain.TableRef, int) {
	var ref domain.TableRef
	if i >= len(s) {
		return ref, i
	}
	ref.Table = s[i].Identifier()
	i++
	if ref.Table != "" && s.at(i) == "." && i+1 < len(s) {
		ref.Schema, ref.Table = ref.Table, s[i+1].Identifier()
		i += 2
	}
	if s.at(i) == "." || s.at(i) == "&" {
		return domain.TableRef{}, i
	}
	if s.at(i) == "*" {
		i++
	}
	return ref, i
}

func lockMode(s statement) string {
	for _, mode := range []string{"ACCESS SHARE", "ROW SHARE", "ROW EXCLUSIVE", "SHARE UPDATE EXCLUSIVE", "SHARE", "SHARE ROW EXCLUSIVE", "EXCLUSIVE", "ACCESS EXCLUSIVE"} {
		if s.starts(strings.Fields(mode + " MODE")...) {
			return mode
		}
	}
	return "unknown"
}

func alterRisk(r *domain.OperationRisk, actions statement) {
	if actions.starts("VALIDATE", "CONSTRAINT") && len(actions) == 3 {
		r.Lock, r.Rewrite = "SHARE UPDATE EXCLUSIVE", "not_expected"
		r.Recommendation = "Allow time for validation to scan existing rows."
		return
	}
	// DEFAULT expressions and stored generated columns may require a rewrite.
	// Do not attempt to infer the volatility of a user-defined function.
	actions.eachAction(func(action statement) {
		if !action.starts("ADD") {
			return
		}
		for _, tok := range action {
			switch tok.Text {
			case "DEFAULT", "GENERATED", "SERIAL", "BIGSERIAL", "SMALLSERIAL":
				r.Rewrite, r.Level = "possible", "high"
				r.Recommendation = "Check default volatility and generated values; consider a staged backfill."
				return
			}
		}
	})
}
