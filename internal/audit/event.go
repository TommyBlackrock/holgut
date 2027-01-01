// Package audit defines the safe, append-only record of a migration attempt.
package audit

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

const (
	Started   = "started"
	Succeeded = "succeeded"
	Failed    = "failed"
)

// ErrOutcomeUnknown means the transport did not confirm commit or rollback.
var ErrOutcomeUnknown = errors.New("migration outcome unknown; check history before retrying")

var (
	ErrBatchPaused      = errors.New("batch paused; inspect status and resume this version")
	ErrBatchFailed      = errors.New("batch failed; repair the cause and resume this version")
	ErrBatchCancelled   = errors.New("batch cancelled; committed portions remain")
	ErrBatchRunning     = errors.New("batch incomplete; check the active runner and resume this version")
	ErrBatchUnavailable = errors.New("cannot verify batch progress or dependency")
	ErrBatchTarget      = errors.New("batch requires a visible regular table with the specified single integer primary key")
	ErrBatchConflict    = errors.New("batch checkpoint no longer matches the requested version or direction")
	ErrIndexInvalid     = errors.New("index is invalid or not ready; inspect pg_index before manual repair")
	ErrIndexMismatch    = errors.New("unexpected index definition or target; inspect pg_get_indexdef and search_path")
	ErrRecoveryRequired = errors.New("check status --verbose and the index; resume the interrupted direction only with --resume-run and its run ID")
	ErrNotApplied       = errors.New("index operation did not take effect; attempt closed, review before a new run")
)

type Metadata struct {
	Actor         string `json:"actor"`
	Environment   string `json:"environment"`
	GitSHA        string `json:"git_sha"`
	TraceID       string `json:"trace_id"`
	HolgutVersion string `json:"holgut_version"`
}

type Event struct {
	Metadata
	NoTransaction bool      `json:"no_transaction,omitempty"`
	EventID       int64     `json:"event_id"`
	RunID         string    `json:"run_id"`
	Time          time.Time `json:"occurred_at"`
	Command       string    `json:"command"`
	Version       string    `json:"migration_version"`
	Name          string    `json:"migration_name"`
	Checksum      string    `json:"checksum"`
	Direction     string    `json:"direction"`
	Attempt       int64     `json:"attempt"`
	Before        string    `json:"version_before"`
	After         string    `json:"version_after"`
	Host          string    `json:"db_host"`
	Database      string    `json:"db_name"`
	Schema        string    `json:"db_schema"`
	Role          string    `json:"db_role"`
	Result        string    `json:"result"`
	DurationMS    int64     `json:"duration_ms"`
	ErrorCode     string    `json:"error_code"`
}

var (
	label    = regexp.MustCompile(`^[[:alnum:]_.@+-]{1,128}$`)
	revision = regexp.MustCompile(`^[a-fA-F0-9]{7,64}$`)
	state    = regexp.MustCompile(`^[0-9A-Z]{5}$`)
)

// Validate checks operator labels before copying them to the DB or a logger.
func (m Metadata) Validate() error {
	for _, v := range []string{m.Actor, m.Environment, m.TraceID} {
		if v != "" && !label.MatchString(v) {
			return errors.New("invalid audit label: use 1-128 letters, digits or _.@+-")
		}
	}
	if m.GitSHA != "" && !revision.MatchString(m.GitSHA) {
		return errors.New("invalid git SHA: expected 7-64 hexadecimal characters")
	}
	return nil
}

func (m Metadata) Resolve() (Metadata, error) {
	if err := m.Validate(); err != nil {
		return Metadata{}, err
	}
	m.HolgutVersion = "devel"
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Path == "github.com/TommyBlackrock/holgut" {
			if info.Main.Version != "" && info.Main.Version != "(devel)" {
				m.HolgutVersion = info.Main.Version
			}
			for _, setting := range info.Settings {
				if setting.Key == "vcs.revision" && m.GitSHA == "" && revision.MatchString(setting.Value) {
					m.GitSHA = setting.Value
				}
			}
		}
		for _, dep := range info.Deps {
			if dep.Path == "github.com/TommyBlackrock/holgut" && dep.Replace == nil {
				m.HolgutVersion = dep.Version
			}
		}
	}
	return m, nil
}

// ErrorCode never copies driver messages, SQL arguments or callback errors.
func ErrorCode(err error) string {
	var pg interface{ SQLState() string }
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrOutcomeUnknown):
		return "OUTCOME_UNKNOWN"
	case errors.Is(err, ErrBatchPaused):
		return "BATCH_PAUSED"
	case errors.Is(err, ErrBatchFailed):
		return "BATCH_FAILED"
	case errors.Is(err, ErrBatchCancelled):
		return "BATCH_CANCELLED"
	case errors.Is(err, ErrBatchRunning):
		return "BATCH_RUNNING"
	case errors.Is(err, ErrBatchUnavailable):
		return "BATCH_UNAVAILABLE"
	case errors.Is(err, ErrBatchTarget):
		return "BATCH_TARGET"
	case errors.Is(err, ErrBatchConflict):
		return "BATCH_CONFLICT"
	case errors.Is(err, ErrIndexInvalid):
		return "INDEX_INVALID"
	case errors.Is(err, ErrIndexMismatch):
		return "INDEX_MISMATCH"
	case errors.Is(err, ErrRecoveryRequired):
		return "RECOVERY_REQUIRED"
	case errors.Is(err, ErrNotApplied):
		return "NOT_APPLIED"
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	case errors.Is(err, context.DeadlineExceeded):
		return "DEADLINE_EXCEEDED"
	case errors.As(err, &pg):
		if code := pg.SQLState(); state.MatchString(code) {
			return code
		}
	}
	return "MIGRATION_ERROR"
}

func SafeStoredCode(value string) string {
	switch value {
	case "", "CANCELED", "DEADLINE_EXCEEDED", "OUTCOME_UNKNOWN", "MIGRATION_ERROR",
		"INDEX_INVALID", "INDEX_MISMATCH", "RECOVERY_REQUIRED", "NOT_APPLIED",
		"BATCH_FAILED", "BATCH_RUNNING", "BATCH_PAUSED", "BATCH_CANCELLED", "BATCH_UNAVAILABLE", "BATCH_TARGET", "BATCH_CONFLICT":
		return value
	}
	if state.MatchString(value) {
		return value
	}
	return "MIGRATION_ERROR"
}

func (e Event) Log(ctx context.Context, logger *slog.Logger) {
	if logger == nil {
		return
	}
	level := slog.LevelInfo
	if e.ErrorCode != "" {
		level = slog.LevelError
	}
	telemetry.Logger(ctx, logger).Log(ctx, level, "migration attempt",
		"no_transaction", e.NoTransaction,
		"event_id", e.EventID, "run_id", e.RunID, "command", e.Command,
		"migration_version", e.Version, "migration_name", e.Name, "direction", e.Direction,
		"checksum", e.Checksum, "attempt", e.Attempt, "duration_ms", e.DurationMS,
		"version_before", e.Before, "version_after", e.After, "result", e.Result,
		"db_host", e.Host, "db_name", e.Database, "db_schema", e.Schema, "db_role", e.Role,
		"actor", e.Actor, "environment", e.Environment, "git_sha", e.GitSHA,
		"holgut_version", e.HolgutVersion, "trace_id", e.TraceID, "error_code", e.ErrorCode)
}
