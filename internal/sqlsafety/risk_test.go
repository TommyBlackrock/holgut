package sqlsafety

import (
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

func TestAssessDirectTargets(t *testing.T) {
	for _, tc := range []struct{ sql, schema, table, level, lock, rewrite string }{
		{"CREATE TABLE accounts(id int)", "", "accounts", "low", "ACCESS EXCLUSIVE", "not_expected"},
		{`ALTER TABLE IF EXISTS ONLY app."Order""s" ALTER COLUMN id SET DATA TYPE bigint`, "app", `Order"s`, "high", "ACCESS EXCLUSIVE", "possible"},
		{"ALTER TABLE users ADD COLUMN id bigint DEFAULT random()", "", "users", "high", "ACCESS EXCLUSIVE", "possible"},
		{"ALTER TABLE users ALTER x DROP DEFAULT, ADD y numeric(9,2) DEFAULT random()", "", "users", "high", "ACCESS EXCLUSIVE", "possible"},
		{"ALTER TABLE users ADD y numeric(9,2), ALTER x SET DEFAULT 1", "", "users", "medium", "ACCESS EXCLUSIVE", "unknown"},
		{"ALTER TABLE users DROP COLUMN phone, ALTER id TYPE int", "", "users", "critical", "ACCESS EXCLUSIVE", "possible"},
		{"ALTER TABLE users VALIDATE CONSTRAINT valid", "", "users", "medium", "SHARE UPDATE EXCLUSIVE", "not_expected"},
		{"ALTER TABLE users ALTER id SET NOT NULL", "", "users", "high", "ACCESS EXCLUSIVE", "unknown"},
		{"DROP TABLE IF EXISTS data.foo CASCADE", "data", "foo", "critical", "ACCESS EXCLUSIVE", "not_expected"},
		{"TRUNCATE TABLE ONLY DATA.Foo", "data", "foo", "critical", "ACCESS EXCLUSIVE", "not_expected"},
		{"CREATE UNIQUE INDEX IF NOT EXISTS i ON ONLY public.Foo(id)", "public", "foo", "high", "SHARE", "not_expected"},
		{"CREATE INDEX CONCURRENTLY i ON foo (id)", "", "foo", "medium", "SHARE UPDATE EXCLUSIVE", "not_expected"},
		{"UPDATE foo SET id=1 WHERE id=2", "", "foo", "medium", "ROW EXCLUSIVE", "not_expected"},
		{"DELETE FROM foo WHERE id=42", "", "foo", "medium", "ROW EXCLUSIVE", "not_expected"},
		{"UPDATE foo SET id=(SELECT max(i) FROM t WHERE i<2)", "", "foo", "high", "ROW EXCLUSIVE", "not_expected"},
		{"DELETE FROM foo", "", "foo", "high", "ROW EXCLUSIVE", "not_expected"},
		{"ALTER TABLE 表 DROP COLUMN id", "", "", "critical", "ACCESS EXCLUSIVE", "unknown"},
		{"WITH q AS (DELETE FROM t RETURNING id) SELECT * FROM q", "", "", "high", "unknown", "unknown"},
		{"COMMIT", "", "", "critical", "unknown", "unknown"},
		{`INSERT INTO "A"."B" VALUES ('DROP TABLE test;')`, "A", "B", "medium", "ROW EXCLUSIVE", "not_expected"},
		{"LOCK TABLE foo IN SHARE ROW EXCLUSIVE MODE", "", "foo", "high", "SHARE ROW EXCLUSIVE", "not_expected"},
		{"DO $$ BEGIN EXECUTE 'TRUNCATE users'; END $$", "", "", "unknown", "unknown", "unknown"},
		{"SELECT 'DROP TABLE private;' /* DELETE FROM users */", "", "", "unknown", "unknown", "unknown"},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			var got []domain.OperationRisk
			_, problems := sqlparser.InspectStatements("-- +holgut Up\n"+tc.sql+";\n-- +holgut Down\nSELECT 1;", func(dir domain.Direction, tokens []sqlparser.Token) {
				if dir != domain.DirectionUp {
					return
				}
				var codes []string
				Check(tokens, func(_ sqlparser.Token, code, _ string) { codes = append(codes, code) })
				got = append(got, Assess(tokens, codes)...)
			})
			if len(problems) != 0 || len(got) != 1 {
				t.Fatalf("got %+v, problems %+v", got, problems)
			}
			r := got[0]
			if r.Schema != tc.schema || r.Table != tc.table || r.Level != tc.level || r.Lock != tc.lock || r.Rewrite != tc.rewrite || r.Line != 2 || r.Recommendation == "" {
				t.Errorf("got %+v, want %+v", r, tc)
			}
		})
	}
}

func TestAssessObjectGuards(t *testing.T) {
	const sql = `-- +holgut Up
CREATE TABLE IF NOT EXISTS app.t(id int);
ALTER TABLE t DROP COLUMN IF EXISTS id;
ALTER TABLE IF EXISTS t ADD COLUMN id int;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "T""ix" ON app.t(id);
CREATE INDEX ON app.t(id);
DROP TABLE IF EXISTS app.t, other;
-- +holgut Down
SELECT 1;`
	var got []domain.OperationRisk
	_, problems := sqlparser.InspectStatements(sql, func(dir domain.Direction, tokens []sqlparser.Token) {
		if dir == domain.DirectionUp {
			got = append(got, Assess(tokens, nil)...)
		}
	})
	want := []struct{ guard, index string }{
		{"IF NOT EXISTS", ""}, {"", ""}, {"IF EXISTS", ""},
		{"IF NOT EXISTS", `T"ix`}, {"", ""}, {"IF EXISTS", ""}, {"IF EXISTS", ""},
	}
	if len(problems) != 0 || len(got) != len(want) {
		t.Fatalf("risks: %+v, problems: %+v", got, problems)
	}
	for i, w := range want {
		if got[i].Guard != w.guard || got[i].IndexName != w.index {
			t.Errorf("risk %d: %+v, want %+v", i, got[i], w)
		}
	}
}

func TestAssessDoesNotTreatLiteralAsTable(t *testing.T) {
	_, _ = sqlparser.InspectStatements("-- +holgut Up\nDROP TABLE 'private'; ALTER TABLE; CREATE INDEX;\n-- +holgut Down\nSELECT 1;", func(_ domain.Direction, tokens []sqlparser.Token) {
		for _, r := range Assess(tokens, nil) {
			if r.Table != "" {
				t.Errorf("guessed a target from invalid SQL: %+v", r)
			}
		}
	})
}
