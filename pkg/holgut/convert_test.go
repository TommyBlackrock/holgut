package holgut

import (
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/engine"
)

func TestPlanStepRisk(t *testing.T) {
	for _, tc := range []struct {
		levels []string
		want   string
	}{
		{nil, "unknown"},
		{[]string{"low", "medium"}, "medium"},
		{[]string{"unknown", "medium"}, "unknown"},
		{[]string{"high", "unknown"}, "high"},
		{[]string{"high", "critical", "unknown"}, "critical"},
	} {
		var risks []OperationRisk
		for _, level := range tc.levels {
			risks = append(risks, OperationRisk{Level: level})
		}
		if got := stepRisk(risks); got != tc.want {
			t.Errorf("stepRisk(%v) = %q, want %q", tc.levels, got, tc.want)
		}
	}
}

func TestPublicReportConvertsEngineReport(t *testing.T) {
	report := engine.Report{
		Planned: []domain.Migration{
			{
				Version:  "20260701120001",
				Name:     "create_users",
				Type:     domain.MigrationTypeSQL,
				Checksum: "checksum-1",
			},
		},
		Applied: []domain.Migration{
			{
				Version:  "20260701120002",
				Name:     "create_posts",
				Type:     domain.MigrationTypeGo,
				Checksum: "checksum-2",
			},
		},
	}

	got := publicReport(report)

	if got.Planned[0].Type != MigrationTypeSQL {
		t.Fatalf("planned type = %q, want %q", got.Planned[0].Type, MigrationTypeSQL)
	}

	if got.Applied[0].Type != MigrationTypeGo {
		t.Fatalf("applied type = %q, want %q", got.Applied[0].Type, MigrationTypeGo)
	}
}

func TestPublicStatusRowsConvertsDomainRows(t *testing.T) {
	updatedAt := time.Date(2026, 7, 20, 12, 30, 0, 0, time.FixedZone("test", 5*60*60))

	got := publicStatusRows([]domain.StatusRow{
		{
			Version:      "20260701120001",
			Name:         "create_users",
			Status:       domain.StatusChanged,
			UpdatedAt:    updatedAt,
			DurationMS:   42,
			ErrorMessage: "checksum mismatch",
		},
	})

	if got[0].Status != StatusChanged {
		t.Fatalf("status = %q, want %q", got[0].Status, StatusChanged)
	}

	if got[0].UpdatedAt.Location() != time.UTC {
		t.Fatalf("updated at location = %v, want UTC", got[0].UpdatedAt.Location())
	}

	if got[0].ErrorMessage != "checksum mismatch" {
		t.Fatalf("error message = %q, want %q", got[0].ErrorMessage, "checksum mismatch")
	}
}
