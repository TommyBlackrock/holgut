package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/metrics"
)

type runLogRecord struct {
	Event        string `json:"event"`
	Command      string `json:"command"`
	InvocationID string `json:"invocation_id"`
	RunID        string `json:"run_id"`
	Result       string `json:"result"`
	Stage        string `json:"stage"`
	ErrorCode    string `json:"error_code"`
	DurationMS   *int64 `json:"duration_ms"`
	LockWait     *int64 `json:"lock_wait_ms"`
	LockAcquired bool   `json:"lock_acquired"`
	ReleaseError bool   `json:"lock_release_failed"`
	Applied      int    `json:"applied"`
	RolledBack   int    `json:"rolled_back"`
}

func readRunLogs(t *testing.T, out *bytes.Buffer) []runLogRecord {
	t.Helper()
	var records []runLogRecord
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		var record runLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log: %v", err)
		}
		records = append(records, record)
	}
	return records
}

func TestRunLifecycle(t *testing.T) {
	private := errors.New("private_driver_detail")
	for _, tc := range []struct {
		name, result, stage, code              string
		source, lock, prepare, commit, release error
		migrate                                bool
	}{
		{name: "load", result: "failed", stage: "load", code: "MIGRATION_ERROR", source: private},
		{name: "lock timeout", result: "failed", stage: "lock", code: "ADVISORY_LOCK_TIMEOUT",
			lock: errors.Join(ErrAdvisoryLockTimeout, context.DeadlineExceeded, private)},
		{name: "canceled", result: "canceled", stage: "lock", code: "CANCELED", lock: context.Canceled},
		{name: "preflight", result: "failed", stage: "prepare", code: "PREFLIGHT",
			prepare: errors.Join(ErrPreflight, private)},
		{name: "noop", result: "noop", stage: "complete"},
		{name: "applied", result: "succeeded", stage: "complete", migrate: true},
		{name: "commit unknown", result: "unknown", stage: "execute", code: "OUTCOME_UNKNOWN",
			migrate: true, commit: errors.Join(audit.ErrOutcomeUnknown, private)},
		{name: "release", result: "failed", stage: "release", code: "MIGRATION_ERROR", migrate: true, release: private},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			rec := &callRecorder{}
			source := &fakeSource{recorder: rec, err: tc.source}
			if tc.migrate {
				source.migrations = []domain.Migration{newMigration("20261231000001", "one", "sum")}
			}
			store := &fakeStore{recorder: rec, prepareErr: tc.prepare, commitErr: tc.commit, txStore: &fakeTxStore{recorder: rec}}
			locker := &fakeLocker{recorder: rec, store: store, acquireErr: tc.lock, releaseErr: tc.release}
			var registry metrics.Registry
			e := New(source, store, locker).WithAudit(audit.Metadata{}, slog.New(slog.NewJSONHandler(&out, nil))).WithMetrics(&registry)
			report, err := e.Up(t.Context())
			expected := errors.Join(tc.source, tc.lock, tc.prepare, tc.commit, tc.release)
			if (err == nil) != (expected == nil) || strings.Contains(out.String(), private.Error()) {
				t.Fatalf("err=%v, logs=%s", err, out.String())
			}
			for _, cause := range []error{tc.source, tc.lock, tc.prepare, tc.commit, tc.release} {
				if cause != nil && !errors.Is(err, cause) {
					t.Fatalf("lost original cause %v: %v", cause, err)
				}
			}
			records := readRunLogs(t, &out)
			if len(records) < 2 {
				t.Fatalf("missing lifecycle records: %+v", records)
			}
			first, last := records[0], records[len(records)-1]
			if first.Event != "migration_run_started" || last.Event != "migration_run_finished" ||
				first.Command != "up" || last.Command != "up" || report.InvocationID == "" ||
				last.Result != tc.result || last.Stage != tc.stage || last.ErrorCode != tc.code ||
				last.LockAcquired != (tc.source == nil && tc.lock == nil) ||
				(last.LockWait != nil) != (tc.source == nil) || last.ReleaseError != (tc.release != nil) ||
				last.RunID != report.RunID || last.Applied != len(report.Applied) ||
				last.DurationMS == nil || (last.LockWait != nil && *last.LockWait > *last.DurationMS) {
				t.Fatalf("unexpected lifecycle: %+v", records)
			}
			for _, record := range records {
				if record.InvocationID != report.InvocationID {
					t.Fatalf("uncorrelated record: %+v", record)
				}
			}
			if tc.release != nil && last.Applied != 1 {
				t.Fatal("release failure hid a committed migration")
			}
			var exported bytes.Buffer
			if err := registry.WritePrometheus(&exported); err != nil {
				t.Fatal(err)
			}
			want := "holgut_migrations_applied_total 0\n"
			if tc.migrate && tc.commit == nil {
				want = "holgut_migrations_applied_total 1\n"
			}
			if !strings.Contains(exported.String(), want) || !strings.Contains(exported.String(), "holgut_active_advisory_locks 0\n") {
				t.Fatalf("bad counters or leaked gauge: %s", exported.String())
			}
		})
	}
}

