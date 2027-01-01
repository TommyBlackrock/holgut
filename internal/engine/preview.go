package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

var ErrPreflight = errors.New("migration target failed preflight")

// TargetError describes an assertion, never a driver error or connection string.
type TargetError struct {
	Kind, Expected, Actual string
}

func (e *TargetError) Error() string {
	return fmt.Sprintf("%s: expected %s %q, got %q", ErrPreflight, e.Kind, e.Expected, e.Actual)
}

func (*TargetError) Unwrap() error { return ErrPreflight }

// History describes one consistent read of the target and all recorded versions.
type History struct {
	HasBatches       bool
	CanCreate        bool
	BatchUnavailable bool
	Checkpoints      map[string]domain.Checkpoint
	Database         string
	Schema           string
	Role             string
	Host             string
	HasEvents        bool
	HasEventMode     bool
	CanReadEvents    bool
	CanUpgradeEvents bool
	ValidEvents      bool
	SearchPath       []string
	HasHistory       bool
	UntrackedSchema  bool
	WriteIssues      []string
	Records          []domain.VersionRecord
}

// CheckWrite is deliberately separate: read-only clients may still preview Up.
func (h History) CheckWrite() error {
	if len(h.WriteIssues) == 0 {
		return nil
	}
	return fmt.Errorf("%w: role %q, schema %q: %s", ErrPreflight, h.Role, h.Schema, strings.Join(h.WriteIssues, "; "))
}

type Plan struct {
	History        History
	CurrentVersion string
	TargetVersion  string
	Pending        []domain.Migration
}

// TableLookup reads fully qualified names (including absent ones) inside WithPreview.
type TableLookup func([]domain.TableRef) (map[domain.TableRef]domain.TableStats, error)

// Plan previews Up. The result is never cached or passed back to the executor.
func (e *Engine) Plan(ctx context.Context) (Plan, error) {
	load := e.source.All
	// SQL sources can collect statement metadata in the normal parse pass.
	// Other sources need not implement static analysis (notably Go callbacks).
	if src, ok := e.source.(interface {
		AllForPlan(context.Context) ([]domain.Migration, error)
	}); ok {
		load = src.AllForPlan
	}
	migrations, err := load(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("load migrations: %w", err)
	}
	var plan Plan
	var blocked error
	err = e.store.WithPreview(ctx, func(history History, lookup TableLookup) error {
		plan, blocked = buildPlan(migrations, history)
		if plan.Pending == nil {
			return nil
		}
		return assessPending(plan.Pending, history, lookup)
	})
	if err != nil {
		return Plan{}, fmt.Errorf("read migration history: %w", err)
	}
	return plan, blocked
}

func buildPlan(migrations []domain.Migration, history History) (Plan, error) {
	pending, err := checkedPlanUp(migrations, history.Records)
	if err != nil && pending == nil {
		return Plan{}, err
	}

	plan := Plan{History: history, Pending: pending}
	if batchErr := checkBatches(migrations, history.Records, history.Checkpoints, ""); batchErr != nil {
		return Plan{}, batchErr
	}
	if !history.HasBatches && !history.CanCreate {
		for _, m := range pending {
			if m.Batch != nil {
				plan.History.WriteIssues = append(plan.History.WriteIssues, "missing CREATE on schema for batch metadata")
				break
			}
		}
	}
	if history.HasEvents && !history.HasEventMode && !history.CanUpgradeEvents {
		for _, m := range pending {
			if m.ConcurrentIndex != nil {
				plan.History.WriteIssues = append(plan.History.WriteIssues, "upgrade the A5 migration events table as owner before NoTransaction")
				break
			}
		}
	}
	for _, record := range history.Records {
		if record.Status == domain.StatusApplied {
			plan.CurrentVersion = max(plan.CurrentVersion, record.Version)
		}
	}
	plan.TargetVersion = plan.CurrentVersion
	if len(pending) != 0 {
		plan.TargetVersion = pending[len(pending)-1].Version
	}
	return plan, err
}

// Both the preview and the locked Up must reject the same plan. Retain the
// pending list on a safety failure so the caller can show all blocked steps.
func checkedPlanUp(migrations []domain.Migration, records []domain.VersionRecord) ([]domain.Migration, error) {
	pending, err := planUp(migrations, records)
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
