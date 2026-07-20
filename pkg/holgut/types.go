package holgut

import "time"

type MigrationType string

const (
	MigrationTypeSQL MigrationType = "sql"
	MigrationTypeGo  MigrationType = "go"
)

// Status describes a migration state reported by Holgut.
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
	Version  string
	Name     string
	Type     MigrationType
	Checksum string
}

type Report struct {
	Planned    []MigrationSummary
	Applied    []MigrationSummary
	RolledBack []MigrationSummary
}

type StatusRow struct {
	Version      string
	Name         string
	Status       Status
	UpdatedAt    time.Time
	DurationMS   int64
	ErrorMessage string
}
