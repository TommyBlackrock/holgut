package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/buildinfo"
	"github.com/TommyBlackrock/holgut/internal/config"
	"github.com/TommyBlackrock/holgut/internal/generator"
	"github.com/TommyBlackrock/holgut/internal/oteltrace"
	"github.com/TommyBlackrock/holgut/internal/telemetry"
	"github.com/TommyBlackrock/holgut/pkg/holgut"
	"go.opentelemetry.io/otel/trace"
)

const (
	exitSuccess = 0
	exitError   = 1
	exitUsage   = 2
)

type migrator interface {
	Plan(context.Context) (holgut.Plan, error)
	Preflight(context.Context) (holgut.Plan, error)
	Up(context.Context) (holgut.Report, error)
	Down(context.Context) (holgut.Report, error)
	Redo(context.Context) (holgut.Report, error)
	Resume(context.Context, string) (holgut.Report, error)
	CancelBatch(context.Context, string) (holgut.Report, error)
	Status(context.Context) ([]holgut.StatusRow, error)
	StatusVerbose(context.Context) ([]holgut.StatusRow, error)
	AuditHistory(context.Context, holgut.AuditHistoryQuery) (holgut.AuditHistoryPage, error)
	DBVersion(context.Context) (string, error)
	Close() error
}

type openFunc func(context.Context, string, holgut.Options) (migrator, error)

type createSQLFunc func(string, string) (generator.MigrationFile, error)

