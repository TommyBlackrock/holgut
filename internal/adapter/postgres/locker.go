package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TommyBlackrock/holgut/internal/engine"
)

const defaultAdvisoryLockKey int64 = 0x686f6c677574

var (
	_ engine.Locker = (*Locker)(nil)

	ErrAdvisoryLockNotHeld = errors.New("postgres advisory lock was not held")
	ErrAdvisoryLockTimeout = errors.New("advisory lock timeout")
)

type Locker struct {
	db       *sql.DB
	key      int64
	timeout  time.Duration
	expected Target
}

func NewLocker(db *sql.DB, key int64, timeout time.Duration, expected Target) *Locker {
	if key == 0 {
		key = defaultAdvisoryLockKey
	}
	return &Locker{db: db, key: key, timeout: timeout, expected: expected}
}

func (l *Locker) Acquire(ctx context.Context) (engine.Store, func(context.Context) error, error) {
	wait, cancel := context.WithTimeoutCause(ctx, l.timeout, ErrAdvisoryLockTimeout)
	defer cancel()

	conn, err := l.db.Conn(wait)
	if err != nil {
		return nil, nil, fmt.Errorf("get lock connection: %w", l.waitError(wait, err))
	}

	delay := 10 * time.Millisecond
	for {
		var acquired bool
		err := conn.QueryRowContext(wait, `SELECT pg_try_advisory_lock($1)`, l.key).Scan(&acquired)
		if err != nil {
			// The server may have taken the lock even if we missed its reply.
			return nil, nil, errors.Join(l.waitError(wait, err), discardConn(conn))
		}
		if acquired {
			if err := wait.Err(); err != nil {
				return nil, nil, errors.Join(l.waitError(wait, err), discardConn(conn))
			}
			return &Store{db: conn, expected: l.expected}, l.releaseFunc(conn), nil
		}

		select {
		case <-wait.Done():
			return nil, nil, errors.Join(l.waitError(wait, wait.Err()), conn.Close())
		case <-time.After(delay):
			delay = min(delay*2, 500*time.Millisecond)
		}
	}
}

// pgx may report driver.ErrBadConn instead of the cancellation that caused it.
func withContextError(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil && !errors.Is(err, cause) {
		return errors.Join(cause, err)
	}
	return err
}

func (l *Locker) waitError(ctx context.Context, err error) error {
	err = withContextError(ctx, err)
	if errors.Is(context.Cause(ctx), ErrAdvisoryLockTimeout) {
		return fmt.Errorf("%w after %s: %w", ErrAdvisoryLockTimeout, l.timeout, err)
	}
	return err
}

func (l *Locker) releaseFunc(conn *sql.Conn) func(context.Context) error {
	var (
		once       sync.Once
		releaseErr error
	)

	return func(ctx context.Context) error {
		once.Do(func() {
			var unlocked bool
			if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1);`, l.key).Scan(&unlocked); err != nil {
				releaseErr = errors.Join(withContextError(ctx, err), discardConn(conn))
			} else if !unlocked {
				releaseErr = errors.Join(ErrAdvisoryLockNotHeld, discardConn(conn))
			} else if err := conn.Close(); err != nil {
				releaseErr = fmt.Errorf("close lock connection: %w", err)
			}
		})

		return releaseErr
	}
}

// Close alone would return a possibly locked session to the pool.
func discardConn(conn *sql.Conn) error {
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return nil
	}
	return err
}
