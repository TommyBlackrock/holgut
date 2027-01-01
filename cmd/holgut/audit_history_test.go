package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

type auditCLIMigrator struct {
	fakeMigrator
	query holgut.AuditHistoryQuery
	page  holgut.AuditHistoryPage
	err   error
}

func (m *auditCLIMigrator) AuditHistory(_ context.Context, q holgut.AuditHistoryQuery) (holgut.AuditHistoryPage, error) {
	m.query = q
	return m.page, m.err
}

func TestAuditCLIQueriesAndFormats(t *testing.T) {
	const version = "20270102010101"
	for _, format := range []string{"text", "json"} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		m := &auditCLIMigrator{page: holgut.AuditHistoryPage{
			SchemaVersion: 1, JournalExists: true, NextBeforeEventID: 7,
			Events: []holgut.AuditEvent{{EventID: 7, RunID: "release", Version: version, Time: time.Unix(0, 0).UTC(), Result: "failed"}},
		}}
		a.open = func(_ context.Context, _ string, opts holgut.Options) (migrator, error) {
			if opts.ExpectedSchema != "app" {
				t.Fatal("audit discarded target assertion")
			}
			return m, nil
		}
		code := a.run(t.Context(), []string{"audit", "--dsn", "private-dsn", "--expect-schema", "app", "--run-id", "release",
			"--version", version, "--before-event-id", "11", "--limit", "2", "--format", format})
		want := holgut.AuditHistoryQuery{RunID: "release", Version: version, BeforeEventID: 11, Limit: 2}
		if code != exitSuccess || m.query != want || diag.Len() != 0 || m.closeCalls != 1 {
			t.Fatalf("code=%d query=%+v diagnostics=%q closed=%d", code, m.query, diag.String(), m.closeCalls)
		}
		if format == "json" {
			var got holgut.AuditHistoryPage
			if err := json.Unmarshal(out.Bytes(), &got); err != nil || !got.JournalExists || got.SchemaVersion != 1 ||
				got.NextBeforeEventID != 7 || len(got.Events) != 1 || got.Events[0].RunID != "release" {
				t.Fatalf("JSON output: %s (%v)", out.String(), err)
			}
		} else if !strings.Contains(out.String(), "next: --before-event-id 7\n") ||
			!strings.Contains(out.String(), "1970-01-01T00:00:00Z") {
			t.Fatalf("text output: %s", out.String())
		}
	}
}

func TestAuditCLIRejectsInvalidFiltersAndHidesReadErrors(t *testing.T) {
	for _, args := range [][]string{{"--run-id="}, {"--run-id=private value"}, {"--version=12"},
		{"--before-event-id=0"}, {"--before-event-id=-1"}, {"--limit=0"}, {"--limit=501"}, {"--format=sarif"}, {"extra"}} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		a.open = func(context.Context, string, holgut.Options) (migrator, error) {
			t.Fatal("connected with invalid audit arguments")
			return nil, nil
		}
		if code := a.run(t.Context(), append([]string{"audit", "--dsn", "private-dsn"}, args...)); code != exitUsage ||
			out.Len() != 0 || strings.Contains(diag.String(), "private") {
			t.Fatalf("args=%v code=%d stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	a := newTestApp(&out, &diag)
	m := &auditCLIMigrator{err: errors.New("driver output with private data")}
	a.open = func(context.Context, string, holgut.Options) (migrator, error) { return m, nil }
	if code := a.run(t.Context(), []string{"audit", "--dsn", "private-dsn", "--format", "json"}); code != exitError ||
		out.Len() != 0 || strings.Contains(diag.String(), "private") || m.closeCalls != 1 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
	}
}
