package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestHealthCLIValidation(t *testing.T) {
	for _, args := range [][]string{
		{"health"},
		{"health", "--dsn", "postgres://private@localhost", "--health-timeout", "0s"},
		{"health", "--dsn", "postgres://private@localhost", "--health-timeout", "31s"},
		{"health", "--dsn", "postgres://private@localhost", "--health-addr", "missing-port"},
		{"health", "--dsn", "postgres://private@localhost", "--type", "go"},
		{"health", "--dsn", "postgres://private@localhost", "unexpected"},
	} {
		var out, diag bytes.Buffer
		if code := newTestApp(&out, &diag).run(t.Context(), args); code != exitUsage ||
			out.Len() != 0 || strings.Contains(diag.String(), "private") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
		}
	}
}

func TestHealthWithCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, diag bytes.Buffer
	code := newTestApp(&out, &diag).run(ctx, []string{
		"health", "--dsn", "postgres://test@127.0.0.1:1/db?sslmode=disable", "--health-addr", "127.0.0.1:0",
	})
	if code != exitSuccess || out.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
	}
}
