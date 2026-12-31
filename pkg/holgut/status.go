package holgut

import (
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

var (
	ErrFailedMigration = errors.New("failed migration")
	ErrInvalidStatus   = errors.New("unknown migration status")
)

// CheckStatus checks a complete StatusVerbose snapshot without querying the DB.
// New migrations after the current version are allowed. Use errors.Is to
// inspect all reported causes. Status alone lacks NoTransaction events.
func CheckStatus(rows []StatusRow) error {
	var current string
	for _, row := range rows {
		if row.Status == StatusApplied {
			current = max(current, row.Version)
		}
	}

	var issues []error
	for _, row := range rows {
		add := func(err error) {
			if c := row.Conflict; c != nil && c.Version == row.Version && errors.Is(c, err) {
				issues = append(issues, fmt.Errorf("%s: %w", c.Code(), c))
				return
			}
			issues = append(issues, fmt.Errorf("version %q: %w", row.Version, err))
		}
		switch row.Status {
		case StatusApplied:
		case StatusPending, StatusRolledBack:
			// A changed or orphaned file can mask the highest applied version.
			if row.Version < current || (row.Conflict != nil && errors.Is(row.Conflict, ErrOutOfOrderMigration)) {
				add(ErrOutOfOrderMigration)
			}
		case StatusFailed:
			add(ErrFailedMigration)
		case StatusChanged:
			add(ErrChangedMigration)
		case StatusOrphaned:
			add(ErrOrphanedMigration)
		default:
			add(ErrInvalidStatus)
		}

		// A paused Down can still be applied. A first index Up may have
		// only a started event, with no committed history row yet.
		if err := checkBatchStatus(row); err != nil {
			add(err)
		}
		if e := row.LatestEvent; e != nil && e.NoTransaction && e.Result == audit.Started {
			add(ErrRecoveryRequired)
		}
	}
	return errors.Join(issues...)
}

func checkBatchStatus(row StatusRow) error {
	p := row.Batch
	if p == nil {
		return nil
	}
	if p.State != BatchCompleted {
		return engine.BatchStateError(p.State)
	}
	// A changed or missing file masks the underlying history status.
	if row.Status == StatusChanged || row.Status == StatusOrphaned {
		return nil
	}
	if p.Direction == domain.DirectionUp && row.Status == StatusApplied ||
		p.Direction == domain.DirectionDown && row.Status == StatusRolledBack {
		return nil
	}
	return ErrBatchUnavailable
}
