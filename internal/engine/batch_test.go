package engine

import (
	"errors"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestBatchAmbiguousCommit(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "rolled back"
		if committed {
			name = "durable"
		}
		t.Run(name, func(t *testing.T) {
			rec := &callRecorder{}
			m := domain.Migration{Version: "20261231120000", Name: "fill", Checksum: "same", Batch: &domain.Batch{Table: "items", Key: "id"}}
			tx := &fakeTxStore{recorder: rec}
			store := &fakeStore{recorder: rec, txStore: tx, checkpoints: make(map[string]domain.Checkpoint)}
			e := New(&fakeSource{recorder: rec, migrations: []domain.Migration{m}}, store, &fakeLocker{recorder: rec, store: store})
			var seen []int64
			tx.batchExec = func(p *domain.Checkpoint) error {
				seen = append(seen, p.Processed)
				p.Processed++
				if len(seen) == 1 {
					store.commitErr = audit.ErrOutcomeUnknown
				} else {
					p.State = domain.BatchCompleted
				}
				return nil
			}
			tx.batchSave = func(p domain.Checkpoint) error {
				if store.commitErr == nil || committed {
					store.checkpoints[p.Version] = p
				}
				return nil
			}
			if _, err := e.Up(t.Context()); !errors.Is(err, audit.ErrOutcomeUnknown) {
				t.Fatal(err)
			}
			if store.markFailedCalls != 0 || len(store.events) != 1 || store.checkpoints[m.Version].State != domain.BatchRunning {
				t.Fatalf("ambiguous result overwritten: %+v", store)
			}
			store.commitErr = nil
			if _, err := e.Up(t.Context()); !errors.Is(err, audit.ErrBatchRunning) {
				t.Fatalf("automatic retry: %v", err)
			}
			if _, err := e.Resume(t.Context(), m.Version); err != nil {
				t.Fatal(err)
			}
			if len(seen) != 2 || seen[0] != 0 || (seen[1] == 1) != committed {
				t.Fatalf("processed before each batch: %v", seen)
			}
		})
	}
}
