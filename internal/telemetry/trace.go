// Package telemetry defines Holgut's tracing boundary without an SDK dependency.
package telemetry

import (
	"context"
	"log/slog"
)

// Attribute is an allowlisted string field defined by the operation.
type Attribute struct {
	Key, Value string
}

// Tracer starts a span under the caller's context. Finish takes a safe error
// code, or an empty string on success. Implementations must not block on export.
type Tracer interface {
	Start(context.Context, string, ...Attribute) (context.Context, func(code string))
}

func Start(ctx context.Context, tracer Tracer, name string, attrs ...Attribute) (context.Context, func(string)) {
	if tracer == nil {
		return ctx, func(string) {}
	}
	return tracer.Start(ctx, name, attrs...)
}

// TraceIDs carries correlation fields separately from the audit trace_id label.
type TraceIDs struct {
	TraceID, SpanID string
}

type traceIDsKey struct{}

func WithTraceIDs(ctx context.Context, ids TraceIDs) context.Context {
	return context.WithValue(ctx, traceIDsKey{}, ids)
}

func IDs(ctx context.Context) TraceIDs {
	ids, _ := ctx.Value(traceIDsKey{}).(TraceIDs)
	return ids
}

func Logger(ctx context.Context, logger *slog.Logger) *slog.Logger {
	ids := IDs(ctx)
	if logger != nil && ids.TraceID != "" {
		return logger.With("otel_trace_id", ids.TraceID, "otel_span_id", ids.SpanID)
	}
	return logger
}
