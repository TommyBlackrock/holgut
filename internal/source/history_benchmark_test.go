package source

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/sqlparser"
)

func BenchmarkSQLHistory(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		b.Run(fmt.Sprintf("files=%d", n), func(b *testing.B) {
			src := historySource(b, n)
			b.Run("All", func(b *testing.B) {
				ctx := b.Context()
				b.ReportAllocs()
				for b.Loop() {
					files, err := src.All(ctx)
					if err != nil || len(files) != n {
						b.Fatalf("All: got %d files, want %d, err=%v", len(files), n, err)
					}
				}
			})
			b.Run("Validate", func(b *testing.B) {
				ctx := b.Context()
				b.ReportAllocs()
				for b.Loop() {
					report, err := src.Validate(ctx)
					if err != nil || report.Files != n || len(report.Findings) != 0 {
						b.Fatalf("Validate: files=%d findings=%d err=%v", report.Files, len(report.Findings), err)
					}
				}
			})
		})
	}
}

// Both operations read the same directory. Generating it is not timed.
func historySource(t testing.TB, n int) *SQLSource {
	t.Helper()
	dir := t.TempDir()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range n {
		version := start.Add(time.Duration(i) * time.Second).Format("20060102150405")
		body := fmt.Sprintf("-- +holgut Up\nINSERT INTO items (id) VALUES (%d);\n-- +holgut Down\nDELETE FROM items WHERE id = %d;\n", i, i)
		writeFile(t, dir, version+"_add_item.sql", body)
	}
	return NewSQL(dir, false)
}

func TestSQLHistoryInvalidFiles(t *testing.T) {
	const n = 100
	src := historySource(t, n)
	ctx := t.Context()
	files, err := src.All(ctx)
	if err != nil || len(files) != n || files[0].Version != "20260101000000" ||
		files[n-1].Version != "20260101000139" || files[0].Checksum == files[n-1].Checksum {
		t.Fatalf("initial history: files=%d err=%v", len(files), err)
	}
	// All fails fast. Validate must still inspect the rest of the directory.
	for _, i := range []int{n / 2, n - 1} {
		writeFile(t, src.dir, files[i].Version+"_add_item.sql", "-- +holgut Up\nSELECT 1;\n")
	}
	if partial, err := src.All(ctx); !errors.Is(err, sqlparser.ErrInvalidFormat) || partial != nil {
		t.Fatalf("All: files=%d err=%v", len(partial), err)
	}
	report, err := src.Validate(ctx)
	if err != nil || report.Files != n || report.Errors != 2 || len(report.Findings) != 2 {
		t.Fatalf("Validate: %+v, %v", report, err)
	}
	for _, f := range report.Findings {
		if f.Code != "HG_MISSING_DOWN" || !errors.Is(f, sqlparser.ErrInvalidFormat) {
			t.Errorf("unexpected finding: %v", f)
		}
	}
}
