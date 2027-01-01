package engine

import (
	"context"

	"github.com/TommyBlackrock/holgut/internal/audit"
)

func (e *Engine) AuditHistory(ctx context.Context, q audit.HistoryQuery) (audit.HistoryPage, error) {
	if err := q.Validate(); err != nil {
		return audit.HistoryPage{}, err
	}
	return e.store.AuditHistory(ctx, q)
}