type app struct {
	stdout    io.Writer
	stderr    io.Writer
	lookupEnv func(string) (string, bool)
	open      openFunc
	createSQL createSQLFunc
	logger    *slog.Logger
	tracer    trace.Tracer
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := newApp(os.Stdout, os.Stderr).run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

func newApp(stdout io.Writer, stderr io.Writer) app {
	return app{
		stdout:    stdout,
		stderr:    stderr,
		lookupEnv: os.LookupEnv,
		open: func(ctx context.Context, dsn string, opts holgut.Options) (migrator, error) {
			return holgut.Open(ctx, dsn, opts)
		},
		createSQL: func(dir string, name string) (generator.MigrationFile, error) {
			return generator.New(dir, nil).CreateSQL(name)
		},
	}
}

func (a app) run(ctx context.Context, args []string) (code int) {
	if len(args) == 0 {
		a.printUsage()

		return exitUsage
	}

	command := args[0]
	commandArgs := args[1:]

	if isHelp(command) {
		a.printUsage()

		return exitSuccess
	}

	switch command {
	case "create", "validate", "plan", "preflight", "up", "down", "redo", "resume", "cancel", "status", "audit", "dbversion":
		tracer, stop := a.startTracing(ctx)
		defer stop()
		if tracer != nil {
			var finish func(string)
			ctx, finish = (oteltrace.Adapter{Tracer: tracer}).Start(ctx, "holgut.cli."+command,
				telemetry.Attribute{Key: "holgut.command", Value: command})
			defer func() {
				switch code {
				case exitUsage:
					finish("CLI_USAGE")
				case exitError:
					finish("CLI_ERROR")
				default:
					finish("")
				}
			}()
			a.tracer = tracer
		}
	}

	switch command {
	case "version", "--version":
		if len(commandArgs) != 0 {
			writeln(a.stderr, "usage error: version does not accept arguments")
			return exitUsage
		}
		version, _ := buildinfo.Holgut()
		if _, err := fmt.Fprintln(a.stdout, version); err != nil {
			writeln(a.stderr, "write version failed")
			return exitError
		}
		return exitSuccess
	case "create":
		return a.runCreate(commandArgs)
	case "validate":
		return a.runValidate(ctx, commandArgs)
	case "health":
		return a.runHealth(ctx, commandArgs)
	case "audit":
		return a.runAuditHistory(ctx, commandArgs)
	case "plan", "preflight", "up", "down", "redo", "resume", "cancel", "status", "dbversion":
		return a.runDatabaseCommand(ctx, command, commandArgs)
	default:
		writef(a.stderr, "unknown command %q\n", command)
		a.printUsage()

		return exitUsage
	}
}

func (a app) runCreate(args []string) int {
	if hasHelp(args) {
		a.printUsage()
		writeln(a.stderr, "\ncreate writes a draft. Add SQL to both Up and Down, then run holgut validate.")
		writeln(a.stderr, "Only one migration per UTC second is allowed in a directory. On conflict, retry in the next second.")

		return exitSuccess
	}

	cfg, rest, err := config.Load(config.LoadOptions{
		Args:      args,
		LookupEnv: a.lookupEnv,
	})
	if err != nil {
		writef(a.stderr, "config error: %v\n", err)

		return exitUsage
	}

	if cfg.MigrationsType != config.MigrationTypeSQL {
		writeln(a.stderr, "go migration templates are not implemented in CLI yet")

		return exitUsage
	}

	if len(rest) != 1 {
		writeln(a.stderr, "usage error: create requires exactly one migration name")
		a.printUsage()

		return exitUsage
	}

	file, err := a.createSQL(cfg.MigrationsDir, rest[0])
	if err != nil {
		writef(a.stderr, "create migration: %v\n", err)

		return exitError
	}

	writef(a.stdout, "created %s\n", file.Path)

	return exitSuccess
}

func (a app) runDatabaseCommand(ctx context.Context, command string, args []string) int {
	if len(args) == 1 && args[0] == "help" {
		a.printUsage()

		return exitSuccess
	}

	var dryRun, strict, verbose bool
	var labels audit.Metadata
	var resumeID string
	var resumeSet bool
	var metricsAddr string
	var webhookURL string
	var webhookSet bool
	var batch batchFlags
	var commandFlags *flag.FlagSet
	write := command == "up" || command == "down" || command == "redo" || command == "resume" || command == "cancel"
	logFormat := "text"
	format := "text"
	cfg, rest, err := config.Load(config.LoadOptions{
		Args:              args,
		RequireDSN:        true,
		MigrationTimeouts: command == "up" || command == "down" || command == "redo",
		LookupEnv:         a.lookupEnv,
		RegisterFlags: func(flags *flag.FlagSet) {
			commandFlags = flags
			if command == "up" || command == "down" {
				flags.Func("resume-run", "reconcile one interrupted NoTransaction step", func(id string) error {
					if resumeSet || id == "" {
						return errors.New("expected one non-empty run ID")
					}
					resumeID, resumeSet = id, true
					return nil
				})
			}
			if write {
				batch.register(flags, command)
				flags.StringVar(&logFormat, "log-format", "text", "migration logs: text or json")
				flags.Func("metrics-addr", "serve Prometheus metrics on a loopback address", func(addr string) error {
					if metricsAddr != "" {
						return errors.New("--metrics-addr must not be repeated")
					}
					if err := validateMetricsAddr(addr); err != nil {
						return err
					}
					metricsAddr = addr
					return nil
				})
				flags.StringVar(&labels.Actor, "actor", "", "public deployment identity")
				flags.StringVar(&labels.Environment, "environment", "", "deployment environment")
				flags.StringVar(&labels.GitSHA, "git-sha", "", "deployment commit")
				flags.StringVar(&labels.TraceID, "trace-id", "", "deployment trace ID")
				flags.StringVar(&webhookURL, "webhook-url", "", "send signed terminal migration events")
			}
			if command == "status" {
				flags.BoolVar(&verbose, "verbose", false, "include latest audit events")
				flags.BoolVar(&strict, "strict", false, "fail on inconsistent or incomplete migration history")
				flags.StringVar(&format, "format", "text", "status output: text or json")
			}
			if command == "up" {
				flags.BoolVar(&dryRun, "dry-run", false, "preview migrations without applying them")
			}
			if command == "plan" || command == "preflight" || command == "up" {
				flags.StringVar(&format, "format", "text", "plan output: text or json")
				flags.BoolVar(&strict, "strict", false, "fail on plan warnings")
			}
		},
	})
	if errors.Is(err, flag.ErrHelp) {
		a.printUsage()
		return exitSuccess
	}
	if err != nil {
		writef(a.stderr, "config error: %v\n", err)

		return exitUsage
	}

	if write {
		commandFlags.Visit(func(f *flag.Flag) { webhookSet = webhookSet || f.Name == "webhook-url" })
	}
	preview := command == "plan" || command == "preflight" || dryRun
	if metricsAddr != "" && preview {
		writeln(a.stderr, "usage error: --metrics-addr cannot be combined with --dry-run")
		return exitUsage
	}
	if webhookSet && preview {
		writeln(a.stderr, "usage error: --webhook-url cannot be combined with --dry-run")
		return exitUsage
	}
	if write || command == "status" {
		if err := validateGuardedFlags(commandFlags, args, command, preview || resumeSet); err != nil {
			writef(a.stderr, "usage error: %v\n", err)
			return exitUsage
		}
	}
	if write {
		if err := batch.validate(command); err != nil {
			writef(a.stderr, "usage error: %v\n", err)
			return exitUsage
		}
	}
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if (name == "--resume-run" || name == "-resume-run") && !resumeSet {
			writeln(a.stderr, "usage error: --resume-run must be a separate flag with a run ID")
			return exitUsage
		}
	}
	if resumeSet && preview {
		writeln(a.stderr, "usage error: --resume-run cannot be combined with --dry-run")
		return exitUsage
	}
	if logFormat != "text" && logFormat != "json" || format != "text" && format != "json" {
		writeln(a.stderr, "usage error: expected format text or json")
		return exitUsage
	}
	if err := labels.Validate(); err != nil {
		writef(a.stderr, "usage error: %v\n", err)
		return exitUsage
	}
	if command == "up" && !preview && hasPreviewFlag(args) {
		writeln(a.stderr, "usage error: preview flags require up --dry-run")
		return exitUsage
	}
	if (preview || command == "status" && strict) && cfg.MigrationsDir == "" {
		writef(a.stderr, "usage error: %s requires a non-empty directory and --format text or json\n", command)
		return exitUsage
	}
	if len(rest) != 0 {
		writef(a.stderr, "usage error: %s does not accept positional arguments\n", command)
		a.printUsage()

		return exitUsage
	}

	if cfg.MigrationsType != config.MigrationTypeSQL {
		writeln(a.stderr, "go migrations are not implemented in CLI yet")

		return exitUsage
	}

	if !preview && write {
		a.logger = newAuditLogger(a.stderr, logFormat)
	}
	var notifier *holgut.Webhook
	if webhookSet {
		secret, _ := a.lookupEnv("HOLGUT_WEBHOOK_SECRET")
		notifier, err = holgut.NewWebhook(webhookURL, secret)
		if err != nil {
			writef(a.stderr, "usage error: %v\n", err)
			return exitUsage
		}
	}
	var registry *holgut.Metrics
	if metricsAddr != "" {
		registry = &holgut.Metrics{}
		addr, stop, err := serveMetrics(ctx, metricsAddr, registry, a.stderr)
		if err != nil {
			a.logger.ErrorContext(ctx, "open metrics listener", "error_code", "METRICS_LISTEN")
			return exitError
		}
		defer stop()
		a.logger.InfoContext(ctx, "metrics listener ready", "metrics_addr", addr)
	}
	m, err := a.open(ctx, cfg.DSN, holgut.Options{
		ResumeRunID: resumeID,
		Batch:       batch.options,
		Actor:       labels.Actor, Environment: labels.Environment, GitSHA: labels.GitSHA, TraceID: labels.TraceID,
		Logger:              a.logger,
		Metrics:             registry,
		Tracer:              a.tracer,
		Webhook:             notifier,
		ExpectedDatabase:    cfg.ExpectedDatabase,
		ExpectedSchema:      cfg.ExpectedSchema,
		MigrationsDir:       cfg.MigrationsDir,
		AllowNonUTF8:        !cfg.ValidateUTF8,
		AdvisoryLockTimeout: cfg.AdvisoryLockTimeout,
		StatementTimeout:    cfg.StatementTimeout,
		LockTimeout:         cfg.LockTimeout,
	})
	if err != nil {
		a.databaseError("open database", err)

		return exitError
	}

	var code int
	if preview {
		code = a.runPlan(ctx, m, command, format, strict, cfg.SafetyExceptions)
	} else if command == "status" {
		code = a.runStatus(ctx, m, verbose, strict, format)
	} else if command == "resume" {
		report, err := m.Resume(ctx, batch.version)
		code = a.printReport(command, report, err)
	} else if command == "cancel" {
		report, err := m.CancelBatch(ctx, batch.version)
		if err == nil {
			writef(a.stdout, "cancelled batch %s\n", batch.version)
		} else {
			code = a.printReport(command, report, err)
		}
	} else {
		code = a.executeDatabaseCommand(ctx, command, m)
	}
	if err := m.Close(); err != nil {
		a.databaseError("close database", err)

		return exitError
	}

	return code
}

