package holgut

import (
	"context"
	"errors"
	"slices"
	"time"
)

const DefaultHealthTimeout = 2 * time.Second

// HealthReport describes one readiness check. A healthy database connection
// alone is not enough: the migration directory and history must agree.
type HealthReport struct {
	Ready           bool     `json:"ready"`
	Connected       bool     `json:"database_connected"`
	CurrentVersion  string   `json:"current_version"`
	ExpectedVersion string   `json:"expected_version"`
	Reasons         []string `json:"reasons"`
}

// Health checks the local migrations and one read-only database snapshot.
// Unready states are reported as fixed reason codes, never raw errors.
func (m *Migrator) Health(ctx context.Context) HealthReport {
	return m.health(ctx, DefaultHealthTimeout)
}

func (m *Migrator) health(ctx context.Context, timeout time.Duration) (report HealthReport) {
	report.Reasons = []string{}
	if m == nil || m.engine == nil {
		report.Reasons = append(report.Reasons, "unconfigured")
		return report
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ctx, finish := m.startReadTrace(ctx, "health")
	var probeErr error
	defer func() { finish(probeErr) }()
	s, err := m.engine.HealthSnapshot(ctx)
	if err == nil {
		err = ctx.Err()
	}
	report.Connected = s.Connected
	report.CurrentVersion, report.ExpectedVersion = healthVersion(s.CurrentVersion), healthVersion(s.ExpectedVersion)
	if err != nil {
		probeErr = err
		reason := "history_unreadable"
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
			reason = "timeout"
		case errors.Is(err, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
			reason = "canceled"
		case s.HistoryRead:
			reason = "migration_source_unreadable"
		case !s.Connected:
			reason = "database_unavailable"
		case errors.Is(err, ErrPreflight):
			reason = "target_unavailable"
		case errors.Is(err, ErrBatchUnavailable):
			reason = "batch_incomplete"
		}
		report.Reasons = append(report.Reasons, reason)
		return report
	}
	checkErr := CheckStatus(publicStatusRows(s.Rows))
	probeErr = checkErr
	for _, reason := range []struct {
		err  error
		code string
	}{
		{ErrFailedMigration, "failed_migration"},
		{ErrChangedMigration, "changed_migration"},
		{ErrOrphanedMigration, "orphaned_migration"},
		{ErrOutOfOrderMigration, "out_of_order_migration"},
		{ErrRecoveryRequired, "recovery_required"},
		{ErrBatchPaused, "batch_incomplete"},
		{ErrBatchFailed, "batch_incomplete"},
		{ErrBatchCancelled, "batch_incomplete"},
		{ErrBatchRunning, "batch_incomplete"},
		{ErrBatchUnavailable, "batch_incomplete"},
		{ErrInvalidStatus, "invalid_history_status"},
	} {
		if errors.Is(checkErr, reason.err) && !slices.Contains(report.Reasons, reason.code) {
			report.Reasons = append(report.Reasons, reason.code)
		}
	}
	if (checkErr != nil && len(report.Reasons) == 0) || report.CurrentVersion != s.CurrentVersion || report.ExpectedVersion != s.ExpectedVersion {
		report.Reasons = append(report.Reasons, "invalid_history_status")
	}
	if s.UntrackedSchema {
		report.Reasons = append(report.Reasons, "untracked_schema")
	}
	if s.CurrentVersion != s.ExpectedVersion {
		report.Reasons = append(report.Reasons, "version_mismatch")
	}
	report.Ready = len(report.Reasons) == 0
	return report
}

func healthVersion(version string) string {
	if len(version) == 14 {
		for _, digit := range version {
			if digit < '0' || digit > '9' {
				return ""
			}
		}
		return version
	}
	return ""
}
