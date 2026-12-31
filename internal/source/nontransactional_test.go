package source

import (
	"errors"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/sqlparser"
	"github.com/TommyBlackrock/holgut/internal/sqlsafety"
)

func TestSQLSourceNoTransaction(t *testing.T) {
	const file = "20261231070000_test.sql"
	const prefix = "-- +holgut NoTransaction\n"
	const pair = "-- +holgut Up\nCREATE INDEX CONCURRENTLY idx ON users(id);\n-- +holgut Down\nDROP INDEX CONCURRENTLY idx;"
	dir := t.TempDir()
	source := NewSQL(dir, false)
	writeFile(t, dir, file, pair)
	rows, err := source.All(t.Context())
	if err != nil || len(rows) != 1 || !errors.Is(rows[0].UpBlocked, sqlsafety.ErrRequiresNoTransaction) ||
		!errors.Is(rows[0].DownBlocked, sqlsafety.ErrRequiresNoTransaction) {
		t.Fatalf("missing directive: %+v, %v", rows, err)
	}
	sum := rows[0].Checksum
	writeFile(t, dir, file, prefix+pair)
	rows, err = source.All(t.Context())
	if err != nil || len(rows) != 1 || rows[0].ConcurrentIndex == nil || rows[0].ConcurrentIndex.Name != "idx" ||
		rows[0].Checksum == sum || rows[0].UpBlocked != nil || rows[0].DownBlocked != nil {
		t.Fatalf("NoTransaction: %+v, %v", rows, err)
	}
	for _, body := range []string{prefix + pair + " SELECT 1", prefix + "-- +holgut Up\nSELECT 1\n-- +holgut Down\nSELECT 2"} {
		writeFile(t, dir, file, body)
		report, err := source.Validate(t.Context())
		if err != nil || report.Errors == 0 {
			t.Fatalf("validate: %+v %v", report, err)
		}
		if _, err := source.All(t.Context()); !errors.Is(err, sqlparser.ErrInvalidFormat) {
			t.Fatalf("execution allowed: %v", err)
		}
	}
}