// Reject duplicate safeguards and flags swallowed as another option's value.
func validateGuardedFlags(flags *flag.FlagSet, args []string, command string, previewOrIndex bool) error {
	seen := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	for _, arg := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		guarded := strings.HasPrefix(name, "batch-") || name == "version" || name == "statement-timeout" ||
			name == "lock-timeout" || name == "metrics-addr" || name == "webhook-url"
		if command == "status" {
			guarded = name == "strict"
		}
		if !strings.HasPrefix(arg, "-") || !guarded {
			continue
		}
		// Exporters are rejected on previews by the caller, not on recovery.
		if !seen[name] || previewOrIndex && name != "metrics-addr" && name != "webhook-url" {
			return fmt.Errorf("unexpected or repeated --%s", name)
		}
		delete(seen, name)
	}
	return nil
}

// Inspect the original arguments as well: flag.Parse can consume --dry-run
// as the value of a preceding string flag such as --dir. Never apply in that case.
func hasPreviewFlag(args []string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--dry-run", "-dry-run", "--format", "-format", "--strict", "-strict":
			return true
		}
	}
	return false
}

func (a app) executeDatabaseCommand(ctx context.Context, command string, m migrator) int {
	switch command {
	case "up":
		report, err := m.Up(ctx)

		return a.printReport("up", report, err)
	case "down":
		report, err := m.Down(ctx)

		return a.printReport("down", report, err)
	case "redo":
		report, err := m.Redo(ctx)

		return a.printReport("redo", report, err)
	case "dbversion":
		version, err := m.DBVersion(ctx)
		if err != nil {
			a.databaseError("dbversion failed", err)

			return exitError
		}

		writeln(a.stdout, version)

		return exitSuccess
	default:
		writef(a.stderr, "unknown database command %q\n", command)

		return exitUsage
	}
}

