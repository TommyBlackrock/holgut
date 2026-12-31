package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestBatchCommands(t *testing.T) {
	const version = "20261231120000"
	var out, stderr bytes.Buffer
	a := newTestApp(&out, &stderr)
	fake := &fakeMigrator{}
	var options holgut.BatchOptions
	a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
		options = opts.Batch
		return fake, nil
	}
	args := []string{"resume", "--dsn", "test", "--version", version, "--batch-size", "17", "--batch-limit", "2", "--batch-delay", "12ms", "--batch-timeout", "5m", "--batch-lock-timeout", "1s", "--batch-statement-timeout", "9s"}
	want := holgut.BatchOptions{Size: 17, Limit: 2, Delay: 12 * time.Millisecond, Timeout: 5 * time.Minute, LockTimeout: time.Second, StatementTimeout: 9 * time.Second}
	if code := a.run(t.Context(), args); code != exitSuccess || fake.resumed != version || fake.upCalls != 0 || options != want {
		t.Fatalf("%v %+v: %s", code, options, stderr.String())
	}
	if code := a.run(t.Context(), []string{"cancel", "--dsn", "test", "--version", version}); code != exitSuccess || fake.cancelled != version || !strings.Contains(out.String(), "cancelled batch "+version) {
		t.Fatal(stderr.String(), out.String())
	}
	fake.statusRows = []holgut.StatusRow{{Version: version, Batch: &holgut.BatchProgress{Version: version, State: holgut.BatchPaused, Processed: 17}}}
	for _, format := range []string{"text", "json"} {
		out.Reset()
		if code := a.run(t.Context(), []string{"status", "--dsn", "test", "--format", format}); code != exitSuccess || !strings.Contains(out.String(), "paused") || !strings.Contains(out.String(), "17") {
			t.Fatal(stderr.String(), out.String())
		}
	}
}

func TestBatchUsageBeforeOpen(t *testing.T) {
	for _, args := range []string{
		"resume", "cancel --version abc", "resume --version 20261231120000 --version 20261231120001",
		"up --batch-size 0", "up --batch-limit -1", "up --batch-delay -1s", "up --batch-timeout 0s",
		"up --batch-statement-timeout 1ns", "up --batch-lock-timeout 25h", "up --batch-size 100001",
		"up --dry-run --batch-limit 2", "up --resume-run abc --batch-size 1", "down --dir --batch-limit",
		"up --batch-limit 1 --batch-limit 0", "status --batch-size 1",
	} {
		t.Run(args, func(t *testing.T) {
			var out, stderr bytes.Buffer
			a := newTestApp(&out, &stderr)
			a.open = func(context.Context, string, holgut.Options) (migrator, error) {
				t.Fatal("database opened")
				return nil, nil
			}
			if code := a.run(t.Context(), strings.Fields(args+" --dsn test")); code != exitUsage {
				t.Fatalf("code %d: %s", code, stderr.String())
			}
		})
	}
}
