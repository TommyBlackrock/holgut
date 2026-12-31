package engine

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestUnacknowledgedCommitDoesNotRecordFailure(t *testing.T) {
	var out bytes.Buffer
	r := &callRecorder{}
	network := errors.New("private network detail")
	tx := &fakeTxStore{recorder: r}
	store := &fakeStore{recorder: r, txStore: tx, commitErr: errors.Join(audit.ErrOutcomeUnknown, network)}
	source := &fakeSource{recorder: r, migrations: []domain.Migration{newMigration("20261231000001", "one", "sum")}}
	e := New(source, store, &fakeLocker{recorder: r, store: store}).WithAudit(audit.Metadata{}, slog.New(slog.NewJSONHandler(&out, nil)))
	report, err := e.Up(t.Context())
	if !errors.Is(err, audit.ErrOutcomeUnknown) || !errors.Is(err, network) || len(report.Applied) != 0 ||
		store.markFailedCalls != 0 || len(store.events) != 1 || store.events[0].Result != audit.Started ||
		len(tx.events) != 1 || tx.events[0].Result != audit.Succeeded || tx.events[0].RunID != report.RunID {
		t.Fatalf("unknown outcome mishandled: %+v, %v, %v", report, err, r.calls)
	}
	if strings.Contains(out.String(), network.Error()) || strings.Contains(out.String(), "succeeded") ||
		!strings.Contains(out.String(), `"result":"unknown"`) {
		t.Fatalf("misleading diagnostic: %s", out.String())
	}
}

func TestFailurePreservesAuditStateAndReleaseErrors(t *testing.T) {
	r := &callRecorder{}
	step, appendErr, mark, unlock := errors.New("step"), errors.New("append"), errors.New("mark"), errors.New("release")
	store := &fakeStore{recorder: r, txStore: &fakeTxStore{recorder: r, execErr: step},
		eventErr: map[string]error{audit.Failed: appendErr}, markFailedErr: mark}
	source := &fakeSource{recorder: r, migrations: []domain.Migration{newMigration("20261231000001", "one", "sum")}}
	e := New(source, store, &fakeLocker{recorder: r, store: store, releaseErr: unlock})
	_, err := e.Up(t.Context())
	for _, want := range []error{step, appendErr, mark, unlock} {
		if !errors.Is(err, want) {
			t.Fatalf("missing %v from %v", want, err)
		}
	}
}
