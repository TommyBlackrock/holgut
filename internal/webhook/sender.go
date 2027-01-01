// Package webhook delivers signed, best-effort migration notifications.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
)

const (
	deliveryBudget = 3 * time.Second
	maxAttempts    = 3
)

var (
	ErrDestination = errors.New("webhook URL must be HTTPS or loopback HTTP, without credentials, query or fragment")
	ErrSecret      = errors.New("webhook signing secret is required")
	ErrDelivery    = errors.New("webhook delivery failed")
)

// Sender is safe for concurrent use.
type Sender struct {
	endpoint string
	secret   []byte
	client   *http.Client
}

func New(endpoint, secret string) (*Sender, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(endpoint, "#") {
		return nil, ErrDestination
	}
	ip := net.ParseIP(u.Hostname())
	localHTTP := u.Scheme == "http" && ip.IsLoopback()
	if u.Scheme != "https" && !localHTTP {
		return nil, ErrDestination
	}
	if strings.TrimSpace(secret) == "" {
		return nil, ErrSecret
	}
	return &Sender{endpoint: u.String(), secret: []byte(secret), client: &http.Client{
		Timeout: time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (s *Sender) Deliver(ctx context.Context, event audit.RunFinished) error {
	ctx, cancel := context.WithTimeout(ctx, deliveryBudget)
	defer cancel()
	body, err := json.Marshal(event)
	if err != nil {
		return ErrDelivery
	}
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write(body)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	for attempt := range maxAttempts {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
		if err != nil {
			return ErrDelivery
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Holgut-Signature-256", signature)
		req.Header.Set("X-Holgut-Delivery", event.InvocationID)
		resp, err := s.client.Do(req)
		delay := 100 * time.Millisecond << attempt
		if err == nil {
			status := resp.StatusCode
			// The response body is not part of the contract and is never logged.
			_ = resp.Body.Close()
			if status >= 200 && status < 300 {
				return nil
			}
			if status != http.StatusRequestTimeout && status != http.StatusTooManyRequests && status < 500 {
				return ErrDelivery
			}
			delay = max(delay, retryAfter(resp.Header.Get("Retry-After")))
		}
		deadline, _ := ctx.Deadline()
		if attempt == maxAttempts-1 || ctx.Err() != nil || delay >= time.Until(deadline) {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ErrDelivery
		case <-timer.C:
		}
	}
	return ErrDelivery
}

func retryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		// Values beyond the budget always prevent another attempt.
		return time.Duration(min(seconds, uint64(deliveryBudget/time.Second))) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return time.Until(date)
	}
	return 0
}
