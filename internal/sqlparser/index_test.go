package sqlparser

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestNoTransactionBoundaries(t *testing.T) {
	const prefix = "-- +holgut NoTransaction\n-- +holgut Up\n"
	const down = "\n-- +holgut Down\n"
	for _, sql := range []string{
		"SELECT ';', E'a\\';b'; -- ;",
		"SELECT $tag$; -- +holgut NoTransaction\n;$tag$",
		"CREATE FUNCTION f() RETURNS int LANGUAGE SQL BEGIN ATOMIC SELECT 1; END;",
		"SELECT 1 /* outer ; /* nested ; */ */;",
	} {
		s, err := Parse(prefix + sql + down + "SELECT 1")
		if err != nil || !s.NoTransaction || s.Up != sql {
			t.Errorf("parse %q = %+v %v", sql, s, err)
		}
	}
	normal, err := Parse("/*\n-- +holgut NoTransaction\n*/\n-- +holgut Up\nSELECT 1; SELECT 2;" + down + "SELECT 3")
	if err != nil || normal.NoTransaction {
		t.Fatalf("normal migration: %+v %v", normal, err)
	}
	for _, tc := range []struct {
		input, code string
		line        int
	}{
		{prefix + "SELECT 1;\nSELECT 2" + down + "SELECT 3", "HG_MULTIPLE_STATEMENTS", 4},
		{prefix + "SELECT 1" + down + "SELECT 2; SELECT 3;", "HG_MULTIPLE_STATEMENTS", 5},
		{prefix + "-- +holgut NoTransaction\nSELECT 1" + down + "SELECT 2", "HG_DIRECTIVE_ORDER", 3},
		{"-- +holgut NoTransaction\n" + prefix + "SELECT 1" + down + "SELECT 2", "HG_DUPLICATE_NO_TRANSACTION", 2},
		{prefix + "; /* ; */" + down + "SELECT 2", "HG_EMPTY_UP", 2},
		{"-- +holgut NoTransaction true\n" + prefix + "SELECT 1" + down + "SELECT 2", "HG_NO_TRANSACTION_DIRECTIVE", 1},
	} {
		_, err := Parse(strings.ReplaceAll(tc.input, "\n", "\r\n"))
		var problem Problem
		if !errors.Is(err, ErrInvalidFormat) || !errors.As(err, &problem) || problem.Code != tc.code || problem.Line != tc.line {
			t.Errorf("expected %s on line %d: %v", tc.code, tc.line, err)
		}
	}
}

func TestConcurrentIndexGrammar(t *testing.T) {
	s := Sections{NoTransaction: true, Up: `CREATE /* ; */ UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "i;x"
		ON "My Db"."T""1" USING btree (ID, "Email");`, Down: `DROP INDEX CONCURRENTLY IF EXISTS "My Db"."i;x"`}
	idx, ok := s.ConcurrentIndex()
	if !ok || idx.Name != "i;x" || idx.Schema != "My Db" || idx.Table != `T"1` || !idx.Unique || !idx.IfNotExists ||
		!slices.Equal(idx.Columns, []string{"id", "Email"}) {
		t.Fatalf("index = %+v", idx)
	}
	const up = "CREATE INDEX CONCURRENTLY idx ON users "
	const down = "DROP INDEX CONCURRENTLY idx"
	for _, tc := range [][2]string{
		{up + "(a)", down + " CASCADE"}, {up + "(a)", down + "2"}, {up + "(a)", "DROP INDEX CONCURRENTLY other.idx"},
		{up + "(lower(a))", down}, {up + "(a) WHERE a IS NULL", down}, {up + "(a DESC)", down},
		{up + "USING hash (a)", down}, {up + "('a')", down}, {up + "(" + strings.Repeat("a", 64) + ")", down},
		{"SELECT 1", "SELECT 2"}, {"BEGIN", "COMMIT"}, {up + "()", down},
	} {
		if _, ok := (Sections{NoTransaction: true, Up: tc[0], Down: tc[1]}).ConcurrentIndex(); ok {
			t.Errorf("unsupported definition: %v", tc)
		}
	}
}
