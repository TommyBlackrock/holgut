package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/TommyBlackrock/holgut/internal/sqlsafety"
)

const (
	// DefaultMigrationsDir is used when neither flags nor YAML set a migrations path.
	DefaultMigrationsDir = "./migrations"

	// DefaultAdvisoryLockTimeout bounds the CLI wait for a migration lock.
	DefaultAdvisoryLockTimeout = 30 * time.Second

	// EnvConfigPath points Holgut CLI to a YAML config file.
	EnvConfigPath = "HOLGUT_CONFIG"
)

// MigrationType selects which migration source family should be used by CLI commands.
type MigrationType string

const (
	// MigrationTypeSQL selects timestamped .sql migration files.
	MigrationTypeSQL MigrationType = "sql"

	// MigrationTypeGo selects compiled Go migrations.
	MigrationTypeGo MigrationType = "go"
)

var (
	// ErrInvalidMigrationType means config requested an unsupported migration type.
	ErrInvalidMigrationType = errors.New("invalid migration type")

	// ErrMissingDSN means a command requiring a database DSN did not receive one.
	ErrMissingDSN = errors.New("missing dsn")
)

// Config is the fully merged Holgut CLI configuration.
type Config struct {
	DSN                 string
	ExpectedDatabase    string
	ExpectedSchema      string
	MigrationsDir       string
	MigrationsType      MigrationType
	ConfigPath          string
	AdvisoryLockTimeout time.Duration
	StatementTimeout    time.Duration
	LockTimeout         time.Duration
	ValidateUTF8        bool
	SafetyExceptions    []SafetyException
}

// SafetyException acknowledges a warning in one direction of one file.
type SafetyException struct {
	File      string           `yaml:"file"`
	Direction domain.Direction `yaml:"direction"`
	Code      string           `yaml:"code"`
	Reason    string           `yaml:"reason"`
}

// LoadOptions controls how Config is loaded.
type LoadOptions struct {
	Args       []string
	RequireDSN bool
	// MigrationTimeouts enables transaction settings for up, down and redo.
	MigrationTimeouts bool
	LookupEnv         func(string) (string, bool)
	// RegisterFlags adds command-specific flags to the shared parser.
	RegisterFlags func(*flag.FlagSet)
}

type fileConfig struct {
	ExpectedDatabase    *string           `yaml:"expected_database"`
	ExpectedSchema      *string           `yaml:"expected_schema"`
	SafetyExceptions    []SafetyException `yaml:"safety_exceptions"`
	DSN                 *string           `yaml:"dsn"`
	MigrationsDir       *string           `yaml:"migrations_dir"`
	MigrationsType      *string           `yaml:"migrations_type"`
	AdvisoryLockTimeout *string           `yaml:"advisory_lock_timeout"`
	StatementTimeout    *string           `yaml:"statement_timeout"`
	LockTimeout         *string           `yaml:"lock_timeout"`
	ValidateUTF8        *bool             `yaml:"validate_utf8"`
}

type flagValues struct {
	expectedDatabase    *string
	expectedSchema      *string
	dsn                 *string
	migrationsDir       *string
	configPath          *string
	migrationsType      *string
	advisoryLockTimeout *string
	statementTimeout    *string
	lockTimeout         *string
	validateUTF8        *bool
	visited             map[string]struct{}
}

// Load merges defaults, YAML config, environment expansion and command-line flags.
func Load(opts LoadOptions) (Config, []string, error) {
	lookupEnv := opts.LookupEnv
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	values, rest, err := parseFlags(opts)
	if err != nil {
		return Config{}, nil, err
	}

	cfg := defaultConfig()
	cfg.ConfigPath = configPath(values, lookupEnv)
	if cfg.ConfigPath != "" {
		if err := applyFileConfig(&cfg, cfg.ConfigPath, lookupEnv, values); err != nil {
			return Config{}, nil, err
		}
	}

	if err := applyFlagValues(&cfg, values, lookupEnv); err != nil {
		return Config{}, nil, err
	}

	if err := validate(cfg, opts.RequireDSN); err != nil {
		return Config{}, nil, err
	}

	return cfg, rest, nil
}

func defaultConfig() Config {
	return Config{
		MigrationsDir:       DefaultMigrationsDir,
		MigrationsType:      MigrationTypeSQL,
		AdvisoryLockTimeout: DefaultAdvisoryLockTimeout,
		ValidateUTF8:        true,
	}
}

