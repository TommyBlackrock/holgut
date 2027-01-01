package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestWebhookCLIOptInAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		secret string
		want   int
	}{
		{"disabled with secret alone", nil, "fixture", exitSuccess},
		{"enabled", []string{"--webhook-url=https://gateway.example/hook"}, "fixture", exitSuccess},
		{"missing secret", []string{"--webhook-url=https://gateway.example/hook"}, "", exitUsage},
		{"invalid URL", []string{"--webhook-url=https://gateway.example/hook?token=private"}, "fixture", exitUsage},
		{"preview", []string{"--dry-run", "--webhook-url=https://gateway.example/hook"}, "fixture", exitUsage},
		{"empty", []string{"--webhook-url="}, "fixture", exitUsage},
		{"repeated", []string{"--webhook-url=https://gateway.example/hook", "--webhook-url=https://gateway.example/another"}, "fixture", exitUsage},
		{"swallowed", []string{"--dir", "--webhook-url=https://gateway.example/hook"}, "fixture", exitUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, diag bytes.Buffer
			a := newTestApp(&out, &diag)
			a.lookupEnv = func(key string) (string, bool) {
				return tc.secret, key == "HOLGUT_WEBHOOK_SECRET" && tc.secret != ""
			}
			a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
				if tc.want != exitSuccess || (opts.Webhook != nil) != (tc.name == "enabled") {
					t.Fatal("unexpected webhook configuration")
				}
				return &fakeMigrator{}, nil
			}
			code := a.run(t.Context(), append([]string{"up", "--dsn", "private-dsn"}, tc.args...))
			if code != tc.want || strings.Contains(diag.String(), "private") {
				t.Fatalf("exit=%d stderr=%q", code, diag.String())
			}
		})
	}
}
