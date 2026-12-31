package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestResumeArgs(t *testing.T) {
	for _, args := range [][]string{
		{"up", "--resume-run="}, {"down", "--resume-run", "x", "--resume-run", "y"},
		{"up", "--dry-run", "--resume-run", "x"}, {"redo", "--resume-run", "x"},
		{"up", "--dir", "--resume-run=x"}, {"down", "--actor", "--resume-run"},
	} {
		code, _, _ := runOffline(t, append(args, "--dsn", "db")...)
		if code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	for _, command := range []string{"up", "down"} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
			if opts.ResumeRunID != "run" {
				t.Fatal("missing resume ID")
			}
			err := errors.Join(holgut.ErrRecoveryRequired, errors.New("private diagnostic"))
			return &fakeMigrator{upErr: err, downErr: err}, nil
		}
		code := a.run(t.Context(), []string{command, "--dsn", "db", "--resume-run", "run"})
		if code != exitError || !strings.Contains(diag.String(), "RECOVERY_REQUIRED") || strings.Contains(diag.String(), "private") {
			t.Fatalf("resume: %d, %s", code, diag.String())
		}
	}
}

func TestPlanNoTransaction(t *testing.T) {
	plan := samplePlan()
	plan.Pending[0].NoTransaction = true
	for _, tc := range []struct{ format, flag string }{{"json", `"no_transaction":true`}, {"text", "NoTransaction"}} {
		code, out, diag := runPreview(t, &fakeMigrator{plan: plan}, "up", "--dry-run", "--format", tc.format)
		if code != exitSuccess || !strings.Contains(out, tc.flag) || diag != "" {
			t.Fatalf("preview: %d %s %s", code, out, diag)
		}
	}
}
