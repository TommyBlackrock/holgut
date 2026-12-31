package sqlparser

import (
	"errors"
	"testing"
)

func TestParse(t *testing.T) {
	input := `-- +holgut Up
CREATE TABLE users (id bigint PRIMARY KEY);

-- +holgut Down
DROP TABLE users;`

	got, err := Parse(input)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	wantUp := "CREATE TABLE users (id bigint PRIMARY KEY);"
	if got.Up != wantUp {
		t.Errorf("Up = %q, want %q", got.Up, wantUp)
	}

	wantDown := "DROP TABLE users;"
	if got.Down != wantDown {
		t.Errorf("Down = %q, want %q", got.Down, wantDown)
	}
}

func TestParseNormalizesCRLF(t *testing.T) {
	input := "-- +holgut Up\r\nSELECT 1;\r\n\r\n-- +holgut Down\r\nSELECT 2;\r\n"

	got, err := Parse(input)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if got.Up != "SELECT 1;" {
		t.Errorf("Up = %q, want %q", got.Up, "SELECT 1;")
	}

	if got.Down != "SELECT 2;" {
		t.Errorf("Down = %q, want %q", got.Down, "SELECT 2;")
	}
}

func TestParseIgnoresDirectiveExamples(t *testing.T) {
	for _, sql := range []string{
		"/* example /* nested */\n-- +holgut Down\n*/ SELECT 1;",
		"SELECT $body$\n-- +holgut Down\n$body$;",
		"SELECT $$\n-- +holgut Down\n$$;",
		"SELECT 'it''s\n-- +holgut Down\ntext';",
		"SELECT E'it\\'s\n-- +holgut Down\ntext';",
		"SELECT \"a\n-- +holgut Down\nb\";",
	} {
		got, err := Parse("-- +holgut Up\n" + sql + "\n-- +holgut Down\nSELECT 2;")
		if err != nil || got.Up != sql || got.Down != "SELECT 2;" {
			t.Errorf("Parse(%q) = %+v, %v", sql, got, err)
		}
	}
}

func TestInspectUnterminatedConstructs(t *testing.T) {
	for _, sql := range []string{"/* unfinished", "SELECT 'unfinished", "SELECT $tag$unfinished", "SELECT \"unfinished"} {
		_, problems := Inspect("-- +holgut Up\nSELECT 1;\n-- +holgut Down\n" + sql)
		if len(problems) == 0 || problems[len(problems)-1].Code != "HG_UNTERMINATED" {
			t.Errorf("Inspect(%q) = %v, want unterminated quote or comment", sql, problems)
		}
	}
}

func TestParseCommentsBeforeUp(t *testing.T) {
	const sql = "/* examples:\n-- +holgut Down\n*/\n-- notes\n-- +holgut Up\nSELECT a$tag$;\n-- +holgut Down\nSELECT 2;"
	got, err := Parse(sql)
	if err != nil || got.Up != "SELECT a$tag$;" || got.Down != "SELECT 2;" {
		t.Fatalf("Parse() = %+v, %v", got, err)
	}
}

func TestParseInvalidFormat(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "only comments in up",
			input: "-- +holgut Up\n-- TODO\n/* outer /* nested */ */\n-- +holgut Down\nSELECT 1;",
		},
		{
			name:  "empty statements in down",
			input: "-- +holgut Up\nSELECT 1;\n-- +holgut Down\n; /* TODO */ ;",
		},
		{
			name:  "missing up directive",
			input: "SELECT 1;",
		},
		{
			name: "missing down directive",
			input: `-- +holgut Up
SELECT 1;`,
		},
		{
			name: "down before up",
			input: `-- +holgut Down
SELECT 1;`,
		},
		{
			name: "duplicate up directive",
			input: `-- +holgut Up
SELECT 1;
-- +holgut Up
SELECT 2;
-- +holgut Down
SELECT 3;`,
		},
		{
			name: "duplicate down directive",
			input: `-- +holgut Up
SELECT 1;
-- +holgut Down
SELECT 2;
-- +holgut Down
SELECT 3;`,
		},
		{
			name: "empty up section",
			input: `-- +holgut Up

-- +holgut Down
SELECT 1;`,
		},
		{
			name: "empty down section",
			input: `-- +holgut Up
SELECT 1;
-- +holgut Down`,
		},
		{
			name: "content before up directive",
			input: `SELECT 1;
-- +holgut Up
SELECT 2;
-- +holgut Down
SELECT 3;`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.input)
			if !errors.Is(err, ErrInvalidFormat) {
				t.Fatalf("Parse() error = %v, want ErrInvalidFormat", err)
			}
		})
	}
}
