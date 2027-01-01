package holgut

import (
	"context"
	"database/sql"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

type MigrationType string

// MigrationConflict exposes the two sides of a version conflict via errors.As.
// SuggestedVersion is not reserved and is never applied automatically.
type MigrationConflict = domain.MigrationConflict

type BatchOptions = domain.BatchOptions
type BatchProgress = domain.BatchProgress

const (
	BatchRunning   = domain.BatchRunning
	BatchPaused    = domain.BatchPaused
	BatchFailed    = domain.BatchFailed
	BatchCompleted = domain.BatchCompleted
	BatchCancelled = domain.BatchCancelled
)

const (
	MigrationTypeSQL MigrationType = "sql"
	MigrationTypeGo  MigrationType = "go"
)

// MigrationFunc must leave transaction control to Holgut. Never call Commit
// or Rollback, or issue transaction-control SQL inside a migration callback.
type MigrationFunc func(ctx context.Context, tx *sql.Tx) error

type GoMigration struct {
	Version string
	Name    string
	Up      MigrationFunc
	Down    MigrationFunc
}

type Status string

const (
	StatusApplied    Status = "applied"
	StatusFailed     Status = "failed"
	StatusRolledBack Status = "rolled_back"
	StatusPending    Status = "pending"
	StatusChanged    Status = "changed"
	StatusOrphaned   Status = "orphaned"
)

type MigrationSummary struct {
	Batched       bool
	NoTransaction bool
	Version       string
	Name          string
	Type          MigrationType
	Checksum      string
}

type Report struct {
	// InvocationID identifies this call, even if no audit attempt was recorded.
	InvocationID string
	// RunID identifies the audit run and can be reused during recovery.
	RunID      string
	Planned    []MigrationSummary
	Applied    []MigrationSummary
	RolledBack []MigrationSummary
}

// AuditEvent is the last recorded event, not the current migration state.
type AuditEvent = audit.Event

type StatusRow struct {
	// Conflict provides comparison details for CheckStatus, not a new status.
	Conflict     *MigrationConflict `json:"-"`
	Batch        *BatchProgress
	Checksum     string
	LatestEvent  *AuditEvent
	Version      string
	Name         string
	Status       Status
	UpdatedAt    time.Time
	DurationMS   int64
	ErrorMessage string
}
