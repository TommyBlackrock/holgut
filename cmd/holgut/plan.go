package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/config"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func (a app) runPlan(ctx context.Context, m migrator, command, format string, strict bool, exceptions []config.SafetyException) int {
	preview := m.Plan
	label := "plan"
	if command == "preflight" {
		preview = m.Preflight
		label = command
	}
	plan, err := preview(ctx)
	if err != nil && !errors.Is(err, holgut.ErrTransactionControl) &&
		!errors.Is(err, holgut.ErrRequiresNoTransaction) && plan.Preflight == nil {
		a.databaseError(label+" failed", err)
		return exitError
	}

	hasWarnings := plan.UntrackedSchema
	for i := range plan.Pending {
		step := &plan.Pending[i]
		step.Findings = slices.DeleteFunc(step.Findings, func(f holgut.PlanFinding) bool {
			return f.Severity == "warn" && acknowledged(exceptions, f.Path, f.Direction, f.Code)
		})
		for _, f := range step.Findings {
			if f.Severity == "warn" {
				hasWarnings = true
			}
		}
	}
	if writeErr := writePlan(a.stdout, format, plan); writeErr != nil {
		writef(a.stderr, "write %s: %v\n", label, writeErr)
		return exitError
	}
	if err != nil || strict && hasWarnings {
		return exitError
	}
	return exitSuccess
}

func writePlan(w io.Writer, format string, plan holgut.Plan) error {
	if format == "json" {
		return json.NewEncoder(w).Encode(plan)
	}

	// bufio retains the first write error and returns it from Flush.
	out := bufio.NewWriter(w)
	writef(out, "database: %s, schema: %s, search_path: %s\n",
		plan.Database, plan.Schema, strings.Join(plan.SearchPath, ", "))
	if !plan.HasHistory {
		writeln(out, "migration history: absent")
	}
	if check := plan.Preflight; check != nil {
		writef(out, "role: %s, history write issues: %d\n", check.Role, len(check.WriteIssues))
		for _, issue := range check.WriteIssues {
			writef(out, "error: %s\n", issue)
		}
	}
	if plan.UntrackedSchema {
		writeln(out, "warn: target schema contains objects but no migration history; no baseline assumed")
	}
	writef(out, "current: %s, target: %s, pending: %d\n",
		versionLabel(plan.CurrentVersion), versionLabel(plan.TargetVersion), len(plan.Pending))
	for _, step := range plan.Pending {
		writef(out, "up %s %s (%s) %s\n", step.Version, step.Name, step.Type, step.Checksum)
		writef(out, "  risk: %s\n", step.RiskLevel)
		for _, r := range step.Risks {
			writef(out, "  line %d: %s [%s]", r.Line, r.Operation, r.Level)
			if r.Schema != "" {
				writef(out, " schema=%q", r.Schema)
			}
			if r.Table != "" {
				writef(out, " table=%q", r.Table)
			}
			if r.IndexName != "" {
				writef(out, " index=%q", r.IndexName)
			}
			if r.Guard != "" {
				writef(out, " guard=%q", r.Guard)
			}
			writef(out, " lock=%s rewrite=%s statistics=%s estimated_bytes=%s estimated_rows=%s\n",
				r.Lock, r.Rewrite, r.Statistics, estimateLabel(r.EstimatedBytes), estimateLabel(r.EstimatedRows))
			if c := r.ObjectCheck; c != nil {
				source := ""
				if c.Planned {
					source = " (planned)"
				}
				writef(out, "    object: %s%s: %s\n", c.Status, source, c.Message)
			}
			writeDependencies(out, r)
			writef(out, "    %s\n", r.Recommendation)
		}
		if step.NoTransaction {
			writeln(out, "  NoTransaction: concurrent index DDL commits separately from history")
		}
		if step.Batched {
			writeln(out, "  Batch: data and cursor commit together per portion")
		}
		if len(step.RequiresBatch) > 0 {
			writef(out, "  requires batch: %s\n", strings.Join(step.RequiresBatch, ", "))
		}
		for _, f := range step.Findings {
			writef(out, "  %s:%d:%d: %s %s [%s]: %s\n",
				f.Path, f.Line, f.Column, f.Severity, f.Code, f.Direction, f.Message)
		}
	}
	return out.Flush()
}

func writeDependencies(out io.Writer, risk holgut.OperationRisk) {
	if risk.Dependencies == nil {
		if risk.Table != "" && risk.Operation != "CREATE TABLE" {
			writeln(out, "    dependencies: not checked")
		}
		return
	}
	suffix := ""
	if risk.DependenciesPartial {
		suffix = " visible (partial)"
	}
	writef(out, "    dependencies: %d%s\n", len(risk.Dependencies), suffix)
	for _, dep := range risk.Dependencies {
		writef(out, "      %s schema=%q name=%q", dep.Kind, dep.Schema, dep.Name)
		if dep.Constraint != "" {
			writef(out, " constraint=%q", dep.Constraint)
		}
		writeln(out)
	}
}

func estimateLabel(value *int64) string {
	if value == nil {
		return "unknown"
	}
	return strconv.FormatInt(*value, 10)
}

func versionLabel(version string) string {
	if version == "" {
		return "none"
	}
	return version
}
