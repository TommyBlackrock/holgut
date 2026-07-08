package domain

import (
	"context"
	"database/sql"
)

type Migrationtype string

const (
	MigrationTypeSQL Migrationtype = "sql"
	MigrationTypeGo  Migrationtype = "go"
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
	Type     Migrationtype
	Checksum string
	UpSQL    string
	DownSQL  string
	UpFunc   MigrationFunc
	DownFunc MigrationFunc
}
