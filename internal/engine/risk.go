package engine

import (
	"fmt"
	"slices"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func assessPending(pending []domain.Migration, lookup TableLookup) error {
	var refs []domain.TableRef
	seen := make(map[domain.TableRef]bool)
	for _, m := range pending {
		for _, r := range m.UpRisks {
			if r.Table != "" && r.Operation != "CREATE TABLE" && !seen[r.TableRef] {
				seen[r.TableRef] = true
				refs = append(refs, r.TableRef)
			}
		}
	}
	var stats map[domain.TableRef]domain.TableStats
	if len(refs) > 0 {
		var err error
		stats, err = lookup(refs)
		if err != nil {
			return fmt.Errorf("assess pending tables: %w", err)
		}
	}
	for i := range pending {
		m := &pending[i]
		// The plan owns its estimates; never modify slices held by a Source.
		m.UpRisks = slices.Clone(m.UpRisks)
		for j := range m.UpRisks {
			r := &m.UpRisks[j]
			if r.Table == "" || r.Operation == "CREATE TABLE" {
				continue
			}
			s, ok := stats[r.TableRef]
			if !ok {
				r.Statistics = "not_visible"
				continue
			}
			r.Schema, r.Statistics = s.Schema, s.State
			r.EstimatedBytes, r.EstimatedRows = s.Bytes, s.Rows
			// Advisory thresholds, not a prediction of execution time.
			if s.Bytes != nil && *s.Bytes >= 1<<30 || s.Rows != nil && *s.Rows >= 1_000_000 {
				switch r.Level {
				case "medium":
					r.Level = "high"
				case "high":
					r.Level = "critical"
				}
				r.Recommendation += " Large table: rehearse with representative data and monitor lock waits."
			}
		}
	}
	return nil
}
