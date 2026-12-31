package engine

import (
	"errors"
	"slices"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestPlanDoesNotExecute(t *testing.T) {
	r := &callRecorder{}
	a := newMigration("20260701120000", "a", "a")
	b := newMigration("20260701120001", "b", "b")
	c := newMigration("20260701120002", "c", "c")
	a.UpBlocked = errors.New("already applied")
	b.DownBlocked = errors.New("not an Up operation")
	src := &fakeSource{recorder: r, migrations: []domain.Migration{c, a, b}}
	store := &fakeStore{recorder: r, history: History{
		Database: "db", Schema: "app", HasHistory: true,
		Records: []domain.VersionRecord{newAppliedRecord(a.Version, a.Name, a.Checksum)},
	}}

	plan, err := New(src, store, nil).Plan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if plan.CurrentVersion != a.Version || plan.TargetVersion != c.Version ||
		!slices.Equal(migrationVersions(plan.Pending), []string{b.Version, c.Version}) {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !slices.Equal(r.calls, []string{"source.all", "store.read_history"}) {
		t.Fatalf("unexpected side effects: %v", r.calls)
	}
}

func TestPlanErrors(t *testing.T) {
	a := newMigration("20260701120000", "a", "a")
	b := newMigration("20260701120001", "b", "b")
	applied := []domain.VersionRecord{newAppliedRecord(b.Version, b.Name, b.Checksum)}
	changed := b
	changed.Checksum = "different"
	blocked := errors.New("blocked")
	unsafe := b
	unsafe.UpBlocked = blocked
	readErr := errors.New("permission denied")
	srcErr := errors.New("bad file")

	for _, tc := range []struct {
		name                  string
		files                 []domain.Migration
		applied               []domain.VersionRecord
		srcErr, readErr, want error
	}{
		{"bad file", nil, nil, srcErr, nil, srcErr},
		{"history unavailable", nil, nil, nil, readErr, readErr},
		{"duplicate", []domain.Migration{a, a}, nil, nil, nil, ErrDuplicateMigrationVersion},
		{"out of order", []domain.Migration{a, b}, applied, nil, nil, ErrOutOfOrderMigration},
		{"changed", []domain.Migration{changed}, applied, nil, nil, ErrChangedMigration},
		{"orphaned", []domain.Migration{a}, applied, nil, nil, ErrOrphanedMigration},
		{"blocked", []domain.Migration{a, unsafe}, nil, nil, nil, blocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &callRecorder{}
			src := &fakeSource{recorder: r, migrations: tc.files, err: tc.srcErr}
			store := &fakeStore{recorder: r, history: History{Records: tc.applied}, appliedErr: tc.readErr}
			plan, err := New(src, store, nil).Plan(t.Context())
			if !errors.Is(err, tc.want) {
				t.Fatalf("Plan() error = %v, want %v", err, tc.want)
			}
			if errors.Is(err, blocked) {
				if !slices.Equal(migrationVersions(plan.Pending), []string{a.Version, b.Version}) {
					t.Fatalf("blocked plan lost pending steps: %+v", plan)
				}
			} else if plan.Pending != nil {
				t.Fatalf("unexpected partial plan: %+v", plan)
			}
			want := []string{"source.all"}
			if tc.srcErr == nil {
				want = append(want, "store.read_history")
			}
			if !slices.Equal(r.calls, want) {
				t.Fatalf("calls = %v, want %v", r.calls, want)
			}
		})
	}
}
