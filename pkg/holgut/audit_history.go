package holgut

import (
	"context"

	"github.com/TommyBlackrock/holgut/internal/audit"
)

const (
	DefaultAuditHistoryLimit = audit.DefaultHistoryLimit
	MaxAuditHistoryLimit     = audit.MaxHistoryLimit
)

var ErrInvalidAuditHistoryQuery = audit.ErrInvalidHistoryQuery

// AuditHistoryQuery supports exact run and version filters and an exclusive
// event ID cursor. Zero Limit uses DefaultAuditHistoryLimit.
type AuditHistoryQuery = audit.HistoryQuery

// AuditHistoryPage holds the newest matching events and an optional cursor.
type AuditHistoryPage = audit.HistoryPage

// AuditHistory reads the migration journal without loading migration files or
// acquiring the migration lock. It does not read the separate Batch journal.
func (m *Migrator) AuditHistory(ctx context.Context, q AuditHistoryQuery) (_ AuditHistoryPage, err error) {
	if m == nil || m.engine == nil {
		return AuditHistoryPage{}, ErrNilMigrator
	}
	ctx, finish := m.startReadTrace(ctx, "audit")
	defer func() { finish(err) }()
	return m.engine.AuditHistory(ctx, q)
}
