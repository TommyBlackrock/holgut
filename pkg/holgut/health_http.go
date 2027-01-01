package holgut

import (
	"encoding/json"
	"net/http"
	"time"
)

// HealthHandler serves GET /livez and GET /readyz. A nonpositive timeout
// selects DefaultHealthTimeout. At most one readiness check is active per
// handler; additional probes get a bounded, immediate 503 response.
func (m *Migrator) HealthHandler(timeout time.Duration) http.Handler {
	if timeout <= 0 {
		timeout = DefaultHealthTimeout
	}
	checking := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		writeHealthJSON(w, http.StatusOK, struct {
			Live bool `json:"live"`
		}{Live: true})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		select {
		case checking <- struct{}{}:
			defer func() { <-checking }()
		default:
			writeHealthJSON(w, http.StatusServiceUnavailable, HealthReport{Reasons: []string{"probe_busy"}})
			return
		}
		report := m.health(r.Context(), timeout)
		code := http.StatusServiceUnavailable
		if report.Ready {
			code = http.StatusOK
		}
		writeHealthJSON(w, code, report)
	})
	return mux
}

func writeHealthJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
