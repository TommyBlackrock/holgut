package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

type recordedSpan struct {
	name, id, parent, code string
	attrs                  map[string]string
	finished               bool
}

type recordingTracer struct{ spans []*recordedSpan }

func (r *recordingTracer) Start(ctx context.Context, name string, attrs ...telemetry.Attribute) (context.Context, func(string)) {
	span := &recordedSpan{name: name, id: strconv.Itoa(len(r.spans) + 1), parent: telemetry.IDs(ctx).SpanID, attrs: make(map[string]string)}
	for _, a := range attrs {
		span.attrs[a.Key] = a.Value
	}
	r.spans = append(r.spans, span)
	return telemetry.WithTraceIDs(ctx, telemetry.TraceIDs{TraceID: "test-trace", SpanID: span.id}), func(code string) {
		span.code, span.finished = code, true
	}
}

func TestRunTraceHierarchyAndSafeErrors(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(strconv.FormatBool(timeout), func(t *testing.T) {
			var out bytes.Buffer
			rec := &callRecorder{}
			dbErr := errors.New("postgres://secret SELECT private")
			src := &fakeSource{recorder: rec, migrations: []domain.Migration{newMigration("20261231000001", "private_name", "private_sum")}}
			store := &fakeStore{recorder: rec, txStore: &fakeTxStore{recorder: rec, execErr: dbErr}}
			lock := &fakeLocker{recorder: rec, store: store}
			if timeout {
				lock.acquireErr = errors.Join(ErrAdvisoryLockTimeout, context.DeadlineExceeded, dbErr)
			}
			var traces recordingTracer
			e := New(src, store, lock).WithAudit(audit.Metadata{TraceID: "manual-label"},
				slog.New(slog.NewJSONHandler(&out, nil))).WithTracer(&traces)
			report, err := e.Up(telemetry.WithTraceIDs(t.Context(), telemetry.TraceIDs{SpanID: "caller"}))
			if !errors.Is(err, dbErr) {
				t.Fatalf("expected original error, got %v", err)
			}
			count, code := 3, "MIGRATION_ERROR"
			if timeout {
				count, code = 2, "ADVISORY_LOCK_TIMEOUT"
			}
			if len(traces.spans) != count {
				t.Fatalf("got %d spans, want %d", len(traces.spans), count)
			}
			run, wait := traces.spans[0], traces.spans[1]
			if run.name != "holgut.up" || run.parent != "caller" || run.code != code || !run.finished ||
				run.attrs["holgut.invocation_id"] != report.InvocationID ||
				wait.name != "holgut.advisory_lock.acquire" || wait.parent != run.id || !wait.finished {
				t.Fatalf("run=%+v wait=%+v", run, wait)
			}
			if timeout {
				if wait.code != code {
					t.Fatalf("lock span: %+v", wait)
				}
				return
			}
			step := traces.spans[2]
			if step.name != "holgut.migration" || step.parent != run.id || !step.finished || step.code != code ||
				step.attrs["migration.version"] != src.migrations[0].Version || step.attrs["migration.direction"] != "up" ||
				len(step.attrs) != 3 || wait.code != "" {
				t.Fatalf("step=%+v wait=%+v", step, wait)
			}
			d := json.NewDecoder(&out)
			for i, spanID := range []string{run.id, step.id, step.id, run.id} {
				row := make(map[string]any)
				if err := d.Decode(&row); err != nil {
					t.Fatal(err)
				}
				if row["otel_trace_id"] != "test-trace" || row["otel_span_id"] != spanID ||
					i < 3 && row["trace_id"] != "manual-label" {
					t.Fatalf("log %d: %v", i, row)
				}
			}
		})
	}
}
