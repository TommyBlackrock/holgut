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
	flags   *flag.FlagSet
}

func (b *batchFlags) register(f *flag.FlagSet, command string) {
	b.flags = f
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

func (b batchFlags) validate(command string, args []string, previewOrIndex bool) error {
	if command == "resume" || command == "cancel" {
		if len(b.version) != 14 || strings.Trim(b.version, "0123456789") != "" {
			return errors.New("expected --version with exactly 14 digits")
		}
	}
	// Reject duplicate limits and flags swallowed as another option's value.
	seen := make(map[string]bool)
	b.flags.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	for _, arg := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !strings.HasPrefix(arg, "-") || (!strings.HasPrefix(name, "batch-") && name != "version") {
			continue
		}
		if !seen[name] || previewOrIndex {
			return fmt.Errorf("unexpected or repeated --%s", name)
		}
		delete(seen, name)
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
