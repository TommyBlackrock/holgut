package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/TommyBlackrock/holgut/internal/config"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func (a app) runAuditHistory(ctx context.Context, args []string) int {
	if len(args) == 1 && args[0] == "help" {
		a.printUsage()
		return exitSuccess
	}
	var q holgut.AuditHistoryQuery
	var format string
	var parsed *flag.FlagSet
	cfg, rest, err := config.Load(config.LoadOptions{
		Args: args, RequireDSN: true, LookupEnv: a.lookupEnv,
		RegisterFlags: func(fs *flag.FlagSet) {
			parsed = fs
			fs.StringVar(&q.RunID, "run-id", "", "exact audit run ID")
			fs.StringVar(&q.Version, "version", "", "exact migration version")
			fs.Int64Var(&q.BeforeEventID, "before-event-id", 0, "exclusive cursor")
			fs.IntVar(&q.Limit, "limit", holgut.DefaultAuditHistoryLimit, "maximum events per page")
			fs.StringVar(&format, "format", "text", "audit output: text or json")
		},
	})
	if errors.Is(err, flag.ErrHelp) {
		a.printUsage()
		return exitSuccess
	}
	if err != nil || len(rest) != 0 || (format != "text" && format != "json") || q.Limit < 1 || q.Validate() != nil {
		writeln(a.stderr, "usage error: audit requires a DSN and valid filters, limit and format")
		return exitUsage
	}
	invalid := false
	parsed.Visit(func(f *flag.Flag) {
		invalid = invalid || f.Name == "run-id" && q.RunID == "" ||
			f.Name == "version" && q.Version == "" ||
			f.Name == "before-event-id" && q.BeforeEventID == 0
	})
	if invalid {
		writeln(a.stderr, "usage error: audit filters must be non-empty and the cursor positive")
		return exitUsage
	}
	m, err := a.open(ctx, cfg.DSN, holgut.Options{
		ExpectedDatabase: cfg.ExpectedDatabase, ExpectedSchema: cfg.ExpectedSchema, Tracer: a.tracer,
	})
	if err != nil {
		a.databaseError("open database", err)
		return exitError
	}
	page, readErr := m.AuditHistory(ctx, q)
	closeErr := m.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		a.databaseError("audit history failed", err)
		return exitError
	}
	if err := writeAuditHistory(a.stdout, format, page); err != nil {
		writeln(a.stderr, "write audit history failed")
		return exitError
	}
	return exitSuccess
}

func writeAuditHistory(w io.Writer, format string, page holgut.AuditHistoryPage) error {
	if format == "json" {
		return json.NewEncoder(w).Encode(page)
	}
	out := bufio.NewWriter(w)
	switch {
	case !page.JournalExists:
		writeln(out, "migration audit journal not found")
	case len(page.Events) == 0:
		writeln(out, "no matching audit events")
	default:
		writeln(out, "EVENT_ID TIME RUN_ID VERSION COMMAND DIRECTION ATTEMPT RESULT ERROR_CODE")
		for _, e := range page.Events {
			writef(out, "%d %s %q %q %q %q %d %q %q\n", e.EventID, formatUTC(e.Time), e.RunID,
				e.Version, e.Command, e.Direction, e.Attempt, e.Result, e.ErrorCode)
		}
	}
	if page.NextBeforeEventID > 0 {
		writef(out, "next: --before-event-id %d\n", page.NextBeforeEventID)
	}
	return out.Flush()
}
