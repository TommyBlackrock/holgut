package holgut

import (
	"context"
	"errors"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/oteltrace"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
)

func (m *Migrator) startReadTrace(ctx context.Context, command string) (context.Context, func(error)) {
	if m.tracer == nil {
		return ctx, func(error) {}
	}
	ctx, finish := (oteltrace.Adapter{Tracer: m.tracer}).Start(ctx, "holgut."+command,
		telemetry.Attribute{Key: "db.system.name", Value: "postgresql"},
		telemetry.Attribute{Key: "holgut.command", Value: command})
	return ctx, func(err error) {
		var conflict *MigrationConflict
		switch {
		case errors.Is(err, ErrPreflight):
			finish("PREFLIGHT")
		case errors.As(err, &conflict):
			finish(conflict.Code())
		default:
			finish(audit.ErrorCode(err))
		}
	}
}