func parseFlags(opts LoadOptions) (flagValues, []string, error) {
	values := flagValues{
		visited: make(map[string]struct{}),
	}

	fs := flag.NewFlagSet("holgut", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	values.dsn = fs.String("dsn", "", "database connection string")
	if opts.RequireDSN {
		values.expectedDatabase = fs.String("expect-database", "", "required database name")
		values.expectedSchema = fs.String("expect-schema", "", "required current schema")
	}
	values.migrationsDir = fs.String("dir", "", "migrations directory")
	values.configPath = fs.String("config", "", "YAML config path")
	values.migrationsType = fs.String("type", "", "migration type: sql or go")
	values.advisoryLockTimeout = fs.String("advisory-lock-timeout", "", "advisory lock wait timeout")
	if opts.MigrationTimeouts {
		values.statementTimeout = fs.String("statement-timeout", "", "PostgreSQL statement timeout")
		values.lockTimeout = fs.String("lock-timeout", "", "PostgreSQL lock wait timeout")
	}
	values.validateUTF8 = fs.Bool("validate-utf8", true, "validate SQL migration files as UTF-8")

	if opts.RegisterFlags != nil {
		opts.RegisterFlags(fs)
	}
	if err := fs.Parse(opts.Args); err != nil {
		return flagValues{}, nil, fmt.Errorf("parse flags: %w", err)
	}

	fs.Visit(func(f *flag.Flag) {
		values.visited[f.Name] = struct{}{}
	})

	return values, fs.Args(), nil
}

func configPath(values flagValues, lookupEnv func(string) (string, bool)) string {
	if wasSet(values.visited, "config") {
		return expand(strings.TrimSpace(*values.configPath), lookupEnv)
	}

	value, ok := lookupEnv(EnvConfigPath)
	if !ok {
		return ""
	}

	return expand(strings.TrimSpace(value), lookupEnv)
}

func applyFileConfig(cfg *Config, path string, lookupEnv func(string) (string, bool), flags flagValues) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %q: %w", path, err)
	}

	var fileCfg fileConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fileCfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}

		return fmt.Errorf("decode config %q: %w", path, err)
	}

	if fileCfg.DSN != nil {
		cfg.DSN = expand(strings.TrimSpace(*fileCfg.DSN), lookupEnv)
	}
	// Resolve only the winning value. Offline validation does not need the deployment environment.
	if flags.expectedDatabase != nil && fileCfg.ExpectedDatabase != nil && !wasSet(flags.visited, "expect-database") {
		cfg.ExpectedDatabase = expand(*fileCfg.ExpectedDatabase, lookupEnv)
		if strings.TrimSpace(cfg.ExpectedDatabase) == "" {
			return errors.New("expected_database must not be empty")
		}
	}
	if flags.expectedSchema != nil && fileCfg.ExpectedSchema != nil && !wasSet(flags.visited, "expect-schema") {
		cfg.ExpectedSchema = expand(*fileCfg.ExpectedSchema, lookupEnv)
		if strings.TrimSpace(cfg.ExpectedSchema) == "" {
			return errors.New("expected_schema must not be empty")
		}
	}
	if fileCfg.MigrationsDir != nil {
		cfg.MigrationsDir = expand(strings.TrimSpace(*fileCfg.MigrationsDir), lookupEnv)
	}
	if fileCfg.MigrationsType != nil {
		cfg.MigrationsType = normalizeMigrationType(expand(*fileCfg.MigrationsType, lookupEnv))
	}
	if fileCfg.AdvisoryLockTimeout != nil {
		timeout, err := parseDuration(expand(*fileCfg.AdvisoryLockTimeout, lookupEnv))
		if err != nil {
			return fmt.Errorf("parse advisory_lock_timeout: %w", err)
		}

		cfg.AdvisoryLockTimeout = timeout
	}
	if fileCfg.ValidateUTF8 != nil {
		cfg.ValidateUTF8 = *fileCfg.ValidateUTF8
	}
	if flags.statementTimeout != nil && !wasSet(flags.visited, "statement-timeout") && fileCfg.StatementTimeout != nil {
		if err := setMigrationTimeout(&cfg.StatementTimeout, "statement_timeout", expand(*fileCfg.StatementTimeout, lookupEnv)); err != nil {
			return err
		}
	}
	if flags.lockTimeout != nil && !wasSet(flags.visited, "lock-timeout") && fileCfg.LockTimeout != nil {
		if err := setMigrationTimeout(&cfg.LockTimeout, "lock_timeout", expand(*fileCfg.LockTimeout, lookupEnv)); err != nil {
			return err
		}
	}
	cfg.SafetyExceptions = fileCfg.SafetyExceptions

	return nil
}

