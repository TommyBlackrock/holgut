package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestPostgresOpenTelemetrySpans(t *testing.T) {
	ctx, db, _ := isolatedPostgres(t)
	rec := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	var logs bytes.Buffer
	tracer := provider.Tracer("test")
	ctx, parent := tracer.Start(ctx, "deployment")
	defer parent.End()
	migrations := goSmokeMigrations()
	up := migrations[0].Up
	var callbackSpan trace.SpanContext
	migrations[0].Up = func(ctx context.Context, tx *sql.Tx) error {
		callbackSpan = trace.SpanContextFromContext(ctx)
		return up(ctx, tx)
	}
	m, err := holgut.NewWithGoMigrations(db, holgut.Options{
		Tracer: tracer, TraceID: "release-label", Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	for _, inspect := range []func() error{
		func() error { _, err := m.Plan(ctx); return err },
		func() error { _, err := m.Preflight(ctx); return err },
		func() error { _, err := m.Status(ctx); return err },
		func() error { _, err := m.DBVersion(ctx); return err },
	} {
		if err := inspect(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	spans := make(map[string]sdktrace.ReadOnlySpan)
	for _, span := range rec.Ended() {
		spans[span.Name()] = span
	}
	for _, name := range []string{"holgut.plan", "holgut.preflight", "holgut.status", "holgut.dbversion", "holgut.up"} {
		if s := spans[name]; s == nil || s.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Fatalf("wrong parent for %s", name)
		}
	}
	run := spans["holgut.up"].SpanContext()
	for _, name := range []string{"holgut.advisory_lock.acquire", "holgut.migration"} {
		if s := spans[name]; s == nil || s.Parent().SpanID() != run.SpanID() ||
			s.SpanContext().TraceID() != run.TraceID() || s.EndTime().Before(s.StartTime()) {
			t.Fatalf("wrong child span %s", name)
		}
	}
	if !callbackSpan.Equal(spans["holgut.migration"].SpanContext()) ||
		!strings.Contains(logs.String(), `"otel_trace_id":"`+run.TraceID().String()+`"`) ||
		!strings.Contains(logs.String(), `"otel_span_id":"`+callbackSpan.SpanID().String()+`"`) ||
		!strings.Contains(logs.String(), `"trace_id":"release-label"`) {
		t.Fatal("callback context or trace log correlation was lost")
	}
}
