package holgut

import "github.com/TommyBlackrock/holgut/internal/webhook"

// Webhook is a signed HTTP destination for terminal migration run events.
// A zero value disables delivery. Use NewWebhook to configure a destination.
type Webhook struct {
	sender *webhook.Sender
}

// NewWebhook validates the settings without making a network request.
func NewWebhook(endpoint, secret string) (*Webhook, error) {
	sender, err := webhook.New(endpoint, secret)
	if err != nil {
		return nil, err
	}
	return &Webhook{sender: sender}, nil
}
