package domain

import (
	"context"
	"database/sql"
)

type MigrationType string

const (
	MigrationTypeSQL MigrationType = "sql"
	MigrationTypeGo  MigrationType = "go"
)

type MigrationFunc func(ctx context.Context, tx *sql.Tx) error

type GoMigration struct {
	Version string
	Name    string
	Up      MigrationFunc
	Down    MigrationFunc
}

type Migration struct {
	Batch         *Batch
	RequiresBatch []string
	Version       string
	Name          string
	Type          MigrationType
	Checksum      string
	UpSQL         string
	DownSQL       string
	// Non-nil only for a verified NoTransaction CREATE/DROP INDEX pair.
	ConcurrentIndex *Index
	// Safety checks apply only to planned directions, not to status or unrelated versions.
	UpBlocked, DownBlocked error
	UpFindings             []SafetyFinding
	UpRisks                []OperationRisk
	UpFunc                 MigrationFunc
	DownFunc               MigrationFunc
}

// Index describes the verifiable subset of PostgreSQL B-tree definitions.
type Index struct {
	Schema, Table, Name string
	Unique              bool
	IfNotExists         bool
	Columns             []string
}

// SafetyFinding carries diagnostics without retaining the source SQL.
type SafetyFinding struct {
	Path                    string
	Line, Column            int
	Code, Severity, Message string
}