func (a app) printReport(command string, report holgut.Report, err error) int {
	for _, migration := range report.RolledBack {
		writef(a.stdout, "rolled back %s %s\n", migration.Version, migration.Name)
	}
	for _, migration := range report.Applied {
		writef(a.stdout, "applied %s %s\n", migration.Version, migration.Name)
	}
	if err != nil {
		if a.logger != nil {
			if report.InvocationID != "" {
				a.logger = a.logger.With("invocation_id", report.InvocationID)
			}
			if report.RunID != "" {
				a.logger = a.logger.With("run_id", report.RunID)
			}
		}
		a.databaseError(command+" failed", err)

		return exitError
	}

	if len(report.Applied) == 0 && len(report.RolledBack) == 0 {
		writeln(a.stdout, "no migrations")
	}

	return exitSuccess
}

func (a app) printStatus(rows []holgut.StatusRow) error {
	writer := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)

	if _, err := fmt.Fprintln(writer, "VERSION\tNAME\tSTATUS\tUPDATED_AT\tDURATION_MS\tERROR"); err != nil {
		return err
	}

	for _, row := range rows {
		if _, err := fmt.Fprintf(
			writer,
			"%s\t%s\t%s\t%s\t%d\t%s\n",
			row.Version,
			row.Name,
			string(row.Status)+batchLabel(row.Batch),
			formatUTC(row.UpdatedAt),
			row.DurationMS,
			row.ErrorMessage,
		); err != nil {
			return err
		}
	}

	return writer.Flush()
}

