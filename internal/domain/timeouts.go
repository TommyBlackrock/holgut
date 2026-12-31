package domain

import (
	"errors"
	"time"
)

var ErrInvalidMigrationTimeout = errors.New("expected a whole number of milliseconds between 1ms and 24h")

// MigrationTimeouts applies to ordinary SQL and Go transactions only.
// An omitted setting inherits the value of the PostgreSQL session.
type MigrationTimeouts struct {
	Statement time.Duration
	Lock      time.Duration
}

func ValidateMigrationTimeout(d time.Duration) error {
	if d < time.Millisecond || d > 24*time.Hour || d%time.Millisecond != 0 {
		return ErrInvalidMigrationTimeout
	}
	return nil
}
