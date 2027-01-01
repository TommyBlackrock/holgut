package holgut

import (
	"bytes"
	"net/http"

	"github.com/TommyBlackrock/holgut/internal/metrics"
)

// Metrics collects process-local results from migrators configured with
// Options.Metrics. The zero value is ready for use. Do not copy after use.
type Metrics struct {
	registry metrics.Registry
}

// Handler returns a Prometheus text endpoint. Mount it at /metrics on a
// server you manage. It does not query PostgreSQL. Only GET is supported.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body bytes.Buffer
		if err := m.registry.WritePrometheus(&body); err != nil {
			http.Error(w, "cannot encode metrics", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body.Bytes())
	})
}
