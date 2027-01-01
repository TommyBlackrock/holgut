package integration_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func TestPostgresWebhookFailurePreservesCommittedMigration(t *testing.T) {
	ctx, db, schema := isolatedPostgres(t)
	const key int64 = 290517
	type notification struct {
		InvocationID string `json:"invocation_id"`
		Result       string `json:"result"`
		Applied      int    `json:"applied"`
	}
	events := make(chan notification, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var acquired bool
		err := db.QueryRowContext(r.Context(), "SELECT pg_try_advisory_xact_lock($1)", key).Scan(&acquired)
		if err != nil || !acquired {
			t.Error("webhook delivered while migration lock was still held")
		}
		var e notification
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		select {
		case events <- e:
		default:
			t.Error("unexpected retry after permanent failure")
		}
		http.Error(w, "private receiver response", http.StatusBadRequest)
	}))
	defer server.Close()
	n, err := holgut.NewWebhook(server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSQL(t, dir, "20270102000003", "CREATE TABLE webhook_items(id int);", "DROP TABLE webhook_items;")
	var metrics holgut.Metrics
	var logs strings.Builder
	m, err := holgut.New(db, holgut.Options{
		MigrationsDir: dir, AdvisoryLockID: key, Webhook: n, Metrics: &metrics,
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := m.Up(ctx)
	if err != nil || len(report.Applied) != 1 || !tableExists(ctx, t, db, schema, "webhook_items") {
		t.Fatalf("delivery interfered with Up: %+v %v", report, err)
	}
	select {
	case e := <-events:
		if e.Result != "succeeded" || e.Applied != 1 || e.InvocationID != report.InvocationID {
			t.Fatalf("unexpected notification: %+v", e)
		}
	default:
		t.Fatal("no notification")
	}
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(rec.Body.String(), `holgut_webhook_deliveries_total{outcome="failed"} 1`) ||
		!strings.Contains(logs.String(), "WEBHOOK_DELIVERY_FAILED") || strings.Contains(logs.String(), "private receiver") ||
		strings.Contains(logs.String(), server.URL) {
		t.Fatal("missing or unsafe delivery diagnostics")
	}
	if _, err := m.Plan(ctx); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatal("read-only preview sent a webhook")
	}
}
