package holgut

import (
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

func publicReport(report engine.Report) Report {
	return Report{
		InvocationID: report.InvocationID,
		RunID:        report.RunID,
		Planned:      publicMigrationSummaries(report.Planned),
		Applied:      publicMigrationSummaries(report.Applied),
		RolledBack:   publicMigrationSummaries(report.RolledBack),
	}
}

func publicMigrationSummaries(migrations []domain.Migration) []MigrationSummary {
	summaries := make([]MigrationSummary, 0, len(migrations))

	for _, migration := range migrations {
		summaries = append(summaries, publicMigrationSummary(migration))
	}

	return summaries
}

func publicMigrationSummary(migration domain.Migration) MigrationSummary {
	return MigrationSummary{
		Batched:       migration.Batch != nil,
		NoTransaction: migration.ConcurrentIndex != nil,
		Version:       migration.Version,
		Name:          migration.Name,
		Type:          MigrationType(migration.Type),
		Checksum:      migration.Checksum,
	}
}

func publicStatusRows(rows []domain.StatusRow) []StatusRow {
	publicRows := make([]StatusRow, 0, len(rows))

	for _, row := range rows {
		publicRows = append(publicRows, StatusRow{
			Conflict:     row.Conflict,
			Batch:        row.Batch,
			Checksum:     row.Checksum,
			LatestEvent:  row.LatestEvent,
			Version:      row.Version,
			Name:         row.Name,
			Status:       Status(row.Status),
			UpdatedAt:    row.UpdatedAt.UTC(),
			DurationMS:   row.DurationMS,
			ErrorMessage: row.ErrorMessage,
		})
	}

	return publicRows
}
