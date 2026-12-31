package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"github.com/TommyBlackrock/holgut/internal/config"
	"github.com/TommyBlackrock/holgut/internal/source"
)

func (a app) runValidate(ctx context.Context, args []string) int {
	if len(args) == 1 && args[0] == "help" {
		a.printUsage()
		return exitSuccess
	}

	var format string
	var strict bool
	cfg, rest, err := config.Load(config.LoadOptions{
		Args:      args,
		LookupEnv: a.lookupEnv,
		RegisterFlags: func(fs *flag.FlagSet) {
			fs.StringVar(&format, "format", "text", "validation output: text, json or sarif")
			fs.BoolVar(&strict, "strict", false, "fail on warnings")
		},
	})
	switch {
	case errors.Is(err, flag.ErrHelp):
		a.printUsage()
		return exitSuccess
	case err != nil:
		writef(a.stderr, "config error: %v\n", err)
		return exitUsage
	case len(rest) != 0:
		writeln(a.stderr, "usage error: validate does not accept positional arguments")
		return exitUsage
	case format != "text" && format != "json" && format != "sarif":
		writeln(a.stderr, "usage error: --format must be text, json or sarif")
		return exitUsage
	case cfg.MigrationsType != config.MigrationTypeSQL:
		writeln(a.stderr, "usage error: validate supports only SQL migrations")
		return exitUsage
	case cfg.MigrationsDir == "":
		writeln(a.stderr, "usage error: migrations directory must not be empty")
		return exitUsage
	}

	report, err := source.NewSQL(cfg.MigrationsDir, !cfg.ValidateUTF8).Validate(ctx)
	if err != nil {
		writef(a.stderr, "validate: %v\n", err)
		return exitError
	}
	if len(cfg.SafetyExceptions) > 0 {
		report.Findings = slices.DeleteFunc(report.Findings, func(f source.Finding) bool {
			if f.Severity != "warn" {
				return false
			}
			if acknowledged(cfg.SafetyExceptions, f.Path, string(f.Direction), f.Code) {
				report.Warnings--
				return true
			}
			return false
		})
	}
	if err := writeValidation(a.stdout, format, report); err != nil {
		writef(a.stderr, "write validation report: %v\n", err)
		return exitError
	}
	if report.Errors > 0 || strict && report.Warnings > 0 {
		return exitError
	}
	return exitSuccess
}

func acknowledged(exceptions []config.SafetyException, path, direction, code string) bool {
	for _, ex := range exceptions {
		if ex.Code == code && string(ex.Direction) == direction && ex.File == filepath.Base(path) {
			return true
		}
	}
	return false
}

func writeValidation(w io.Writer, format string, report source.ValidationReport) error {
	switch format {
	case "sarif":
		return writeSARIF(w, report)
	case "json":
		return json.NewEncoder(w).Encode(report)
	}
	for _, finding := range report.Findings {
		if _, err := fmt.Fprintln(w, finding); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "files: %d, errors: %d, warnings: %d\n", report.Files, report.Errors, report.Warnings)
	return err
}
