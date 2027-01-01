package holgut

import (
	"context"
	"errors"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

// Plan is a read-only snapshot, not an executable or cached migration plan.
type Plan struct {
	Database        string           `json:"database"`
	Schema          string           `json:"schema"`
	SearchPath      []string         `json:"search_path"`
	HasHistory      bool             `json:"has_history"`
	UntrackedSchema bool             `json:"untracked_schema"`
	CurrentVersion  string           `json:"current_version"`
	TargetVersion   string           `json:"target_version"`
	Pending         []PlanStep       `json:"pending"`
	Preflight       *PreflightReport `json:"preflight,omitempty"`
}

// PreflightReport checks Holgut's history requirements, not arbitrary migration SQL.
type PreflightReport struct {
	Role        string   `json:"role"`
	WriteIssues []string `json:"write_issues"`
}

// PlanStep describes a pending migration without the SQL body or Go callback.
type PlanStep struct {
	RiskLevel     string          `json:"risk_level"`
	Risks         []OperationRisk `json:"risks"`
	Batched       bool            `json:"batched,omitempty"`
	RequiresBatch []string        `json:"requires_batch,omitempty"`
	NoTransaction bool            `json:"no_transaction,omitempty"`
	Version       string          `json:"version"`
	Name          string          `json:"name"`
	Type          MigrationType   `json:"type"`
	Checksum      string          `json:"checksum"`
	Findings      []PlanFinding   `json:"findings"`
}

// OperationRisk describes one direct Up target using pre-migration statistics.
// EstimatedBytes excludes indexes and TOAST. Nil estimates mean unknown.
// Nil Dependencies means the target was not checked. DependenciesPartial
// indicates that schema permissions hide some objects from this role.
type OperationRisk = domain.OperationRisk

// ObjectCheck describes a pending DDL target. Planned means the result
// depends on an earlier statement in the preview, not only the catalog.
type ObjectCheck = domain.ObjectCheck

// Dependency describes an incoming foreign key, view or materialized view.
// For foreign keys, Name is the referencing table, not the constraint.
type Dependency = domain.Dependency

// Unknown coverage must not hide an identified high-risk operation.
func stepRisk(risks []OperationRisk) string {
	if len(risks) == 0 {
		return "unknown"
	}
	rank := map[string]int{"low": 1, "medium": 2, "unknown": 3, "high": 4, "critical": 5}
	level := "low"
	for _, r := range risks {
		if rank[r.Level] > rank[level] {
			level = r.Level
		}
	}
	return level
}

// PlanFinding describes a safety check in a pending Up section.
type PlanFinding struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	Code      string `json:"code"`
	Severity  string `json:"severity"`
	Direction string `json:"direction"`
	Message   string `json:"message"`
}

// Plan previews Up without executing migrations or creating history. If a
// transaction-control statement blocks execution, the plan accompanies the error.
func (m *Migrator) Plan(ctx context.Context) (Plan, error) {
	return m.preview(ctx, false)
}

// Preflight previews Up and checks the current role's ability to maintain
// migration history without attempting writes. A readable plan accompanies
// ErrPreflight when the read succeeded but the write checks failed.
func (m *Migrator) Preflight(ctx context.Context) (Plan, error) {
	return m.preview(ctx, true)
}

func (m *Migrator) preview(ctx context.Context, preflight bool) (_ Plan, err error) {
	if m == nil || m.engine == nil {
		return Plan{}, ErrNilMigrator
	}
	command := "plan"
	if preflight {
		command = "preflight"
	}
	ctx, finish := m.startReadTrace(ctx, command)
	defer func() { finish(err) }()
	plan, err := m.engine.Plan(ctx)
	if err != nil && plan.Pending == nil {
		return Plan{}, err
	}
	result := publicPlan(plan)
	if preflight {
		result.Preflight = &PreflightReport{
			Role:        plan.History.Role,
			WriteIssues: append([]string{}, plan.History.WriteIssues...),
		}
		if writeErr := plan.History.CheckWrite(); writeErr != nil {
			err = errors.Join(err, writeErr)
		}
	}
	return result, err
}

func publicPlan(p engine.Plan) Plan {
	plan := Plan{
		Database: p.History.Database, Schema: p.History.Schema, SearchPath: p.History.SearchPath,
		HasHistory: p.History.HasHistory, UntrackedSchema: p.History.UntrackedSchema,
		CurrentVersion: p.CurrentVersion, TargetVersion: p.TargetVersion,
		Pending: make([]PlanStep, 0, len(p.Pending)),
	}
	for _, m := range p.Pending {
		step := PlanStep{
			RiskLevel: stepRisk(m.UpRisks), Risks: m.UpRisks,
			Batched: m.Batch != nil, RequiresBatch: m.RequiresBatch,
			NoTransaction: m.ConcurrentIndex != nil,
			Version:       m.Version, Name: m.Name, Type: MigrationType(m.Type), Checksum: m.Checksum,
			Findings: make([]PlanFinding, 0, len(m.UpFindings)),
		}
		if step.Risks == nil {
			step.Risks = []OperationRisk{}
		}
		for _, f := range m.UpFindings {
			step.Findings = append(step.Findings, PlanFinding{
				Path: f.Path, Line: f.Line, Column: f.Column, Direction: "up",
				Code: f.Code, Severity: f.Severity, Message: f.Message,
			})
		}
		plan.Pending = append(plan.Pending, step)
	}
	return plan
}
