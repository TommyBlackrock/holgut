package engine

import (
	"context"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

type HealthSnapshot struct {
	Connected, HistoryRead, UntrackedSchema bool
	CurrentVersion, ExpectedVersion         string
	Rows                                    []domain.StatusRow
}

func (e *Engine) HealthSnapshot(ctx context.Context) (HealthSnapshot, error) {
	history, records, events, err := e.store.StatusWithEvents(ctx)
	s := HealthSnapshot{
		Connected: err == nil || history.Database != "", HistoryRead: err == nil,
		UntrackedSchema: history.UntrackedSchema,
	}
	if err != nil {
		return s, err
	}
	for _, r := range records {
		if r.Status == domain.StatusApplied {
			s.CurrentVersion = max(s.CurrentVersion, r.Version)
		}
	}
	migrations, err := e.source.All(ctx)
	if err != nil {
		return s, err
	}
	for _, m := range migrations {
		s.ExpectedVersion = max(s.ExpectedVersion, m.Version)
	}
	s.Rows = statusRows(migrations, records, events)
	return s, nil
}
