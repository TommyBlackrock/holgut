package holgut

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckStatus(t *testing.T) {
	const version = "20261231002000"
	applied := StatusRow{Version: version, Status: StatusApplied}
	earlier := StatusRow{Version: "20261231001000", Status: StatusPending}
	later := StatusRow{Version: "20261231003000", Status: StatusRolledBack}
	down := &AuditEvent{Direction: "down", Result: "failed"}
	start := &AuditEvent{Direction: "up", Result: "started", NoTransaction: true}
	for _, tc := range []struct {
		name string
		rows []StatusRow
		want error
	}{
		{"empty", nil, nil},
		{"pending and rolled back", []StatusRow{earlier, later}, nil},
		{"rollback after applied", []StatusRow{applied, later}, nil},
		{"failed down", []StatusRow{{Status: StatusApplied, LatestEvent: down}}, nil},
		{"transactional start", []StatusRow{{Status: StatusPending, LatestEvent: &AuditEvent{Result: "started"}}}, nil},
		{"interrupted index", []StatusRow{{Status: StatusPending, LatestEvent: start}}, ErrRecoveryRequired},
		{"pending below applied", []StatusRow{earlier, applied}, ErrOutOfOrderMigration},
		{"rolled back below applied", []StatusRow{{Version: "20261231004000", Status: StatusApplied}, later}, ErrOutOfOrderMigration},
		{"unknown", []StatusRow{{Status: "private"}}, ErrInvalidStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckStatus(tc.rows); !errors.Is(err, tc.want) {
				t.Fatalf("CheckStatus: %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCheckStatusReportsAllCauses(t *testing.T) {
	rows := []StatusRow{
		{Version: "20261231001000", Status: StatusFailed, ErrorMessage: "private SQL"},
		{Version: "20261231002000", Status: StatusChanged, Name: "private table"},
		{Version: "20261231003000", Status: StatusOrphaned, LatestEvent: &AuditEvent{NoTransaction: true, Result: "started"}},
	}
	err := CheckStatus(rows)
	for _, want := range []error{ErrFailedMigration, ErrChangedMigration, ErrOrphanedMigration, ErrRecoveryRequired} {
		if !errors.Is(err, want) {
			t.Fatalf("missing %v in %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe status diagnostic: %v", err)
	}
}

func TestCheckStatusBatch(t *testing.T) {
	for _, tc := range []struct {
		state  string
		down   bool
		status Status
		want   error
	}{
		{BatchRunning, false, StatusPending, ErrBatchRunning},
		{BatchPaused, true, StatusApplied, ErrBatchPaused},
		{BatchFailed, true, StatusApplied, ErrBatchFailed},
		{BatchCancelled, false, StatusPending, ErrBatchCancelled},
		{BatchCompleted, true, StatusApplied, ErrBatchUnavailable},
		{BatchCompleted, false, StatusPending, ErrBatchUnavailable},
		{BatchCompleted, false, StatusApplied, nil},
		{BatchCompleted, true, StatusRolledBack, nil},
	} {
		p := &BatchProgress{Direction: "up", State: tc.state}
		if tc.down {
			p.Direction = "down"
		}
		if err := CheckStatus([]StatusRow{{Status: tc.status, Batch: p}}); !errors.Is(err, tc.want) {
			t.Errorf("%s %s %s: %v, want %v", p.Direction, p.State, tc.status, err, tc.want)
		}
	}
}
