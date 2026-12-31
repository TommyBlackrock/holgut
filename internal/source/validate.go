package source

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// Finding describes a structural or safety problem without quoting SQL contents.
type Finding struct {
	Path      string           `json:"path"`
	Line      int              `json:"line"`
	Column    int              `json:"column"`
	Code      string           `json:"code"`
	Severity  string           `json:"severity"`
	Direction domain.Direction `json:"direction,omitempty"`
	Message   string           `json:"message"`
	cause     error
}

func (f Finding) Error() string {
	direction := ""
	if f.Direction != "" {
		direction = " [" + string(f.Direction) + "]"
	}
	return fmt.Sprintf("%s:%d:%d: %s %s%s: %s", f.Path, f.Line, f.Column, f.Severity, f.Code, direction, f.Message)
}

func (f Finding) Unwrap() error { return f.cause }

// ValidationReport contains all findings in presentation order. Strict mode
// changes only the exit policy, never the severity of a finding.
type ValidationReport struct {
	Files    int       `json:"files"`
	Errors   int       `json:"errors"`
	Warnings int       `json:"warnings"`
	Findings []Finding `json:"findings"`
}

// Validate checks SQL migrations without requiring a database or retaining
// the SQL bodies of previously inspected files.
func (s *SQLSource) Validate(ctx context.Context) (ValidationReport, error) {
	report := ValidationReport{Findings: []Finding{}}
	err := s.walk(ctx, false, func(file sqlFile) error {
		report.Files++
		report.Findings = append(report.Findings, file.problems...)
		return nil
	})
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return ValidationReport{}, err
	case err != nil:
		report.Findings = append(report.Findings, Finding{
			Path: s.dir, Line: 1, Column: 1, Code: "HG_READ_DIR", Severity: "error",
			Message: "cannot read migrations directory", cause: err,
		})
	case report.Files == 0:
		report.Findings = append(report.Findings, Finding{
			Path: s.dir, Line: 1, Column: 1, Code: "HG_NO_FILES", Severity: "warn",
			Message: "no .sql migration files found",
		})
	}

	slices.SortFunc(report.Findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Column, b.Column), cmp.Compare(a.Code, b.Code))
	})
	for _, f := range report.Findings {
		switch f.Severity {
		case "error":
			report.Errors++
		case "warn":
			report.Warnings++
		}
	}
	return report, nil
}
