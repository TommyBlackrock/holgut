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

func TestParseInvalidFormat(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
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
