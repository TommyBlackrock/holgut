package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

var ErrEmptyDSN = errors.New("empty postgres dsn")

func Open(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := OpenPool(dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			return nil, fmt.Errorf("ping postgres: %w; additionally failed to close database: %w", err, closeErr)
		}
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return db, nil
}

// OpenPool validates the configuration without requiring a live server.
func OpenPool(dsn string) (*sql.DB, error) {
	config, err := newConnConfig(dsn)
	if err != nil {
		return nil, err
	}

	return stdlib.OpenDB(config), nil
}

func newConnConfig(dsn string) (pgx.ConnConfig, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return pgx.ConnConfig{}, ErrEmptyDSN
	}

	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return pgx.ConnConfig{}, fmt.Errorf("parse postgres dsn: %w", err)
	}

	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	return *config, nil
}
