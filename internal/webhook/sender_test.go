package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
)

func TestDeliveryRetriesWithSameSignedBody(t *testing.T) {
	const secret, id = "fixture-secret", "invocation"
	var calls atomic.Int32
	bodies := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("X-Holgut-Delivery") != id ||
			r.Header.Get("X-Holgut-Signature-256") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid webhook request")
		}
		bodies <- string(body)
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	s, err := New(server.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Deliver(t.Context(), audit.RunFinished{InvocationID: id}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected two attempts, got %d", calls.Load())
	}
	first, second := <-bodies, <-bodies
	if first != second {
		t.Fatal("expected two attempts with identical bodies")
	}
}

func TestDeliveryRejectsRedirectAndDoesNotRetryPermanentErrors(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusBadRequest, http.StatusTooManyRequests} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Location", "/redirected")
			w.Header().Set("Retry-After", "60")
			http.Error(w, "private response", status)
		}))
		s, err := New(server.URL, "fixture")
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		err = s.Deliver(t.Context(), audit.RunFinished{})
		server.Close()
		if !errors.Is(err, ErrDelivery) || calls.Load() != 1 {
			t.Fatalf("status=%d calls=%d err=%v", status, calls.Load(), err)
		}
	}
}

func TestInvalidDestinationsAndMissingSecret(t *testing.T) {
	for _, dest := range []string{"http://example.org", "https://user:pass@example.org",
		"https://example.org?token=secret", "https://example.org/#private", "/relative"} {
		if _, err := New(dest, "fixture"); !errors.Is(err, ErrDestination) {
			t.Fatalf("expected invalid destination, got %v", err)
		}
	}
	if _, err := New("https://example.org", " "); !errors.Is(err, ErrSecret) {
		t.Fatalf("expected missing secret, got %v", err)
	}
}

func TestDeliveryRespectsContextDeadline(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	defer close(release)
	s, err := New(server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if err := s.Deliver(ctx, audit.RunFinished{}); !errors.Is(err, ErrDelivery) {
		t.Fatalf("deadline did not bound delivery: %v", err)
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("delivery returned before the deadline: %v", ctx.Err())
	}
}
