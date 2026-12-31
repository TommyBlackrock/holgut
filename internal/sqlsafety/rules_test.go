package sqlsafety

import (
	"slices"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

func checkSQL(t *testing.T, sql string, want ...string) {
	t.Helper()
	input := "-- +holgut Up\n" + sql + "\n-- +holgut Down\nSELECT 1;"
	var got []string
	sections, problems := sqlparser.InspectStatements(input, func(_ domain.Direction, tokens []sqlparser.Token) {
		Check(tokens, func(at sqlparser.Token, code, message string) {
			if at.Line < 2 || at.Column < 1 || message == "" || IsWarning(code) == (code == TransactionControl) {
				t.Fatalf("invalid finding at %+v: %s %q", at, code, message)
			}
			got = append(got, code)
		})
	})
	if len(problems) > 0 || sections.Up != sql || !slices.Equal(got, want) {
		t.Errorf("SQL %q: got %v, want %v; sections %+v, problems %v", sql, got, want, sections, problems)
	}
}

func TestTransactionControl(t *testing.T) {
	for _, sql := range []string{
		"BEGIN WORK", "sTaRt /* comment */\n TRANSACTION", "COMMIT AND CHAIN",
		"End WORK", "ROLLBACK TRANSACTION", "ABORT", "prepare transaction 'id'",
		"COMMIT PREPARED 'id'", "rollback prepared 'id'", "SELECT 1; -- note\rCOMMIT",
		"SELECT $q$; END$q$; /* a /* b */ */ COMMIT; SELECT 1",
		"CREATE OR REPLACE PROCEDURE p() LANGUAGE SQL BEGIN ATOMIC SELECT 1; END; COMMIT",
		"INSERT INTO t VALUES (123456789, 'safe;'), (2, 'data'); COMMIT",
	} {
		checkSQL(t, sql, TransactionControl)
	}
	checkSQL(t, "BEGIN; END; ABORT", TransactionControl, TransactionControl, TransactionControl)
}

func TestNoFalsePositives(t *testing.T) {
	for _, sql := range []string{
		"BEGINNING; ENDING; PREPARE stmt AS SELECT 1",
		"SAVEPOINT sp; ROLLBACK TO SAVEPOINT sp; RELEASE SAVEPOINT sp",
		"ROLLBACK WORK TO sp; ROLLBACK TRANSACTION TO SAVEPOINT sp",
		"SELECT 'don''t;COMMIT;', E'a\\'b;ROLLBACK;', \"DROP TABLE\", \"a\"\";BEGIN;\"",
		"SELECT $body$ DELETE FROM t; ROLLBACK; $body$; -- DROP TABLE t",
		"DO $$ BEGIN PERFORM 1; END; $$;",
		"CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $f$\nBEGIN\nDELETE FROM t;\nEND;\n$f$;",
		"CREATE FUNCTION f() RETURNS int LANGUAGE SQL BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; END;",
		"SELECT 1 /* outer ; BEGIN; /* ; END; */ COMMIT */;",
		"INSERT INTO t VALUES (1) ON CONFLICT DO UPDATE SET a=1",
		"UPDATE t SET a=1 WHERE id=2; DELETE FROM t WHERE EXISTS (SELECT 1)",
		"WITH c AS (SELECT 1) DELETE FROM t USING c WHERE t.id=1",
		"WITH c AS (SELECT 1) SELECT * FROM t FOR UPDATE",
		"CREATE UNIQUE INDEX CONCURRENTLY idx ON t(a)",
		"CREATE TABLE t(a int NOT NULL); LOCK t IN SHARE MODE",
		"ALTER TABLE t DROP CONSTRAINT x, ALTER COLUMN a DROP NOT NULL, ADD CHECK (b IS NOT NULL)",
		"ALTER TABLE t ADD COLUMN b boolean DEFAULT (x IS NOT NULL)",
	} {
		checkSQL(t, sql)
	}
}

func TestWarnings(t *testing.T) {
	checkSQL(t, "dRoP /* why */ TABLE IF EXISTS t; TRUNCATE TABLE t", dropTable, truncate)
	checkSQL(t, "ALTER TABLE IF EXISTS ONLY x.\"t\" DROP COLUMN a, ALTER b TYPE numeric(5,2), ALTER COLUMN c SET NOT NULL",
		dropColumn, alterType, notNull)
	checkSQL(t, "ALTER TABLE t ALTER COLUMN a SET DATA TYPE text, ADD COLUMN x int NOT NULL, DROP b",
		alterType, notNull, dropColumn)
	checkSQL(t, "UPDATE t SET v=(SELECT x FROM s WHERE id=3) RETURNING v", updateAll)
	checkSQL(t, "DELETE FROM t /* WHERE false */ RETURNING 'WHERE'", deleteAll)
	checkSQL(t, "WITH c AS (SELECT x FROM t WHERE x>0) UPDATE t SET a=1", updateAll)
	checkSQL(t, "WITH c AS (DELETE FROM t RETURNING id) SELECT * FROM c WHERE id=1", deleteAll)
	checkSQL(t, "CREATE UNIQUE INDEX idx ON t(a); CREATE INDEX ON t(a)", createIndex, createIndex)
	checkSQL(t, "LOCK TABLE t; LOCK t IN ACCESS EXCLUSIVE MODE", exclusiveLock, exclusiveLock)
}
