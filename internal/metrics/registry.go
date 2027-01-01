// Package metrics records process-local migration metrics.
package metrics

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// Finite upper bounds, in seconds, for the classic histogram.
var bounds = [...]float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300, 1800, 3600}

type histogram struct {
	buckets [len(bounds)]uint64
	count   uint64
	sum     float64
}

func (h *histogram) observe(seconds float64) {
	for i, bound := range bounds {
		if seconds <= bound {
			h.buckets[i]++
		}
	}
	h.count++
	h.sum += seconds
}

type snapshot struct {
	up, down                        histogram
	locks                           int64
	webhookDelivered, webhookFailed uint64
}

// Registry has no global state. Its zero value is ready for use.
type Registry struct {
	mu sync.Mutex
	s  snapshot
}

func (r *Registry) LockAcquired() {
	r.mu.Lock()
	r.s.locks++
	r.mu.Unlock()
}

func (r *Registry) LockReleased() {
	r.mu.Lock()
	r.s.locks--
	r.mu.Unlock()
}

func (r *Registry) CommittedUp(elapsed time.Duration) {
	r.mu.Lock()
	r.s.up.observe(elapsed.Seconds())
	r.mu.Unlock()
}

func (r *Registry) CommittedDown(elapsed time.Duration) {
	r.mu.Lock()
	r.s.down.observe(elapsed.Seconds())
	r.mu.Unlock()
}

func (r *Registry) WebhookCompleted(delivered bool) {
	r.mu.Lock()
	if delivered {
		r.s.webhookDelivered++
	} else {
		r.s.webhookFailed++
	}
	r.mu.Unlock()
}

// WritePrometheus exports a consistent snapshot without holding a lock during I/O.
func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.Lock()
	s := r.s
	r.mu.Unlock()

	const header = `# HELP holgut_migrations_applied_total Confirmed Up steps.
# TYPE holgut_migrations_applied_total counter
holgut_migrations_applied_total %d
# HELP holgut_migrations_rolled_back_total Confirmed Down steps.
# TYPE holgut_migrations_rolled_back_total counter
holgut_migrations_rolled_back_total %d
# HELP holgut_active_advisory_locks Acquired advisory locks whose cleanup is still pending in this process.
# TYPE holgut_active_advisory_locks gauge
holgut_active_advisory_locks %d
# HELP holgut_webhook_deliveries_total Final webhook outcomes after retries.
# TYPE holgut_webhook_deliveries_total counter
holgut_webhook_deliveries_total{outcome="delivered"} %d
holgut_webhook_deliveries_total{outcome="failed"} %d
# HELP holgut_migration_duration_seconds Time to confirm a migration step, in seconds.
# TYPE holgut_migration_duration_seconds histogram
`
	if _, err := fmt.Fprintf(w, header, s.up.count, s.down.count, s.locks, s.webhookDelivered, s.webhookFailed); err != nil {
		return err
	}
	if err := s.up.write(w, "up"); err != nil {
		return err
	}
	return s.down.write(w, "down")
}

func (h histogram) write(w io.Writer, direction string) error {
	const metric = "holgut_migration_duration_seconds"
	for i, bound := range bounds {
		if _, err := fmt.Fprintf(w, "%s_bucket{direction=%q,le=%q} %d\n",
			metric, direction, fmt.Sprint(bound), h.buckets[i]); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "%s_bucket{direction=%q,le=\"+Inf\"} %d\n"+
		"%s_sum{direction=%q} %g\n%s_count{direction=%q} %d\n",
		metric, direction, h.count, metric, direction, h.sum, metric, direction, h.count)
	return err
}
