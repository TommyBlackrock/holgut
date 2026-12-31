package engine

import (
	"context"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// History describes one consistent read of the target and its applied versions.
type History struct {
	Database        string
	Schema          string
	SearchPath      []string
	HasHistory      bool
	UntrackedSchema bool
	Applied         []domain.VersionRecord
}

type Plan struct {
	History        History
	CurrentVersion string
	TargetVersion  string
	Pending        []domain.Migration
}

// Plan previews Up. The result is never cached or passed back to the executor.
func (e *Engine) Plan(ctx context.Context) (Plan, error) {
	migrations, err := e.source.All(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("load migrations: %w", err)
	}
	history, err := e.store.ReadHistory(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("read migration history: %w", err)
	}
	pending, err := checkedPlanUp(migrations, history.Applied)
	if err != nil && pending == nil {
		return Plan{}, err
	}

	plan := Plan{History: history, Pending: pending}
	for _, record := range history.Applied {
		plan.CurrentVersion = max(plan.CurrentVersion, record.Version)
	}
	plan.TargetVersion = plan.CurrentVersion
	if len(pending) != 0 {
		plan.TargetVersion = pending[len(pending)-1].Version
	}
	return plan, err
}

// Both the preview and the locked Up must reject the same plan. Retain the
// pending list on a safety failure so the caller can show all blocked steps.
func checkedPlanUp(migrations []domain.Migration, applied []domain.VersionRecord) ([]domain.Migration, error) {
	pending, err := planUp(migrations, applied)
	if err != nil {
		return nil, fmt.Errorf("plan migrations: %w", err)
	}
	for _, migration := range pending {
		if migration.UpBlocked != nil {
			return pending, migration.UpBlocked
		}
	}
	return pending, nil
}
