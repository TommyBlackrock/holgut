package postgres

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestNewConnConfigRejectsEmptyDSN(t *testing.T) {
	_, err := newConnConfig(" \t\n ")
	if !errors.Is(err, ErrEmptyDSN) {
		t.Fatalf("newConnConfig() error = %v, want ErrEmptyDSN", err)
	}
}

func TestNewConnConfigUsesSimpleProtocol(t *testing.T) {
	config, err := newConnConfig("postgres://user:pass@localhost:5432/holgut?sslmode=disable")
	if err != nil {
		t.Fatalf("newConnConfig() error = %v", err)
	}

	if config.DefaultQueryExecMode != pgx.QueryExecModeSimpleProtocol {
		t.Fatalf(
			"default query exec mode = %s, want %s",
			config.DefaultQueryExecMode,
			pgx.QueryExecModeSimpleProtocol,
		)
	}
}
