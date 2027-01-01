package engine

import (
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestObjectProjectionDoesNotReuseCatalogData(t *testing.T) {
	h := History{Schema: "app", SearchPath: []string{"pg_catalog", "app"}}
	table := domain.TableRef{Schema: "app", Table: "items"}
	index := domain.TableRef{Schema: "app", Table: "idx"}
	rows := int64(2_000_000)
	stats := map[domain.TableRef]domain.TableStats{
		table: {Kind: "table", State: "estimated", Rows: &rows, Dependencies: []domain.Dependency{{Kind: "view"}}},
		index: {Kind: "index", IndexTable: "items"},
	}
	source := []domain.OperationRisk{
		{TableRef: table, Operation: "DROP TABLE"},
		{TableRef: table, Operation: "ALTER TABLE"},
		{TableRef: table, Operation: "CREATE TABLE"},
		{TableRef: table, Operation: "CREATE INDEX", IndexName: "idx", Level: "high"},
		{TableRef: index, Operation: "CREATE TABLE"},
		{TableRef: table, Operation: "CREATE INDEX CONCURRENTLY", IndexName: "idx"},
		{TableRef: table, Operation: "CREATE TABLE", Guard: "IF NOT EXISTS"},
	}
	for range 2 {
		pending := []domain.Migration{{UpRisks: source}}
		err := assessPending(pending, h, func(refs []domain.TableRef) (map[domain.TableRef]domain.TableStats, error) {
			if len(refs) != 2 {
				t.Fatalf("expected one lookup per distinct name: %v", refs)
			}
			return stats, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		rs := pending[0].UpRisks
		for i, want := range []string{"present", "missing", "available", "available", "name_taken", "name_taken", "guarded"} {
			c := rs[i].ObjectCheck
			if c == nil || c.Status != want || c.Planned != (i > 0) || source[i].ObjectCheck != nil {
				t.Fatalf("operation %d: got %+v, want %s", i, c, want)
			}
		}
		if rs[0].EstimatedRows == nil || len(rs[0].Dependencies) != 1 || rs[3].EstimatedRows != nil ||
			rs[3].Dependencies != nil || rs[3].Level != "high" || rs[3].Statistics != "planned" {
			t.Fatal("statistics or dependencies leaked across DROP and CREATE")
		}
	}
}

func TestObjectCheckPermissionsAndGuards(t *testing.T) {
	for _, tc := range []struct {
		op, guard string
		stats     domain.TableStats
		want      string
	}{
		{"CREATE TABLE", "", domain.TableStats{NoUsage: true}, "unknown"},
		{"CREATE TABLE", "IF NOT EXISTS", domain.TableStats{NoCreate: true}, "permission_denied"},
		{"ALTER TABLE", "IF EXISTS", domain.TableStats{NoUsage: true}, "permission_denied"},
		{"DROP TABLE", "IF EXISTS", domain.TableStats{MissingSchema: true}, "guarded"},
		{"DROP TABLE", "", domain.TableStats{Kind: "table", NotOwner: true, OwnsSchema: true}, "present"},
		{"ALTER TABLE", "", domain.TableStats{Kind: "table", NotOwner: true, OwnsSchema: true}, "permission_denied"},
		{"CREATE INDEX", "IF NOT EXISTS", domain.TableStats{Kind: "table", NoCreate: true}, "permission_denied"},
		{"CREATE INDEX", "", domain.TableStats{Kind: "materialized_view"}, "present"},
		{"CREATE INDEX", "", domain.TableStats{Kind: "other"}, "wrong_kind"},
	} {
		r := domain.OperationRisk{Operation: tc.op, Guard: tc.guard}
		c := newPreviewObjects(nil).check(r, tc.stats, false)
		if c == nil || c.Status != tc.want || c.Message == "" {
			t.Errorf("%+v: got %+v", tc, c)
		}
	}
}
