package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

type batchFlags struct {
	options holgut.BatchOptions
	version string
}

func (b *batchFlags) register(f *flag.FlagSet, command string) {
	if command == "resume" || command == "cancel" {
		f.StringVar(&b.version, "version", "", "batch migration version")
	}
	if command == "cancel" {
		return
	}
	o := &b.options
	defaults := o.Defaults()
	f.IntVar(&o.Size, "batch-size", defaults.Size, "rows per transaction")
	f.IntVar(&o.Limit, "batch-limit", 0, "pause after N batches")
	f.DurationVar(&o.Delay, "batch-delay", 0, "delay between transactions")
	f.DurationVar(&o.Timeout, "batch-timeout", defaults.Timeout, "overall timeout per batch migration")
	f.DurationVar(&o.StatementTimeout, "batch-statement-timeout", defaults.StatementTimeout, "statement timeout")
	f.DurationVar(&o.LockTimeout, "batch-lock-timeout", defaults.LockTimeout, "lock timeout")
}

func (b batchFlags) validate(command string) error {
	if command == "resume" || command == "cancel" {
		if len(b.version) != 14 || strings.Trim(b.version, "0123456789") != "" {
			return errors.New("expected --version with exactly 14 digits")
		}
	}
	if command == "cancel" {
		return nil
	}
	o := b.options
	if o.Size == 0 || o.Timeout == 0 || o.StatementTimeout == 0 || o.LockTimeout == 0 {
		return errors.New("batch size and timeouts must be positive")
	}
	return o.Validate()
}

func batchLabel(p *holgut.BatchProgress) string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf(" [%s:%s processed=%d batches=%d failures=%d]", p.Direction, p.State, p.Processed, p.Batches, p.Failures)
}
