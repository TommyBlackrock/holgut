package sqlparser

import "testing"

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
