package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestStatusStrictReport(t *testing.T) {
	for _, tc := range []struct {
		args        string
		code, reads int
	}{
		{"--format=text", exitSuccess, 0},
		{"--strict=false --format=json", exitSuccess, 0},
		{"--strict", exitError, 1},
		{"--strict --format=json", exitError, 1},
		{"--verbose --strict", exitError, 1},
		{"--strict --verbose --format=json", exitError, 1},
	} {
		t.Run(tc.args, func(t *testing.T) {
			var out, diag bytes.Buffer
			a := newTestApp(&out, &diag)
			m := &fakeMigrator{statusRows: []holgut.StatusRow{
				{Version: "20261231001000", Status: holgut.StatusChanged, ErrorMessage: "legacy private SQL"},
				{Version: "20261231002000", Status: holgut.StatusOrphaned},
				{Version: "20261231003000", Status: holgut.StatusPending},
			}}
			if tc.reads != 0 {
				m.statusRows[2].LatestEvent = &holgut.AuditEvent{NoTransaction: true, Result: "started", RunID: "demo-run"}
			}
			a.open = func(context.Context, string, holgut.Options) (migrator, error) { return m, nil }
			code := a.run(t.Context(), append([]string{"status", "--dsn", "private-dsn"}, strings.Fields(tc.args)...))
			if code != tc.code || m.verboseCalls != tc.reads || m.closeCalls != 1 || m.planCalls != 0 || m.upCalls != 0 {
				t.Fatalf("status: exit %d, verbose reads %d, closes %d, stderr %q", code, m.verboseCalls, m.closeCalls, diag.String())
			}
			if strings.Contains(out.String()+diag.String(), "private") || strings.Contains(out.String(), "demo-run") != strings.Contains(tc.args, "--verbose") {
				t.Fatalf("unexpected disclosure: %s %s", out.String(), diag.String())
			}
			for _, s := range []string{"changed", "orphaned", "pending"} {
				if !strings.Contains(out.String(), s) {
					t.Errorf("missing %s in %q", s, out.String())
				}
			}
			if strings.Contains(tc.args, "json") && (!json.Valid(out.Bytes()) || !strings.Contains(out.String(), "\"schema_version\":1")) {
				t.Fatalf("invalid report: %q", out.String())
			}
			if tc.code == exitSuccess && diag.Len() != 0 {
				t.Fatal(diag.String())
			}
			if tc.code == exitError {
				for _, row := range m.statusRows {
					if !strings.Contains(diag.String(), row.Version) {
						t.Errorf("missing version %s in %q", row.Version, diag.String())
					}
				}
			}
		})
	}
}

func TestStatusStrictRead(t *testing.T) {
	for _, readErr := range []error{nil, errors.New("private audit query")} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		m := &fakeMigrator{statusErr: readErr, statusRows: []holgut.StatusRow{
			{Version: "20261231001000", Status: holgut.StatusApplied, LatestEvent: &holgut.AuditEvent{Direction: "down", Result: "failed"}},
			{Version: "20261231002000", Status: holgut.StatusPending},
		}}
		a.open = func(context.Context, string, holgut.Options) (migrator, error) { return m, nil }
		code := a.run(t.Context(), []string{"status", "--dsn", "db", "--strict", "--format=json"})
		if m.closeCalls != 1 || m.verboseCalls != 1 || strings.Contains(diag.String(), "private") {
			t.Fatalf("reads=%d close=%d diag=%q", m.verboseCalls, m.closeCalls, diag.String())
		}
		if readErr != nil {
			if code != exitError || out.Len() != 0 || !strings.Contains(diag.String(), "status failed") {
				t.Fatalf("read error: %d %q %q", code, out.String(), diag.String())
			}
		} else if code != exitSuccess || diag.Len() != 0 || !json.Valid(out.Bytes()) || strings.Contains(out.String(), "latest_event") {
			t.Fatalf("healthy status: %d %q %q", code, out.String(), diag.String())
		}
	}
}

func TestStatusStrictOutputError(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		a.stdout = brokenOutput{errors.New("closed pipe")}
		m := &fakeMigrator{statusRows: []holgut.StatusRow{{Version: "20261231001000", Status: holgut.StatusFailed}}}
		a.open = func(context.Context, string, holgut.Options) (migrator, error) { return m, nil }
		code := a.run(t.Context(), []string{"status", "--dsn", "db", "--strict", "--format", format})
		if code != exitError || m.closeCalls != 1 || !strings.Contains(diag.String(), "print status: closed pipe") {
			t.Fatalf("%s: exit %d close=%d stderr=%q", format, code, m.closeCalls, diag.String())
		}
	}
}

func TestStatusStrictUsage(t *testing.T) {
	for _, flags := range []string{"--strict=maybe", "--dir --strict", "--strict --strict=false", "--strict --dir="} {
		code, out, diag := runOffline(t, append([]string{"status", "--dsn", "db"}, strings.Fields(flags)...)...)
		if code != exitUsage || out != "" || diag == "" {
			t.Fatalf("%s: exit %d stdout=%q stderr=%q", flags, code, out, diag)
		}
	}
}
