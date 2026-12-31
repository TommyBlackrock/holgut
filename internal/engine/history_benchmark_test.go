package engine

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func BenchmarkPlanHistory(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		for _, percent := range []int{0, 90, 100} {
			b.Run(fmt.Sprintf("versions=%d/applied_pct=%d", n, percent), func(b *testing.B) {
				applied := n * percent / 100
				src, store := planHistory(n, applied)
				e := New(src, store, nil)
				ctx := b.Context()
				b.ReportAllocs()
				for b.Loop() {
					// Keep the test recorder bounded across iterations.
					src.recorder.calls = src.recorder.calls[:0]
					plan, err := e.Plan(ctx)
					if err != nil || len(plan.Pending) != n-applied {
						b.Fatalf("Plan: got %d pending, want %d, err=%v", len(plan.Pending), n-applied, err)
					}
				}
			})
		}
	}
}

func planHistory(n, applied int) (*fakeSource, *fakeStore) {
	r := &callRecorder{calls: make([]string, 0, 2)}
	files := make([]domain.Migration, n)
	records := make([]domain.VersionRecord, applied)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range files {
		version := start.Add(time.Duration(i) * time.Second).Format("20060102150405")
		checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(version)))
		files[i] = newMigration(version, "add_item", checksum)
		if i < applied {
			// A database read does not share string storage with the source.
			records[i] = newAppliedRecord(strings.Clone(version), files[i].Name, strings.Clone(checksum))
		}
	}
	src := &fakeSource{recorder: r, migrations: files}
	store := &fakeStore{recorder: r, history: History{HasHistory: applied > 0, Applied: records}}
	return src, store
}

func TestPlanHistoryReadsOnce(t *testing.T) {
	const n, applied = 1000, 900
	src, store := planHistory(n, applied)
	e := New(src, store, nil)
	wantCalls := []string{"source.all", "store.read_history"}
	plan, err := e.Plan(t.Context())
	if err != nil || plan.CurrentVersion != src.migrations[applied-1].Version ||
		plan.TargetVersion != src.migrations[n-1].Version ||
		!slices.Equal(migrationVersions(plan.Pending), migrationVersions(src.migrations[applied:])) {
		t.Fatalf("Plan: current=%q target=%q pending=%d err=%v", plan.CurrentVersion, plan.TargetVersion, len(plan.Pending), err)
	}
	if !slices.Equal(src.recorder.calls, wantCalls) {
		t.Fatalf("unexpected reads: %v", src.recorder.calls)
	}

	// A subsequent call must still check the last applied checksum.
	src.recorder.calls = nil
	store.history.Applied[applied-1].Checksum = "changed"
	plan, err = e.Plan(t.Context())
	if !errors.Is(err, ErrChangedMigration) || plan.Pending != nil || !slices.Equal(src.recorder.calls, wantCalls) {
		t.Fatalf("changed history: calls=%v pending=%d err=%v", src.recorder.calls, len(plan.Pending), err)
	}
}