func applyFlagValues(cfg *Config, values flagValues, lookupEnv func(string) (string, bool)) error {
	if wasSet(values.visited, "expect-database") {
		cfg.ExpectedDatabase = expand(*values.expectedDatabase, lookupEnv)
		if strings.TrimSpace(cfg.ExpectedDatabase) == "" {
			return errors.New("--expect-database must not be empty")
		}
	}
	if wasSet(values.visited, "expect-schema") {
		cfg.ExpectedSchema = expand(*values.expectedSchema, lookupEnv)
		if strings.TrimSpace(cfg.ExpectedSchema) == "" {
			return errors.New("--expect-schema must not be empty")
		}
	}
	if wasSet(values.visited, "dsn") {
		cfg.DSN = expand(strings.TrimSpace(*values.dsn), lookupEnv)
	}
	if wasSet(values.visited, "dir") {
		cfg.MigrationsDir = expand(strings.TrimSpace(*values.migrationsDir), lookupEnv)
	}
	if wasSet(values.visited, "type") {
		cfg.MigrationsType = normalizeMigrationType(expand(*values.migrationsType, lookupEnv))
	}
	if wasSet(values.visited, "advisory-lock-timeout") {
		timeout, err := parseDuration(expand(*values.advisoryLockTimeout, lookupEnv))
		if err != nil {
			return fmt.Errorf("parse advisory-lock-timeout: %w", err)
		}

		cfg.AdvisoryLockTimeout = timeout
	}
	if wasSet(values.visited, "validate-utf8") {
		cfg.ValidateUTF8 = *values.validateUTF8
	}
	if wasSet(values.visited, "statement-timeout") {
		if err := setMigrationTimeout(&cfg.StatementTimeout, "--statement-timeout", expand(*values.statementTimeout, lookupEnv)); err != nil {
			return err
		}
	}
	if wasSet(values.visited, "lock-timeout") {
		if err := setMigrationTimeout(&cfg.LockTimeout, "--lock-timeout", expand(*values.lockTimeout, lookupEnv)); err != nil {
			return err
		}
	}

	return nil
}

func validate(cfg Config, requireDSN bool) error {
	switch cfg.MigrationsType {
	case MigrationTypeSQL, MigrationTypeGo:
	default:
		return fmt.Errorf("%w: %q", ErrInvalidMigrationType, cfg.MigrationsType)
	}

	if requireDSN && strings.TrimSpace(cfg.DSN) == "" {
		return ErrMissingDSN
	}

	for i, exception := range cfg.SafetyExceptions {
		switch {
		case filepath.Base(exception.File) != exception.File || !strings.HasSuffix(exception.File, ".sql") ||
			strings.ContainsAny(exception.File, "*?[]\\"):
			return fmt.Errorf("safety_exceptions[%d]: expected a single SQL filename", i)
		case exception.Direction != domain.DirectionUp && exception.Direction != domain.DirectionDown:
			return fmt.Errorf("safety_exceptions[%d]: direction must be up or down", i)
		case !sqlsafety.IsWarning(exception.Code):
			return fmt.Errorf("safety_exceptions[%d]: expected a suppressible SQL warning code", i)
		case strings.TrimSpace(exception.Reason) == "":
			return fmt.Errorf("safety_exceptions[%d]: a reason is required", i)
		}
	}

	return nil
}

func setMigrationTimeout(target *time.Duration, name, value string) error {
	d, err := parseDuration(value)
	if err != nil || domain.ValidateMigrationTimeout(d) != nil {
		// time.ParseDuration includes its input, possibly expanded from a secret.
		return fmt.Errorf("%s: %w", name, domain.ErrInvalidMigrationTimeout)
	}
	*target = d
	return nil
}

func parseDuration(value string) (time.Duration, error) {
	duration, err := time.ParseDuration(strings.TrimSpace(value))
	if err != nil {
		return 0, err
	}
	if duration <= 0 {
		return 0, errors.New("duration must be positive")
	}

	return duration, nil
}

func normalizeMigrationType(value string) MigrationType {
	return MigrationType(strings.ToLower(strings.TrimSpace(value)))
}

func wasSet(visited map[string]struct{}, name string) bool {
	_, ok := visited[name]

	return ok
}

func expand(value string, lookupEnv func(string) (string, bool)) string {
	return os.Expand(value, func(key string) string {
		result, ok := lookupEnv(key)
		if !ok {
			return ""
		}

		return result
	})
}
