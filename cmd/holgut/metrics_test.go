package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestMetricsEndpoint(t *testing.T) {
	client := &http.Client{Timeout: time.Second}
	var m holgut.Metrics
	addr, stop, err := serveMetrics(t.Context(), "127.0.0.1:0", &m, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer stop()
		res, err := client.Get("http://" + addr + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := res.Body.Close(); err != nil {
				t.Error(err)
			}
		}()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK ||
			res.Header.Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" ||
			!strings.Contains(string(body), "holgut_migrations_applied_total 0\n") {
			t.Fatalf("scrape: %d, %s, %v", res.StatusCode, body, err)
		}
	}()
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("metrics listener still alive after shutdown")
	}

	res := httptest.NewRecorder()
	m.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") != "GET" {
		t.Fatalf("unexpected POST response: %v", res)
	}
}

func TestMetricsCLIOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var stdout, stderr bytes.Buffer
		a := newTestApp(&stdout, &stderr)
		a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
			if (opts.Metrics != nil) != enabled {
				t.Fatal("unexpected registry")
			}
			return &fakeMigrator{}, nil
		}
		args := []string{"up", "--dsn", "private-target"}
		if enabled {
			args = append(args, "--metrics-addr", "127.0.0.1:0")
		}
		code := a.run(t.Context(), args)
		if code != exitSuccess || stdout.String() != "no migrations\n" ||
			strings.Contains(stderr.String(), "metrics listener ready") != enabled ||
			strings.Contains(stderr.String(), "private-target") {
			t.Fatalf("enabled=%t code=%d stdout=%q stderr=%q", enabled, code, stdout.String(), stderr.String())
		}
	}
}

func TestMetricsCLIRejectsInvalidOptionsBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{"up", "--metrics-addr=:9999"}, {"up", "--metrics-addr=0.0.0.0:9999"},
		{"up", "--metrics-addr=127.0.0.1:invalid"}, {"up", "--metrics-addr="},
		{"up", "--metrics-addr=127.0.0.1:0", "--metrics-addr=127.0.0.1:1"},
		{"up", "--dry-run", "--metrics-addr=127.0.0.1:0"},
		{"up", "--dir", "--metrics-addr=127.0.0.1:0"},
		{"status", "--metrics-addr=127.0.0.1:0"},
	} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		a.open = func(context.Context, string, holgut.Options) (migrator, error) {
			t.Fatal("opened DB with invalid metrics flags")
			return nil, nil
		}
		if code := a.run(t.Context(), append(args, "--dsn", "private-target")); code != exitUsage {
			t.Fatalf("%v returned %d: %s", args, code, diag.String())
		}
	}
}

func TestMetricsCLIBindFailure(t *testing.T) {
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	var out, diag bytes.Buffer
	a := newTestApp(&out, &diag)
	a.open = func(context.Context, string, holgut.Options) (migrator, error) {
		t.Fatal("opened DB despite bind failure")
		return nil, nil
	}
	code := a.run(t.Context(), []string{"up", "--dsn", "private-target", "--log-format=json", "--metrics-addr", listener.Addr().String()})
	if code != exitError || out.Len() != 0 || !strings.Contains(diag.String(), `"error_code":"METRICS_LISTEN"`) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
	}
}
