package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const traceExportTimeout = 2 * time.Second

func (a app) startTracing(ctx context.Context) (trace.Tracer, func()) {
	raw, ok := a.lookupEnv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	if !ok || raw == "" {
		return nil, func() {}
	}
	report := func(code string) {
		writef(a.stderr, "trace export: %s\n", code)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path == "" || u.Path == "/" {
		report("OTEL_ENDPOINT_INVALID")
		return nil, func() {}
	}
	client := &http.Client{
		Timeout: traceExportTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(u.String()),
		otlptracehttp.WithHTTPClient(client),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
		otlptracehttp.WithTimeout(traceExportTimeout),
		otlptracehttp.WithMaxResponseSize(64<<10))
	if err != nil {
		report("OTEL_INIT_FAILED")
		return nil, func() {}
	}
	p := sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", "holgut"))),
		sdktrace.WithBatcher(safeSpanExporter{exporter},
			sdktrace.WithExportTimeout(traceExportTimeout),
			sdktrace.WithMaxQueueSize(2048), sdktrace.WithMaxExportBatchSize(512)),
	)
	return p.Tracer("github.com/TommyBlackrock/holgut"), func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), traceExportTimeout)
		defer cancel()
		if err := p.Shutdown(cleanup); err != nil {
			report("OTEL_SHUTDOWN_FAILED")
		}
	}
}

// The SDK reports asynchronous export errors. Strip collector responses and
// transport details before those errors reach its error handler.
type safeSpanExporter struct{ sdktrace.SpanExporter }

func (e safeSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		return errors.New("OTEL_EXPORT_FAILED")
	}
	return nil
}

func (e safeSpanExporter) Shutdown(ctx context.Context) error {
	if err := e.SpanExporter.Shutdown(ctx); err != nil {
		return errors.New("OTEL_SHUTDOWN_FAILED")
	}
	return nil
}
