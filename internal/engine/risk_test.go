package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestAssessPending(t *testing.T) {
	ref := domain.TableRef{Schema: "tenant", Table: "events"}
	for _, tc := range []struct {
		name        string
		rows, size  int64
		level, want string
	}{
		{"below", 999999, 1<<30 - 1, "medium", "medium"},
		{"rows", 1000000, 1, "medium", "high"},
		{"bytes", 10, 1 << 30, "high", "critical"},
		{"both", 1000000, 1 << 30, "medium", "high"},
		{"critical", 1000000, 1 << 30, "critical", "critical"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			risks := []domain.OperationRisk{{TableRef: domain.TableRef{Table: "events"}, Level: tc.level, Operation: "UPDATE"}}
			pending := []domain.Migration{{UpRisks: risks}, {UpRisks: risks}}
			calls := 0
			h := History{Schema: "tenant", SearchPath: []string{"tenant"}}
			err := assessPending(pending, h, func(refs []domain.TableRef) (map[domain.TableRef]domain.TableStats, error) {
				calls++
				if len(refs) != 1 || refs[0] != ref {
					t.Fatalf("lookup: %+v", refs)
				}
				return map[domain.TableRef]domain.TableStats{ref: {Kind: "table", State: "estimated", Bytes: &tc.size, Rows: &tc.rows}}, nil
			})
			if err != nil || calls != 1 || risks[0].Schema != "" || risks[0].Level != tc.level {
				t.Fatalf("calls=%d source=%+v err=%v", calls, risks, err)
			}
			for _, m := range pending {
				if r := m.UpRisks[0]; r.Level != tc.want || r.Schema != "tenant" || r.Statistics != "estimated" {
					t.Errorf("risk=%+v", r)
				}
			}
		})
	}
}

func TestAssessPendingDependencies(t *testing.T) {
	ref := domain.TableRef{Schema: "app", Table: "orders"}
	deps := []domain.Dependency{{Kind: "view", Schema: "app", Name: "open_orders"}}
	source := []domain.OperationRisk{
		{TableRef: ref, Operation: "ALTER TABLE", Level: "medium", Recommendation: "Review backups."},
		{TableRef: ref, Operation: "DROP TABLE", Level: "critical", Recommendation: "Review backups"},
		{TableRef: ref, Operation: "CREATE TABLE", Level: "low"},
	}
	pending := []domain.Migration{{UpRisks: source}}
	err := assessPending(pending, History{}, func(refs []domain.TableRef) (map[domain.TableRef]domain.TableStats, error) {
		if len(refs) != 1 || refs[0] != ref {
			t.Fatalf("lookup: %+v", refs)
		}
		return map[domain.TableRef]domain.TableStats{ref: {
			Kind: "table", State: "unknown", Dependencies: deps, DependenciesPartial: true,
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := pending[0].UpRisks
	for i, r := range got[:2] {
		if !r.DependenciesPartial || len(r.Dependencies) != 1 || r.Dependencies[0] != deps[0] ||
			r.Level != source[i].Level || !strings.HasPrefix(r.Recommendation, "Review backups. Some dependencies") ||
			source[i].Dependencies != nil {
			t.Fatalf("risk %d: %+v", i, r)
		}
	}
	got[0].Dependencies[0].Name = "edited"
	if got[1].Dependencies[0].Name != "open_orders" || deps[0].Name != "open_orders" || got[2].Dependencies != nil {
		t.Fatalf("shared dependencies or preview of new table: %+v", got)
	}
}

func TestPreviewCatalogFailureReturnsNoPlan(t *testing.T) {
	rec := &callRecorder{}
	lookupErr := errors.New("catalog unavailable")
	store := &fakeStore{recorder: rec, lookup: func([]domain.TableRef) (map[domain.TableRef]domain.TableStats, error) {
		return nil, lookupErr
	}}
	src := &fakeSource{recorder: rec, migrations: []domain.Migration{{Version: "20260101000000", UpRisks: []domain.OperationRisk{{TableRef: domain.TableRef{Schema: "app", Table: "items"}}}}}}
	plan, err := New(src, store, nil).Plan(context.Background())
	if !errors.Is(err, lookupErr) || plan.Pending != nil {
		t.Fatalf("partial plan: %+v, %v", plan, err)
	}
}
