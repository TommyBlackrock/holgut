package metrics

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRegistryConcurrentSnapshots(t *testing.T) {
	var r Registry
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			r.LockAcquired()
			r.CommittedUp(50 * time.Millisecond)
			r.CommittedDown(2 * time.Hour)
			var out bytes.Buffer
			if err := r.WritePrometheus(&out); err != nil {
				t.Error(err)
			}
			r.LockReleased()
		})
	}
	wg.Wait()
	var out bytes.Buffer
	if err := r.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"holgut_active_advisory_locks 0\n",
		"holgut_migrations_applied_total 20\n",
		"holgut_migrations_rolled_back_total 20\n",
		`holgut_migration_duration_seconds_bucket{direction="up",le="0.01"} 0`,
		`holgut_migration_duration_seconds_bucket{direction="up",le="0.05"} 20`,
		`holgut_migration_duration_seconds_bucket{direction="down",le="3600"} 0`,
		`holgut_migration_duration_seconds_bucket{direction="down",le="+Inf"} 20`,
		`holgut_migration_duration_seconds_count{direction="down"} 20`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestRegistryWriteError(t *testing.T) {
	var r Registry
	want := errors.New("write failed")
	if err := r.WritePrometheus(failingWriter{want}); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}
