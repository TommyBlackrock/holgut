package holgut

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type waitingConnector struct{ started chan struct{} }

func (c waitingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	close(c.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (c waitingConnector) Driver() driver.Driver { return nil }

func TestHealthOneCheckAndIndependentLiveness(t *testing.T) {
	started := make(chan struct{})
	db := sql.OpenDB(waitingConnector{started})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	m, err := New(db, Options{MigrationsDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler := m.HealthHandler(time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe := func(ctx context.Context, method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, path, nil))
		return w
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- probe(ctx, http.MethodGet, "/readyz") }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("readiness never reached database")
	}
	if r := probe(t.Context(), http.MethodGet, "/livez"); r.Code != http.StatusOK {
		t.Fatalf("liveness: %d", r.Code)
	}
	if r := probe(t.Context(), http.MethodGet, "/readyz"); r.Code != http.StatusServiceUnavailable ||
		r.Body.String() != "{\"ready\":false,\"database_connected\":false,\"current_version\":\"\",\"expected_version\":\"\",\"reasons\":[\"probe_busy\"]}\n" {
		t.Fatalf("overlapping probe: %d %s", r.Code, r.Body)
	}
	if r := probe(t.Context(), http.MethodPost, "/readyz"); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unexpected POST status: %d", r.Code)
	}
	cancel()
	select {
	case r := <-done:
		if r.Code != http.StatusServiceUnavailable {
			t.Fatalf("canceled readiness: %d", r.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("probe did not stop on cancellation")
	}
}
