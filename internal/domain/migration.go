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
	Version  string
	Name     string
	Type     MigrationType
	Checksum string
	UpSQL    string
	DownSQL  string
	// Safety checks apply only to planned directions, not to status or unrelated versions.
	UpBlocked, DownBlocked error
	UpFindings             []SafetyFinding
	UpFunc                 MigrationFunc
	DownFunc               MigrationFunc
}

// SafetyFinding carries diagnostics without retaining the source SQL.
type SafetyFinding struct {
	Path                    string
	Line, Column            int
	Code, Severity, Message string
}
