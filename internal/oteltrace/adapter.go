// Package oteltrace adapts OpenTelemetry to Holgut's internal tracer.
package oteltrace

import (
	"context"

	"github.com/TommyBlackrock/holgut/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type Adapter struct{ Tracer trace.Tracer }

func (a Adapter) Start(ctx context.Context, name string, fields ...telemetry.Attribute) (context.Context, func(string)) {
	attrs := make([]attribute.KeyValue, 0, len(fields))
	for _, f := range fields {
		attrs = append(attrs, attribute.String(f.Key, f.Value))
	}
	ctx, span := a.Tracer.Start(ctx, name, trace.WithAttributes(attrs...))
	if sc := span.SpanContext(); sc.IsValid() {
		ctx = telemetry.WithTraceIDs(ctx, telemetry.TraceIDs{
			TraceID: sc.TraceID().String(), SpanID: sc.SpanID().String(),
		})
	}
	return ctx, func(code string) {
		if code != "" {
			span.SetAttributes(attribute.String("error.type", code))
			span.SetStatus(codes.Error, "")
		}
		span.End()
	}
}
