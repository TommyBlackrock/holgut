package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/TommyBlackrock/holgut/internal/engine"
)

const defaultAdvisoryLockKey int64 = 0x686f6c677574

var (
	_ engine.Locker = (*Locker)(nil)

	ErrAdvisoryLockNotHeld = errors.New("postgres advisory lock was not held")
)

type Locker struct {
	db  *sql.DB
	key int64
}

func NewLocker(db *sql.DB) *Locker {
	return NewLockerWithKey(db, defaultAdvisoryLockKey)
}

func NewLockerWithKey(db *sql.DB, key int64) *Locker {
	return &Locker{
		db:  db,
		key: key,
	}
}

func (l *Locker) Acquire(ctx context.Context) (func(context.Context) error, error) {
	conn, err := l.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("get lock connection: %w", err)
	}

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1);`, l.key); err != nil {
		if closeErr := conn.Close(); closeErr != nil {
			return nil, fmt.Errorf("acquire advisory lock: %w; additionally failed to close lock connection: %v", err, closeErr)
		}

		return nil, fmt.Errorf("acquire advisory lock: %w", err)
	}

	var (
		once       sync.Once
		releaseErr error
	)

	release := func(ctx context.Context) error {
		once.Do(func() {
			defer func() {
				if closeErr := conn.Close(); closeErr != nil && releaseErr == nil {
					releaseErr = fmt.Errorf("close lock connection: %w", closeErr)
				}
			}()

			var unlocked bool
			if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1);`, l.key).Scan(&unlocked); err != nil {
				releaseErr = fmt.Errorf("release advisory lock: %w", err)
				return
			}

			if !unlocked {
				releaseErr = ErrAdvisoryLockNotHeld
			}
		})

		return releaseErr
	}

	return release, nil
}
