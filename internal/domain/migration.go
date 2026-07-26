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
	UpFunc   MigrationFunc
	DownFunc MigrationFunc
}
