package engine

import (
	"context"
	"log/slog"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

type runWebhook interface {
	Deliver(context.Context, audit.RunFinished) error
}

func (e Engine) WithWebhook(sender runWebhook) *Engine {
	e.webhook = sender
	return &e
}

func (e *Engine) deliverWebhook(ctx context.Context, logger *slog.Logger, event audit.RunFinished) {
	if e.webhook == nil {
		return
	}
	// Use the delivery budget even if a canceled migration context ended the run.
	ctx = context.WithoutCancel(ctx)
	err := e.webhook.Deliver(ctx, event)
	if e.metrics != nil {
		e.metrics.WebhookCompleted(err == nil)
	}
	if logger == nil {
		return
	}
	logger = telemetry.Logger(ctx, logger)
	if err != nil {
		logger.WarnContext(ctx, "webhook delivery failed", "error_code", "WEBHOOK_DELIVERY_FAILED")
	} else {
		logger.InfoContext(ctx, "webhook delivered")
	}
}