func TestRunLifecycleInvalidBatchRequests(t *testing.T) {
	var out bytes.Buffer
	e := New(nil, nil, nil).WithAudit(audit.Metadata{}, slog.New(slog.NewJSONHandler(&out, nil)))
	for command, invoke := range map[string]func(context.Context, string) (Report, error){
		"resume": e.Resume,
		"cancel": e.CancelBatch,
	} {
		out.Reset()
		report, err := invoke(t.Context(), "")
		records := readRunLogs(t, &out)
		if !errors.Is(err, audit.ErrBatchConflict) || report.RunID != "" || report.InvocationID == "" ||
			len(records) != 2 || records[0].Command != command || records[1].Command != command ||
			records[1].InvocationID != report.InvocationID || records[1].Stage != "validate" ||
			records[1].ErrorCode != "BATCH_CONFLICT" || records[1].LockWait != nil {
			t.Fatalf("%s: report=%+v, err=%v, logs=%+v", command, report, err, records)
		}
	}
}

func TestRunLifecycleShowsPartialRedo(t *testing.T) {
	var out bytes.Buffer
	rec := &callRecorder{}
	m := newMigration("20261231000001", "one", "sum")
	stepErr := errors.New("up failed")
	store := &fakeStore{recorder: rec, applied: []domain.VersionRecord{newAppliedRecord(m.Version, m.Name, m.Checksum)},
		txStore: &fakeTxStore{recorder: rec, execErrByVersionDirection: map[string]error{execKey(m.Version, domain.DirectionUp): stepErr}}}
	e := New(&fakeSource{recorder: rec, migrations: []domain.Migration{m}}, store,
		&fakeLocker{recorder: rec, store: store}).WithAudit(audit.Metadata{}, slog.New(slog.NewJSONHandler(&out, nil)))
	report, err := e.Redo(t.Context())
	if !errors.Is(err, stepErr) || len(report.Applied) != 0 || len(report.RolledBack) != 1 {
		t.Fatalf("unexpected redo: %+v, err=%v", report, err)
	}
	records := readRunLogs(t, &out)
	last := records[len(records)-1]
	if last.Event != "migration_run_finished" || last.Command != "redo" || last.Stage != "execute" ||
		last.Result != "failed" || last.Applied != 0 || last.RolledBack != 1 {
		t.Fatalf("missing partial progress: %+v", records)
	}
}

func TestRunLifecycleKeepsAuditIDOnResume(t *testing.T) {
	var out bytes.Buffer
	rec := &callRecorder{}
	m := newMigration("20261231000001", "one", "sum")
	m.ConcurrentIndex = &domain.Index{}
	start := audit.Event{RunID: "old-audit-run", Direction: "up", Command: "up",
		NoTransaction: true, Version: m.Version, Name: m.Name, Checksum: m.Checksum}
	store := &fakeStore{recorder: rec, unfinished: &start, txStore: &fakeTxStore{recorder: rec}}
	e := New(&fakeSource{recorder: rec, migrations: []domain.Migration{m}}, store,
		&fakeLocker{recorder: rec, store: store}).
		WithAudit(audit.Metadata{}, slog.New(slog.NewJSONHandler(&out, nil))).WithResumeRun(start.RunID)
	previousID := start.RunID
	for range 2 {
		out.Reset()
		report, err := e.Up(t.Context())
		if err != nil || report.RunID != start.RunID || report.InvocationID == "" || report.InvocationID == previousID {
			t.Fatalf("resume identifiers: %+v, err=%v", report, err)
		}
		previousID = report.InvocationID
		records := readRunLogs(t, &out)
		if len(records) != 3 || records[1].RunID != start.RunID || records[2].RunID != start.RunID ||
			records[1].InvocationID != report.InvocationID || records[2].InvocationID != report.InvocationID {
			t.Fatalf("resume correlation: %+v", records)
		}
	}
}
