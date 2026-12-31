package engine

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestIndexAttemptOrder(t *testing.T) {
	m := newMigration("20261231001000", "index", "sum")
	m.ConcurrentIndex = &domain.Index{Name: "ix"}
	for _, tc := range []struct {
		name       string
		exec, meta error
		unknown    bool
	}{
		{"success", nil, nil, false},
		{"interrupted", errors.Join(audit.ErrOutcomeUnknown, context.Canceled), nil, true},
		{"catalog rejected", audit.ErrIndexMismatch, nil, false},
		{"metadata failure", nil, errors.New("metadata"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &callRecorder{}
			tx := &fakeTxStore{recorder: r, markAppliedErr: tc.meta}
			store := &fakeStore{recorder: r, txStore: tx, indexErr: tc.exec}
			src := &fakeSource{recorder: r, migrations: []domain.Migration{m}}
			e := New(src, store, &fakeLocker{recorder: r, store: store})
			report, err := e.Up(t.Context())
			if errors.Is(err, audit.ErrOutcomeUnknown) != tc.unknown ||
				tc.exec != nil && !errors.Is(err, tc.exec) || tc.meta != nil && !errors.Is(err, tc.meta) {
				t.Fatalf("error lost: %v", err)
			}
			start := slices.Index(r.calls, "store.event:started")
			exec := slices.Index(r.calls, "index.exec:"+m.Version+":up")
			begin := slices.Index(r.calls, "store.with_tx.begin")
			if start < 0 || exec <= start || slices.Contains(r.calls, "tx.exec:"+m.Version+":up") ||
				tc.exec == nil && begin <= exec || tc.exec != nil && begin >= 0 {
				t.Fatalf("DDL in metadata transaction: %v", r.calls)
			}
			switch {
			case tc.unknown:
				if len(report.Applied) != 0 || store.markFailedCalls != 0 || len(store.events) != 1 {
					t.Fatal(r.calls)
				}
			case tc.exec != nil:
				if store.markFailedCalls != 1 || len(store.events) != 2 || store.events[1].Result != audit.Failed {
					t.Fatal(r.calls)
				}
			default:
				if err != nil || len(report.Applied) != 1 || len(tx.events) != 1 || !tx.events[0].NoTransaction {
					t.Fatal(r.calls)
				}
			}
		})
	}
}

func TestRecoveryDoesNotReplayOrCloseUnverifiedIndex(t *testing.T) {
	m := newMigration("20261231001000", "index", "sum")
	m.ConcurrentIndex = &domain.Index{Name: "ix"}
	for _, tc := range []struct {
		id        string
		check     error
		wantCheck bool
	}{
		{"wrong", nil, false}, {"run", audit.ErrIndexInvalid, true}, {"run", context.DeadlineExceeded, true},
	} {
		r := &callRecorder{}
		open := &audit.Event{Version: m.Version, Name: m.Name, Checksum: m.Checksum, RunID: "run", Direction: "up", NoTransaction: true}
		store := &fakeStore{recorder: r, unfinished: open, checkErr: tc.check}
		src := &fakeSource{recorder: r, migrations: []domain.Migration{m}}
		e := New(src, store, &fakeLocker{recorder: r, store: store}).WithResumeRun(tc.id)
		_, err := e.Up(t.Context())
		if !errors.Is(err, audit.ErrRecoveryRequired) || tc.check != nil && !errors.Is(err, tc.check) ||
			slices.Contains(r.calls, "index.check:"+m.Version+":up") != tc.wantCheck ||
			slices.Contains(r.calls, "index.exec:"+m.Version+":up") || store.markFailedCalls != 0 || len(store.events) != 0 {
			t.Fatalf("unverified resume: %v, %v", r.calls, err)
		}
	}
}
