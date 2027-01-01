package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestCLITraceExport(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "collector_success"
		if failure {
			name = "collector_rejection"
		}
		t.Run(name, func(t *testing.T) {
			received := make(chan *collector.ExportTraceServiceRequest, 4)
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/x-protobuf" {
					t.Error("incorrect OTLP request format")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				var req collector.ExportTraceServiceRequest
				if err := proto.Unmarshal(body, &req); err != nil {
					t.Error(err)
				}
				received <- &req
				if failure {
					http.Error(w, "private collector response", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			var out, diag bytes.Buffer
			a := newTestApp(&out, &diag)
			a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
				if opts.Tracer == nil {
					t.Error("missing tracer")
				}
				return &fakeMigrator{}, nil
			}
			a.lookupEnv = func(key string) (string, bool) {
				return server.URL + "/v1/traces", key == "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
			}
			if code := a.run(t.Context(), []string{"up", "--dsn", "private-dsn"}); code != exitSuccess ||
				out.String() != "no migrations\n" || strings.Contains(diag.String(), "private") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
			}
			var spans []*tracepb.Span
			select {
			case req := <-received:
				for _, resource := range req.ResourceSpans {
					for _, scope := range resource.ScopeSpans {
						spans = append(spans, scope.Spans...)
					}
				}
			default:
				t.Fatal("no traces flushed on command exit")
			}
			if requests.Load() != 1 || len(spans) != 1 || spans[0].Name != "holgut.cli.up" ||
				len(spans[0].ParentSpanId) != 0 || strings.Contains(spans[0].String(), "private") {
				t.Fatalf("unexpected spans: %v", spans)
			}
		})
	}
}

func TestCLITracingRequiresExplicitTracesEndpoint(t *testing.T) {
	for _, endpoint := range []string{"", "https://user:private-secret@collector.test/private"} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		a.lookupEnv = func(key string) (string, bool) {
			switch key {
			case "OTEL_EXPORTER_OTLP_ENDPOINT":
				return "http://localhost:4318", true
			case "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":
				return endpoint, endpoint != ""
			default:
				return "", false
			}
		}
		a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
			if opts.Tracer != nil {
				t.Fatal("unexpected exporter")
			}
			return &fakeMigrator{}, nil
		}
		if got := a.run(t.Context(), []string{"up", "--dsn", "private-dsn"}); got != exitSuccess ||
			strings.Contains(diag.String(), "private") ||
			strings.Contains(diag.String(), "OTEL_ENDPOINT_INVALID") != (endpoint != "") {
			t.Fatalf("code=%d stderr=%q", got, diag.String())
		}
	}
}

func TestTraceShutdownAfterCancellation(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	var diag bytes.Buffer
	a := newTestApp(&bytes.Buffer{}, &diag)
	a.lookupEnv = func(key string) (string, bool) {
		return server.URL + "/v1/traces", key == "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tracer, shutdown := a.startTracing(ctx)
	if tracer == nil {
		t.Fatalf("exporter was not initialized: %s", diag.String())
	}
	_, span := tracer.Start(ctx, "test")
	cancel()
	span.End()
	shutdown()
	if requests.Load() != 1 || diag.Len() != 0 {
		t.Fatalf("shutdown lost spans: requests=%d stderr=%q", requests.Load(), diag.String())
	}
}
