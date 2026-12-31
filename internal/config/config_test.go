package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestExpectedTarget(t *testing.T) {
	path := writeConfig(t, "dsn: local\nexpected_database: $DB_NAME\nexpected_schema: $SCHEMA\n")
	load := func(online bool, flags ...string) (Config, error) {
		cfg, _, err := Load(LoadOptions{
			Args: append([]string{"--config", path}, flags...), RequireDSN: online,
			LookupEnv: mapLookup(map[string]string{"DB_NAME": "Production"}),
		})
		return cfg, err
	}
	if _, err := load(false); err != nil {
		t.Fatalf("offline validation required a deployment variable: %v", err)
	}
	for _, args := range [][]string{nil, {"--expect-schema="}, {"--expect-schema", "app", "--expect-database", "$MISSING"}} {
		if _, err := load(true, args...); err == nil {
			t.Errorf("accepted empty target with args %v", args)
		}
	}
	cfg, err := load(true, "--expect-schema", "My Schema")
	if err != nil || cfg.ExpectedDatabase != "Production" || cfg.ExpectedSchema != "My Schema" {
		t.Fatalf("unexpected target %q.%q, %v", cfg.ExpectedDatabase, cfg.ExpectedSchema, err)
	}
}

func TestLoadSafetyExceptions(t *testing.T) {
	for _, entry := range []string{
		"file: '*.sql', direction: down, code: HG001_DROP_TABLE, reason: example",
		"file: ../file.sql, direction: up, code: HG001_DROP_TABLE, reason: example",
		"file: file.sql, direction: all, code: HG001_DROP_TABLE, reason: example",
		"file: file.sql, direction: down, code: HG001_DROP_TABLE, reason: '  '",
		"file: file.sql, direction: down, code: HG001_DROP_TABLE",
		"file: file.sql, direction: up, code: HG010_TRANSACTION_CONTROL, reason: example",
		"file: file.sql, direction: up, code: HG_UNKNOWN, reason: example",
	} {
		path := writeConfig(t, "safety_exceptions:\n  - {"+entry+"}\n")
		if _, _, err := Load(LoadOptions{Args: []string{"--config", path}, LookupEnv: emptyEnv}); err == nil {
			t.Errorf("accepted invalid exception: %q", entry)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, rest, err := Load(LoadOptions{
		Args:      []string{},
		LookupEnv: emptyEnv,
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.MigrationsDir != DefaultMigrationsDir {
		t.Fatalf("MigrationsDir = %q, want %q", cfg.MigrationsDir, DefaultMigrationsDir)
	}
	if cfg.MigrationsType != MigrationTypeSQL {
		t.Fatalf("MigrationsType = %q, want %q", cfg.MigrationsType, MigrationTypeSQL)
	}
	if cfg.AdvisoryLockTimeout != DefaultAdvisoryLockTimeout {
		t.Fatalf("AdvisoryLockTimeout = %s, want %s", cfg.AdvisoryLockTimeout, DefaultAdvisoryLockTimeout)
	}
	if !cfg.ValidateUTF8 {
		t.Fatal("ValidateUTF8 = false, want true")
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %v, want empty", rest)
	}
}

func TestLoadFlagsOnly(t *testing.T) {
	cfg, rest, err := Load(LoadOptions{
		Args: []string{
			"--dsn", "postgres://user:pass@localhost/db",
			"--dir", "./db/migrations",
			"--type", "go",
			"--advisory-lock-timeout", "45s",
			"--validate-utf8=false",
			"up",
		},
		RequireDSN: true,
		LookupEnv:  emptyEnv,
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.DSN != "postgres://user:pass@localhost/db" {
		t.Fatalf("DSN = %q", cfg.DSN)
	}
	if cfg.MigrationsDir != "./db/migrations" {
		t.Fatalf("MigrationsDir = %q", cfg.MigrationsDir)
	}
	if cfg.MigrationsType != MigrationTypeGo {
		t.Fatalf("MigrationsType = %q, want %q", cfg.MigrationsType, MigrationTypeGo)
	}
	if cfg.AdvisoryLockTimeout != 45*time.Second {
		t.Fatalf("AdvisoryLockTimeout = %s", cfg.AdvisoryLockTimeout)
	}
	if cfg.ValidateUTF8 {
		t.Fatal("ValidateUTF8 = true, want false")
	}
	if !slices.Equal(rest, []string{"up"}) {
		t.Fatalf("rest = %v, want [up]", rest)
	}
}

func TestLoadFileOnly(t *testing.T) {
	path := writeConfig(t, `
dsn: postgres://from-file/db
migrations_dir: ./file-migrations
migrations_type: go
advisory_lock_timeout: 1m30s
validate_utf8: false
`)

	cfg, _, err := Load(LoadOptions{
		Args:       []string{"--config", path},
		RequireDSN: true,
		LookupEnv:  emptyEnv,
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ConfigPath != path {
		t.Fatalf("ConfigPath = %q, want %q", cfg.ConfigPath, path)
	}
	if cfg.DSN != "postgres://from-file/db" {
		t.Fatalf("DSN = %q", cfg.DSN)
	}
	if cfg.MigrationsDir != "./file-migrations" {
		t.Fatalf("MigrationsDir = %q", cfg.MigrationsDir)
	}
	if cfg.MigrationsType != MigrationTypeGo {
		t.Fatalf("MigrationsType = %q, want %q", cfg.MigrationsType, MigrationTypeGo)
	}
	if cfg.AdvisoryLockTimeout != 90*time.Second {
		t.Fatalf("AdvisoryLockTimeout = %s", cfg.AdvisoryLockTimeout)
	}
	if cfg.ValidateUTF8 {
		t.Fatal("ValidateUTF8 = true, want false")
	}
}

func TestLoadUsesHOLGUTConfig(t *testing.T) {
	path := writeConfig(t, "dsn: postgres://from-env-config/db\n")

	cfg, _, err := Load(LoadOptions{
		Args:       []string{},
		RequireDSN: true,
		LookupEnv:  mapLookup(map[string]string{EnvConfigPath: path}),
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ConfigPath != path {
		t.Fatalf("ConfigPath = %q, want %q", cfg.ConfigPath, path)
	}
	if cfg.DSN != "postgres://from-env-config/db" {
		t.Fatalf("DSN = %q", cfg.DSN)
	}
}

func TestLoadExpandsStringFields(t *testing.T) {
	path := writeConfig(t, `
dsn: $DB_DSN
migrations_dir: $MIGRATIONS_ROOT/sql
migrations_type: $MIGRATIONS_TYPE
advisory_lock_timeout: $LOCK_TIMEOUT
`)

	cfg, _, err := Load(LoadOptions{
		Args:      []string{"--config", path},
		LookupEnv: mapLookup(expansionEnv()),
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.DSN != "postgres://expanded/db" {
		t.Fatalf("DSN = %q", cfg.DSN)
	}
	if cfg.MigrationsDir != "/tmp/holgut/sql" {
		t.Fatalf("MigrationsDir = %q", cfg.MigrationsDir)
	}
	if cfg.MigrationsType != MigrationTypeSQL {
		t.Fatalf("MigrationsType = %q, want %q", cfg.MigrationsType, MigrationTypeSQL)
	}
	if cfg.AdvisoryLockTimeout != 5*time.Second {
		t.Fatalf("AdvisoryLockTimeout = %s", cfg.AdvisoryLockTimeout)
	}
}

func TestLoadFlagOverridesFile(t *testing.T) {
	path := writeConfig(t, `
dsn: postgres://from-file/db
migrations_dir: ./from-file
migrations_type: sql
advisory_lock_timeout: 10s
validate_utf8: false
`)

	cfg, _, err := Load(LoadOptions{
		Args: []string{
			"--config", path,
			"--dsn", "postgres://from-flag/db",
			"--dir", "./from-flag",
			"--type", "go",
			"--advisory-lock-timeout", "20s",
			"--validate-utf8=true",
		},
		RequireDSN: true,
		LookupEnv:  emptyEnv,
	})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.DSN != "postgres://from-flag/db" {
		t.Fatalf("DSN = %q", cfg.DSN)
	}
	if cfg.MigrationsDir != "./from-flag" {
		t.Fatalf("MigrationsDir = %q", cfg.MigrationsDir)
	}
	if cfg.MigrationsType != MigrationTypeGo {
		t.Fatalf("MigrationsType = %q, want %q", cfg.MigrationsType, MigrationTypeGo)
	}
	if cfg.AdvisoryLockTimeout != 20*time.Second {
		t.Fatalf("AdvisoryLockTimeout = %s", cfg.AdvisoryLockTimeout)
	}
	if !cfg.ValidateUTF8 {
		t.Fatal("ValidateUTF8 = false, want true")
	}
}

func TestLoadInvalidMigrationType(t *testing.T) {
	_, _, err := Load(LoadOptions{
		Args:      []string{"--type", "mongo"},
		LookupEnv: emptyEnv,
	})
	if !errors.Is(err, ErrInvalidMigrationType) {
		t.Fatalf("Load() error = %v, want ErrInvalidMigrationType", err)
	}
}

func TestLoadMissingRequiredDSN(t *testing.T) {
	_, _, err := Load(LoadOptions{
		Args:       []string{},
		RequireDSN: true,
		LookupEnv:  emptyEnv,
	})
	if !errors.Is(err, ErrMissingDSN) {
		t.Fatalf("Load() error = %v, want ErrMissingDSN", err)
	}
}

func TestLoadUnknownYAMLField(t *testing.T) {
	path := writeConfig(t, "unexpected: value\n")

	_, _, err := Load(LoadOptions{
		Args:      []string{"--config", path},
		LookupEnv: emptyEnv,
	})
	if err == nil {
		t.Fatal("Load() error = nil, want error")
	}
}

func TestMigrationTimeouts(t *testing.T) {
	path := writeConfig(t, "statement_timeout: $STATEMENT\nlock_timeout: $LOCK\n")
	load := func(enabled bool, flags ...string) (Config, error) {
		cfg, _, err := Load(LoadOptions{
			Args:              append([]string{"--config", path}, flags...),
			MigrationTimeouts: enabled,
			LookupEnv:         mapLookup(map[string]string{"LOCK": "250ms", "LIMIT": "45s"}),
		})
		return cfg, err
	}
	if _, err := load(false); err != nil {
		t.Fatalf("offline load requires deployment variables: %v", err)
	}
	if _, err := load(true); !errors.Is(err, domain.ErrInvalidMigrationTimeout) {
		t.Fatalf("missing variable: %v", err)
	}
	cfg, err := load(true, "--statement-timeout", "$LIMIT")
	if err != nil || cfg.StatementTimeout != 45*time.Second || cfg.LockTimeout != 250*time.Millisecond {
		t.Fatalf("merged timeouts: %v, %v; err=%v", cfg.StatementTimeout, cfg.LockTimeout, err)
	}
	cfg, _, err = Load(LoadOptions{MigrationTimeouts: true, LookupEnv: emptyEnv})
	if err != nil || cfg.StatementTimeout != 0 || cfg.LockTimeout != 0 {
		t.Fatalf("unconfigured timeouts: %v, %v; err=%v", cfg.StatementTimeout, cfg.LockTimeout, err)
	}
}

func TestInvalidMigrationTimeouts(t *testing.T) {
	for _, value := range []string{"", "0s", "-1s", "999us", "1.5ms", "25h", "invalid"} {
		t.Run(value, func(t *testing.T) {
			path := writeConfig(t, "lock_timeout: '"+value+"'\n")
			for _, args := range [][]string{{"--config", path}, {"--statement-timeout", value}} {
				_, _, err := Load(LoadOptions{Args: args, MigrationTimeouts: true, LookupEnv: emptyEnv})
				if !errors.Is(err, domain.ErrInvalidMigrationTimeout) {
					t.Fatalf("args %q: %v", args, err)
				}
			}
		})
	}
}

func TestLoadInvalidAdvisoryLockTimeout(t *testing.T) {
	_, _, err := Load(LoadOptions{
		Args:      []string{"--advisory-lock-timeout", "0s"},
		LookupEnv: emptyEnv,
	})
	if err == nil {
		t.Fatal("Load() error = nil, want error")
	}
}

func writeConfig(t *testing.T, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "holgut.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	return path
}

func emptyEnv(string) (string, bool) {
	return "", false
}

func mapLookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := values[key]

		return value, ok
	}
}

func expansionEnv() map[string]string {
	return map[string]string{
		"DB_DSN":          "postgres://expanded/db",
		"MIGRATIONS_ROOT": "/tmp/holgut",
		"MIGRATIONS_TYPE": "sql",
		"LOCK_TIMEOUT":    "5s",
	}
}
