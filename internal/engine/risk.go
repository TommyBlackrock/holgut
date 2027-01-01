package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func assessPending(pending []domain.Migration, history History, lookup TableLookup) error {
	refs := previewNames(pending, history)
	var stats map[domain.TableRef]domain.TableStats
	if len(refs) > 0 {
		var err error
		stats, err = lookup(refs)
		if err != nil {
			return fmt.Errorf("assess pending tables: %w", err)
		}
	}
	objects := newPreviewObjects(stats)
	for i := range pending {
		m := &pending[i]
		// The plan owns its estimates; never modify slices held by a Source.
		m.UpRisks = slices.Clone(m.UpRisks)
		for j := range m.UpRisks {
			r := &m.UpRisks[j]
			if r.Table == "" {
				continue
			}
			ref, s, planned := objects.resolve(*r, history)
			r.Schema = ref.Schema
			r.ObjectCheck = objects.check(*r, s, planned)
			if r.Operation == "CREATE TABLE" {
				continue
			}
			r.Statistics = s.State
			r.EstimatedBytes, r.EstimatedRows = s.Bytes, s.Rows
			r.Dependencies = slices.Clone(s.Dependencies)
			r.DependenciesPartial = s.DependenciesPartial
			if r.DependenciesPartial {
				appendAdvice(r, "Some dependencies are hidden. Review with a role that has schema access.")
			}
			if len(r.Dependencies) != 0 {
				switch r.Operation {
				case "DROP TABLE", "ALTER TABLE":
					appendAdvice(r, "Check affected columns and dependent objects before changing the schema.")
				case "TRUNCATE", "DELETE", "UPDATE":
					appendAdvice(r, "Review foreign key actions and downstream data consumers.")
				}
			}
			// Advisory thresholds, not a prediction of execution time.
			if s.Bytes != nil && *s.Bytes >= 1<<30 || s.Rows != nil && *s.Rows >= 1_000_000 {
				switch r.Level {
				case "medium":
					r.Level = "high"
				case "high":
					r.Level = "critical"
				}
				appendAdvice(r, "Large table: rehearse with representative data and monitor lock waits.")
			}
		}
	}
	return nil
}

func appendAdvice(r *domain.OperationRisk, advice string) {
	if r.Recommendation != "" {
		r.Recommendation = strings.TrimSuffix(r.Recommendation, ".") + ". "
	}
	r.Recommendation += advice
}