func (a app) printUsage() {
	writeln(a.stderr, `Usage:
  holgut create [flags] <name>
  holgut validate [flags] [--format text|json|sarif] [--strict]
  holgut plan [flags] [--format text|json] [--strict]
  holgut preflight [flags] [--format text|json] [--strict]
  holgut up [flags] [--dry-run [--format text|json] [--strict] | --resume-run <id>]
  holgut down [flags] [--resume-run <id>]
  holgut redo [flags]
  holgut resume --version <version> [flags]
  holgut cancel --version <version> [flags]
  holgut status [flags] [--strict] [--verbose] [--format text|json]
  holgut audit [flags] [--run-id id] [--version version] [--limit n] [--before-event-id id] [--format text|json]
  holgut dbversion [flags]
  holgut version
  holgut health [flags] [--health-addr host:port] [--health-timeout duration]

Flags:
  --config <path>                 YAML config path
  --dsn <dsn>                     PostgreSQL DSN, required for DB commands
  --expect-database <name>        require this exact database name
  --expect-schema <name>          require this exact current schema
  --dir <path>                    migrations directory, default ./migrations
  --type <sql|go>                 migration type, default sql
  --validate-utf8=<true|false>    validate SQL migration files as UTF-8
  --advisory-lock-timeout <dur>   wait for a migration lock, default 30s

Health server (health):
  --health-addr <host:port>       listen address, default 127.0.0.1:8081
  --health-timeout <dur>          readiness check budget, default 2s

Transactional SQL and Go migrations (up, down, redo):
  --statement-timeout <dur>       PostgreSQL time per statement, default inherited
  --lock-timeout <dur>            PostgreSQL time per lock wait, default inherited

Batch execution (up, down, redo, resume):
  --batch-size <rows>             rows per transaction, default 1000 (max 100000)
  --batch-limit <count>           pause after N batches per step, default unlimited
  --batch-delay <dur>             delay between transactions, default 0
  --batch-timeout <dur>           overall timeout per batch migration, default 1h
  --batch-statement-timeout <dur> per-statement timeout, default 30s
  --batch-lock-timeout <dur>      row/table lock timeout, default 3s

Migration audit (up, down, redo, resume, cancel):
  --resume-run <id>               reconcile one interrupted index step without DDL (up/down)
  --log-format <text|json>        structured logs on stderr, default text
  --metrics-addr <host:port>      serve /metrics on loopback while the command runs
  --webhook-url <url>             notify after a write run (HOLGUT_WEBHOOK_SECRET required)
  --actor <name>                  deployment identity, defaults to database role
  --environment <name>            public environment label
  --git-sha <sha>                 deployment revision
  --trace-id <id>                 trace correlation label

Validation, planning and status:
  --dry-run                       preview up without applying migrations
  --format <text|json|sarif>      output format, default text; sarif for validate only
  --verbose                       include latest audit events in status
  --strict                        fail on warnings, or on inconsistent/incomplete status`)
}

func writef(writer io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(writer, format, args...)
}

func writeln(writer io.Writer, args ...any) {
	_, _ = fmt.Fprintln(writer, args...)
}

func formatUTC(value time.Time) string {
	if value.IsZero() {
		return "-"
	}

	return value.UTC().Format(time.RFC3339Nano)
}

func isHelp(value string) bool {
	return value == "help" || value == "-h" || value == "--help"
}

func hasHelp(args []string) bool {
	for _, arg := range args {
		if isHelp(arg) {
			return true
		}
	}

	return false
}
