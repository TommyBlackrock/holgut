package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"text/tabwriter"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/engine"
	"github.com/TommyBlackrock/holgut/internal/source"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func newAuditLogger(w io.Writer, format string) *slog.Logger {
	opts := &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
			return slog.String(slog.TimeKey, formatUTC(a.Value.Time()))
		}
		return a
	}}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

// PostgreSQL diagnostics and Go callback errors may contain user data.
func (a app) databaseError(operation string, err error) {
	code := audit.ErrorCode(err)
	message := operation
	for _, known := range []error{
		holgut.ErrBatchPaused, holgut.ErrBatchFailed, holgut.ErrBatchCancelled, holgut.ErrBatchRunning,
		holgut.ErrBatchUnavailable, holgut.ErrBatchTarget, holgut.ErrBatchConflict,
		holgut.ErrIndexInvalid, holgut.ErrIndexMismatch, holgut.ErrRecoveryRequired,
		holgut.ErrOutcomeUnknown, holgut.ErrNotApplied, holgut.ErrRequiresNoTransaction,
		holgut.ErrAdvisoryLockTimeout, holgut.ErrPreflight,
		holgut.ErrChangedMigration, holgut.ErrOrphanedMigration, holgut.ErrOutOfOrderMigration,
		holgut.ErrTransactionControl, holgut.ErrNoAppliedMigrations,
	} {
		if errors.Is(err, known) {
			message += ": " + known.Error()
			switch {
			case errors.Is(known, holgut.ErrPreflight):
				code = "PREFLIGHT"
			case errors.Is(known, holgut.ErrAdvisoryLockTimeout):
				code = "ADVISORY_LOCK_TIMEOUT"
			}
			break
		}
	}
	var mismatch *engine.TargetError
	var conflict *holgut.MigrationConflict
	var finding source.Finding
	switch {
	case errors.Is(err, holgut.ErrOutcomeUnknown):
		message = operation + ": migration outcome unknown; inspect status --verbose before retrying"
	case errors.As(err, &conflict):
		message = operation + ": " + conflict.Error()
		code = conflict.Code()
	case errors.As(err, &mismatch):
		// An expected name is user input. Do not echo it in diagnostics.
		message = fmt.Sprintf("%s: unexpected %s %q", operation, mismatch.Kind, mismatch.Actual)
	case errors.As(err, &finding):
		message = fmt.Sprintf("%s: %s:%d:%d (run holgut validate for details)", operation, finding.Path, finding.Line, finding.Column)
		code = finding.Code
	}
	if a.logger != nil {
		a.logger.Error(message, "error_code", code)
		return
	}
	writef(a.stderr, "%s: %s\n", message, code)
}

func (a app) runStatus(ctx context.Context, m migrator, verbose, strict bool, format string) int {
	read := m.Status
	if verbose || strict {
		read = m.StatusVerbose
	}
	rows, err := read(ctx)
	if err != nil {
		a.databaseError("status failed", err)
		return exitError
	}
	var checkErr error
	if strict {
		checkErr = holgut.CheckStatus(rows)
	}
	// Older histories may contain arbitrary error messages. Never replay them.
	for i := range rows {
		rows[i].ErrorMessage = audit.SafeStoredCode(rows[i].ErrorMessage)
		if !verbose {
			rows[i].LatestEvent = nil
		}
	}
	switch {
	case format == "json":
		err = writeStatusJSON(a.stdout, rows)
	case verbose:
		err = writeVerboseStatus(a.stdout, rows)
	default:
		err = a.printStatus(rows)
	}
	if err != nil {
		writef(a.stderr, "print status: %v\n", err)
		return exitError
	}
	if checkErr != nil {
		writef(a.stderr, "strict status failed: %v\n", checkErr)
		return exitError
	}
	return exitSuccess
}

func writeStatusJSON(w io.Writer, rows []holgut.StatusRow) error {
	type row struct {
		Batch      *holgut.BatchProgress `json:"batch,omitempty"`
		Version    string                `json:"version"`
		Name       string                `json:"name"`
		Status     holgut.Status         `json:"status"`
		Checksum   string                `json:"checksum"`
		UpdatedAt  *time.Time            `json:"updated_at"`
		DurationMS int64                 `json:"duration_ms"`
		ErrorCode  string                `json:"error_code"`
		Latest     *holgut.AuditEvent    `json:"latest_event,omitempty"`
	}
	result := make([]row, 0, len(rows))
	for _, r := range rows {
		record := row{Batch: r.Batch, Version: r.Version, Name: r.Name, Status: r.Status, Checksum: r.Checksum,
			DurationMS: r.DurationMS, ErrorCode: r.ErrorMessage, Latest: r.LatestEvent}
		if !r.UpdatedAt.IsZero() {
			at := r.UpdatedAt.UTC()
			record.UpdatedAt = &at
		}
		result = append(result, record)
	}
	return json.NewEncoder(w).Encode(struct {
		SchemaVersion int   `json:"schema_version"`
		Migrations    []row `json:"migrations"`
	}{1, result})
}

func writeVerboseStatus(w io.Writer, rows []holgut.StatusRow) error {
	out := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(out, "VERSION\tNAME\tSTATUS\tUPDATED_AT\tCHECKSUM\tLAST_EVENT_AT\tCOMMAND\tDIRECTION\tATTEMPT\tRESULT\tACTOR\tRUN_ID\tDURATION_MS\tERROR\tNO_TRANSACTION\tBATCH"); err != nil {
		return err
	}
	for _, r := range rows {
		e := r.LatestEvent
		if e == nil {
			e = &holgut.AuditEvent{DurationMS: r.DurationMS, ErrorCode: r.ErrorMessage}
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\t%t\t%s\n",
			r.Version, r.Name, r.Status, formatUTC(r.UpdatedAt), r.Checksum, formatUTC(e.Time),
			e.Command, e.Direction, e.Attempt, e.Result, e.Actor, e.RunID, e.DurationMS, e.ErrorCode, e.NoTransaction, batchLabel(r.Batch)); err != nil {
			return err
		}
	}
	return out.Flush()
}
