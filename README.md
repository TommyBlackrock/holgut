# Holgut

Holgut is a database migration tool for Go projects.

It provides versioned SQL migrations, compiled Go migrations, PostgreSQL advisory locking,
checksum tracking, rollback support, status reporting, and a small command-line interface.

Holgut is currently in early MVP development. The first supported database is PostgreSQL.

## Status

This repository is being built toward a minimal project release first, then toward a broader
open source migration toolkit.

Current scope:

- PostgreSQL migrations.
- Timestamped SQL migration files.
- Explicit Go migrations through the Go API.
- `create`, `validate`, `plan`, `preflight`, `up`, `down`, `redo`, `resume`, `cancel`, `status`, `audit`, and `dbversion` commands.
- Advisory lock protection for migration runs.
- Optional transaction-local PostgreSQL statement and lock timeouts.
- Migration checksums and read-only history checks for CI with `status --strict`.
- Offline SQL validation with text, JSON and SARIF 2.1.0 reports.
- Append-only migration attempt events and structured text or JSON logs.
- Opt-in concurrent B-tree index migrations with catalog checks and explicit recovery.
- Opt-in PostgreSQL backfills with atomic per-batch checkpoints and dependency checks.
- UTF-8 validation for SQL migration files, enabled by default.
- UTC timestamps in public status output.

Out of scope for the MVP:

- Dynamic loading of Go migrations through `plugin.Open`.
- CDC, online data replication, and cutover orchestration.
- Multi-database transfer pipelines.
- MySQL, SQLite, ClickHouse, Cassandra, MongoDB, Elasticsearch, and Redis adapters.

These areas are planned as later modules, not as part of the first release.

## Requirements

- Go 1.26.2 or newer, matching the version declared in `go.mod`.
- PostgreSQL 16 is used by the integration test environment.
- Docker is optional, but recommended for running integration tests locally.

## Building

Build the CLI from source:

```bash
make build
```

Build the Docker image:

```bash
make docker-build
```

Run the test suite:

```bash
make test
```

Run PostgreSQL integration tests:

```bash
make test-integration
```

The integration suite checks concurrent runners, rollback on history write failures,
recovery after session loss, lost commit acknowledgements, and UTC timestamps across
time zones. To run it against
an existing instance, set `HOLGUT_TEST_POSTGRES_DSN` to a dedicated test database and run
`TZ=America/New_York go test -race -count=1 -v ./test/integration`. Tests create and
drop isolated schemas. The disconnect test terminates its own PostgreSQL session.
Without a test DSN these tests are skipped.

Run `make rehearse-recovery` to reproduce a disconnect before COMMIT and a
lost COMMIT reply on disposable PostgreSQL. See the
[PostgreSQL recovery runbook](docs/postgres-recovery.md) for how to reconcile
an interrupted run before retrying.

For a prebuilt CLI, see [GitHub Releases](https://github.com/TommyBlackrock/holgut/releases)
and the [release verification guide](docs/releasing.md). Use `holgut version`
to confirm the installed version; `holgut dbversion` reports the database's
migration version instead.

## Quick Start

Create a migration:

```bash
go run ./cmd/holgut create --dir ./migrations init_schema
```

This creates a timestamped file such as:

```text
migrations/20260701153000_init_schema.sql
```

Versions use UTC with one-second precision. In a shared directory, two
`holgut create` commands for the same second compete for one version, even
with different names. The losing command exits with code 1. Retry in the
next second. Holgut never overwrites a file or silently increments a version.

During creation, Holgut reserves the version with an empty directory named
`.holgut-<version>.lock`. An abrupt exit can leave this directory behind.
It is ignored by migration discovery and does not block later timestamps.
Separate checkouts do not share reservations; run `holgut validate` after merging.

Edit the migration:

```sql
-- +holgut Up
CREATE TABLE users (
    id bigint PRIMARY KEY,
    email text NOT NULL UNIQUE
);

-- +holgut Down
DROP TABLE users;
```

Check the completed file without connecting to a database:

```bash
go run ./cmd/holgut validate --dir ./migrations
```

Preview the pending migrations, then apply them:

```bash
export DB_DSN='postgres://user:password@localhost:5432/app?sslmode=disable'

go run ./cmd/holgut plan --dsn "$DB_DSN" --dir ./migrations
go run ./cmd/holgut up --dsn "$DB_DSN" --dir ./migrations
```

Inspect migration status:

```bash
go run ./cmd/holgut status --dsn "$DB_DSN" --dir ./migrations
```

Print the current database version:

```bash
go run ./cmd/holgut dbversion --dsn "$DB_DSN" --dir ./migrations
```

Roll back the latest applied migration:

```bash
go run ./cmd/holgut down --dsn "$DB_DSN" --dir ./migrations
```

Re-run the latest migration:

```bash
go run ./cmd/holgut redo --dsn "$DB_DSN" --dir ./migrations
```

## SQL Migrations

SQL migrations are stored as files with the following name format:

```text
<14-digit-version>_<name>.sql
```

Example:

```text
20260701153000_create_users.sql
```

Each SQL migration must contain exactly one `Up` section and one `Down` section:

```sql
-- +holgut Up
SELECT 1;

-- +holgut Down
SELECT 1;
```

Holgut executes each SQL section as a whole migration body. It does not split SQL manually by
semicolons, which avoids many parser edge cases around strings, functions, comments, and
PostgreSQL procedural blocks.

SQL migration files are validated as UTF-8 by default. This can be disabled when the raw file
bytes must be accepted as-is:

```bash
go run ./cmd/holgut up --dsn "$DB_DSN" --dir ./migrations --validate-utf8=false
```

NUL bytes are always rejected.

## Offline Validation

```bash
holgut validate --dir ./migrations
holgut validate --dir ./migrations --format json --strict
```

`validate` reads the same top-level `.sql` files as `up`. It never connects to a
database, executes SQL, or writes migration files. No DSN is required. It checks
the 14-digit filename prefix, duplicate versions, UTF-8 (unless disabled), NUL
bytes, and the presence, order, and contents of the two sections.

`create` produces a draft. Fill in both sections before validation or execution.
Comments and empty statements alone do not count as SQL. Comments before `Up`
are allowed, but SQL is not. A directive must occupy its own line outside
quoted strings, quoted identifiers, dollar-quoted bodies, and block comments.

Text (default), JSON and SARIF list findings in path, line, column, and code order.
Line and column numbers start at 1. JSON writes one report to stdout, including
when validation fails. For example, an empty directory produces:

```json
{
  "files": 0,
  "errors": 0,
  "warnings": 1,
  "findings": [
    {
      "path": "./migrations",
      "line": 1,
      "column": 1,
      "code": "HG_NO_FILES",
      "severity": "warn",
      "message": "no .sql migration files found"
    }
  ]
}
```

Use the built binary in CI to preserve exit codes. Warnings alone return
`0` unless `--strict` is set. Validation errors, unreadable directories, and
strict-mode warnings return `1`. Invalid arguments or configuration return
`2` with a diagnostic on stderr. Strict mode does not change the report.

### SARIF reports for CI

Run from the repository root so that file paths match the checkout:

```bash
holgut validate --dir ./migrations --format sarif --strict > holgut.sarif
```

Only `validate` supports `--format sarif`. Holgut writes one [SARIF 2.1.0](https://docs.oasis-open.org/sarif/sarif/v2.1.0/os/sarif-v2.1.0-os.html)
document to stdout, with the same findings and safety exceptions as JSON.
File results identify the rule, severity, SQL direction when known, and
one-based line and Unicode column. Directory diagnostics have no source line.
An analysis with no findings has an empty `results` array.

Paths inside the working directory are relative, URI-encoded and resolved
through symlinks. For files outside that directory, the report uses the
input filename relative to `%MIGRATIONSDIR%` instead of an absolute host path.
Keep migrations inside the checkout for [GitHub code scanning](https://docs.github.com/en/code-security/reference/code-scanning/sarif-files/sarif-support).

Holgut does not upload reports. Configure CI to collect a completed report
even when findings cause exit code `1`, and keep the validation exit status
as the check result. Do not redirect stderr into the report.

For GitHub Actions, use the [caller example](examples/github-actions/validate.yml)
in your repository's `.github/workflows` directory. Set the workflow ref and
`holgut-version` input to the same published version. The reusable workflow
verifies that release's archive against `SHA256SUMS`, runs strict validation,
and keeps `holgut-sarif` in the run's artifacts even when strict validation
finds problems. It runs on `pull_request` with read-only repository access,
no deployment secrets and no Code Scanning requirement. If a usage error
prevents report generation, the check fails without a SARIF artifact.

Keep database checks in a separate, trusted deployment job. Provide `DB_DSN`
through its deployment environment, never through a fork PR job:

```bash
holgut status --strict --format json --dir ./migrations --dsn "$DB_DSN"
holgut preflight --strict --format json --dir ./migrations --dsn "$DB_DSN" \
  --expect-database mydb --expect-schema public
```

Both commands can block deployment without applying migrations. The
`status --strict` command checks recorded history for drift and inconsistent
states; `preflight --strict` also checks the target and its readiness to write.
Treat exit `1` as a failed check and exit `2` as invalid usage or configuration.

## Migration Plans

`plan` and `up --dry-run` are equivalent. Unlike offline `validate`, they need a
DSN to compare local migrations with the applied history in PostgreSQL.

```bash
holgut plan --config ./holgut.yaml
holgut up --dry-run --config ./holgut.yaml --format json --strict
```

The report identifies the database, schema and effective search path, then
lists the current version, target version and pending migrations in order.
Each step includes its checksum and the safety findings for its **Up** section
only. The report does not include SQL bodies, connection strings or Go callbacks.
An up-to-date database returns an empty `pending` array.

The preview uses one read-only, repeatable-read transaction. It does not take
the migration advisory lock, create the history table, run SQL migrations or
invoke Go callbacks. The role needs schema access and, when the history table
exists, permission to read it. A missing table is different from an unreadable
one: a read error stops the plan. A schema with existing relations but no
history sets `untracked_schema` to `true` and produces a warning. Holgut does
not infer a baseline or mark any version as applied.

Changed checksums, missing applied versions and out-of-order migrations stop
planning. A forbidden transaction control statement returns the plan with
its findings and exit code `1`. With `--strict`, unsuppressed warnings also
return `1`. The same YAML safety exceptions apply as in `validate`. For safety,
`up --dry-run=false` and preview flags on a regular `up` are usage errors.

For SQL or compiled Go migrations, call `plan, err := migrator.Plan(ctx)`.
Check the error before using the result. A plan is a snapshot, not a rehearsal:
it cannot prove SQL validity, write permissions or execution time. A later
`up` rebuilds the plan against the current history under the advisory lock.

### PostgreSQL risk assessment

`plan`, `up --dry-run` and `preflight` report the risk of each pending **Up**
step. In JSON, inspect `pending[].risk_level` and `pending[].risks[]`. In Go,
use `PlanStep.RiskLevel` and `PlanStep.Risks`. Each operation includes its
source line, direct target, likely `lock_mode`, table `rewrite` risk and a
recommended action. For example, before changing a column type, look for
`ACCESS EXCLUSIVE` and `rewrite: "possible"`, then rehearse on representative data.

| Base risk | Examples |
| --- | --- |
| `low` | Creating a simple table |
| `medium` | Validating a constraint, building an index concurrently, bounded writes |
| `high` | Changing a column type, building a regular index, updating or deleting without `WHERE` |
| `critical` | Dropping a table or column, truncating a table |

Holgut looks up all distinct existing targets in one catalog query in the same
read-only snapshot as the history. Unqualified names follow the current search
path. [PostgreSQL planner statistics](https://www.postgresql.org/docs/16/catalog-pg-class.html)
provide `estimated_rows` and `estimated_bytes` (heap pages times block size,
excluding indexes and TOAST). These estimates can be stale. At **1 GiB or
1,000,000 rows**, `medium` rises to `high` and `high` to `critical`, once per
operation. The estimates describe the whole table, not the rows a write will touch.

Missing estimates are `null`, not zero. Check `statistics`: `unknown` for missing
statistics, `not_visible` for a missing or inaccessible name, `unresolved` for
an unparsed target, `partitioned_or_inherited` for parents, `unsupported` for
other relation kinds, `planned` for a name changed earlier in the plan, or
`not_applicable` when no estimate is needed. Holgut does not predict future
row counts, inspect trigger effects or run Go callbacks.
Unclassified operations and Go steps are `unknown`; a known `high` or `critical`
operation still takes precedence over `unknown` in a mixed step.

These are advisory estimates, not predictions of lock wait time. For most
[ALTER TABLE](https://www.postgresql.org/docs/16/sql-altertable.html) operations
Holgut conservatively reports `ACCESS EXCLUSIVE`; actual
[lock modes](https://www.postgresql.org/docs/16/explicit-locking.html) depend on the
subcommands. Risk levels do not change exit codes, `--strict` or execution.
Safety exceptions suppress matching findings, not the risk assessment.

### PostgreSQL dependencies

Before dropping or altering a table, check which objects refer to it. For
example, a preview of `DROP TABLE sales.customers` might include:

```text
    dependencies: 3
      foreign_key schema="sales" name="orders" constraint="orders_customer_fk"
      materialized_view schema="reports" name="customer_totals"
      view schema="sales" name="active_customers"
```

`plan`, `up --dry-run` and `preflight` return these objects in
`pending[].risks[].dependencies` (`OperationRisk.Dependencies` in Go).
For an incoming [foreign key](https://www.postgresql.org/docs/16/catalog-pg-constraint.html),
`name` identifies the referencing table. Each constraint is listed separately.
Views and materialized views appear once per target, even if they reference
several columns. The lookup shares the statistics query and read-only snapshot.

- `[]` means no visible dependencies of these kinds were found.
- `dependencies_partial: true` means the role lacks schema `USAGE` for some
  dependent objects. Their names are withheld even when the visible list is empty.
- `null` means the target was not checked, for example a new, missing,
  inaccessible or unsupported relation.

This is a table-level inventory of **direct** references to ordinary and
partitioned tables. It does not follow chains of views, expand a parent's
partitions, or predict which objects a particular column change or `CASCADE`
will affect. A listed dependency is a reason to review the operation, not a
guaranteed blocker. It does not change the risk level or `--strict` behavior.

### PostgreSQL object checks

`plan`, `up --dry-run` and `preflight` check names for recognized `CREATE TABLE`,
`ALTER TABLE`, `DROP TABLE` and `CREATE [UNIQUE] INDEX [CONCURRENTLY]` statements.
For example, if one pending migration creates `orders` and the next alters it,
the second operation reports `object: present (planned): Target table found.`
No migration SQL runs during this check.

In JSON, read `pending[].risks[].object_check` (`OperationRisk.ObjectCheck` in Go).
An omitted check means the operation or target was not recognized for this check.
`planned: true` means an earlier pending statement affects the result.

| Status | Meaning |
| --- | --- |
| `available` | The proposed table or explicit index name is free. |
| `present` | The required target exists. For an unnamed index only the target is checked. |
| `name_taken` | A relation already occupies the proposed name. |
| `missing` / `missing_schema` | The required relation or the explicitly named schema was not found. |
| `wrong_kind` | The name resolves to a different kind of relation. |
| `guarded` | A statement-level `IF EXISTS` or `IF NOT EXISTS` covers the missing or occupied name. |
| `permission_denied` / `unknown` | A required privilege is missing, or the role cannot inspect the name. |

Unqualified table creation uses the current schema. Existing targets follow
the effective [search path](https://www.postgresql.org/docs/16/ddl-schemas.html).
An [index name](https://www.postgresql.org/docs/16/sql-createindex.html) is checked
in its table's schema. `IF NOT EXISTS` does not verify definitions or cover a
missing index target. The stricter `NoTransaction` execution checks still apply.

Holgut tracks explicit table creation, table drops and named index creation
in pending Up order, assuming earlier statements succeed. It does not model
renames, standalone index drops, implicit indexes, schema or search path changes,
dynamic SQL or cascading effects. Checks use the preview role's schema access
and ownership, not every privilege a statement may require. They are advisory:
they do not change exit codes, `--strict`, or migration execution.

### Resolving migration conflicts

After merging branches, run `holgut validate` on the combined directory, then
`holgut status --strict` and `holgut plan` against each deployment target.
Validation can find duplicate SQL versions offline. Only a database comparison
can detect changes to applied history or a new migration below the current version.

| Diagnostic | What to check |
| --- | --- |
| `HG_DUPLICATE_VERSION` | Two files or Go registrations share a version. Identify which change, if any, is unpublished. |
| `HG_CHANGED_MIGRATION` | Compare the local and recorded checksums. Restore the original migration and put further changes in a new one. |
| `HG_ORPHANED_MIGRATION` | Restore the missing migration from the release that supplied the recorded version. |
| `HG_OUT_OF_ORDER` | A local change precedes the highest applied version. Review both migrations and their dependencies. |

For a duplicate or an out-of-order change, Holgut may suggest a UTC version
one second after the latest version it can see. Online planning includes failed
and rolled-back versions in this limit, but does not treat them as applied.
Offline validation sees only local files. The suggestion is not reserved.
**Use it only for an unpublished change that has never run in any environment.**
Recheck dependent versions (including `RequiresBatch`), validate and plan again.
If both branches have shipped, reconcile their histories before deploying.
Holgut never renumbers files, edits history or marks a conflict as applied.

In Go, use `errors.Is` with `holgut.ErrDuplicateMigrationVersion`,
`holgut.ErrChangedMigration`, `holgut.ErrOrphanedMigration` or
`holgut.ErrOutOfOrderMigration`. Use `errors.As` to inspect the conflict
without parsing the diagnostic text:

```go
var conflict *holgut.MigrationConflict
if errors.As(err, &conflict) {
    log.Printf("%s: version %s, local %q, other %q",
        conflict.Code(), conflict.Version, conflict.LocalName, conflict.OtherName)
}
```

## PostgreSQL Preflight

Use `plan` to review pending work with a read-only account. Run `preflight` with
the deployment role to check whether it can also maintain migration history.
Both commands use a read-only snapshot. Neither executes migrations, takes
the migration advisory lock, or creates the history table.

```bash
holgut preflight --config ./holgut.yaml --format json --strict
holgut up --config ./holgut.yaml
```

To guard against connecting to the wrong target, set these optional fields
in the same configuration file for both commands:

```yaml
expected_database: app
expected_schema: public
```

The equivalent flags are `--expect-database app --expect-schema public`.
These assertions compare exact names on every database command. They do not
change the database or set `search_path`. An explicitly empty name or an
environment variable that expands to an empty name is a configuration error.
Without assertions, Holgut uses the current database and first usable schema.

| Target | Required access for Holgut |
| --- | --- |
| Missing history or audit table | `USAGE` and `CREATE` on the schema to initialize the missing tables |
| Existing history | Schema `USAGE` and `SELECT`, `INSERT`, `UPDATE` on `holgut_schema_migrations` |
| Existing audit table | `SELECT` and `INSERT` on `holgut_migration_events`; no update or delete grant needed |
| Read-only commands | Schema `USAGE` and permission to read existing history and batch metadata; `status --verbose` and `status --strict` also need `SELECT` on existing audit events |
| `audit` | Schema `USAGE` and `SELECT` on `holgut_migration_events` when it exists; no access to current state or batch metadata needed |

Preflight checks the session's default read-only mode, recovery state, history
column types and nullability, and a usable unique key on `version`. An unusable
schema, active row-level security on history, or unreadable history stops the
check. Existing objects without history produce a warning, not an automatic
baseline. Use `--strict` to fail on warnings.

When history can be read, the report includes the plan, effective role and
any write issues (`preflight.role` and `preflight.write_issues` in JSON).
Write issues return exit code 1 even without `--strict`. If no reliable plan
can be built, the command writes a diagnostic to stderr instead.
In Go, use `migrator.Preflight(ctx)` and check the returned error. Target
checks expose `holgut.ErrPreflight` via `errors.Is`; database errors retain
their underlying cause. Use `holgut.Options.ExpectedDatabase` and
`holgut.Options.ExpectedSchema` for the same assertions.

`up`, `down`, and `redo` recheck the target on the lock-owning session and
qualify history writes with the resolved schema. Preflight does not guarantee
permissions on application objects or predict the effects of custom triggers,
constraints, or migration SQL. Do not persist session changes across migrations.

## SQL Safety Rules

`validate` checks both directions. Each SQL finding includes the file, line,
column, rule code, severity and direction (`up` or `down`). For example:

```text
migrations/20260701153000_init_schema.sql:8:1: warn HG001_DROP_TABLE [down]: DROP TABLE removes the table and its data; verify the recovery plan
```

| Code | What triggers it |
| --- | --- |
| `HG001_DROP_TABLE` | Dropping a table |
| `HG002_ALTER_TYPE` | Changing a column type, which may rewrite the table |
| `HG003_DROP_COLUMN` | Removing a column |
| `HG004_TRUNCATE` | Truncating a table |
| `HG005_UPDATE_WITHOUT_WHERE` | An update without an outer `WHERE` |
| `HG006_DELETE_WITHOUT_WHERE` | A delete without an outer `WHERE` |
| `HG007_CREATE_INDEX` | Creating an index without `CONCURRENTLY` |
| `HG008_NOT_NULL` | Adding a non-null column or setting `NOT NULL` |
| `HG009_EXCLUSIVE_LOCK` | An explicit `LOCK` using the default or `ACCESS EXCLUSIVE` mode |
| `HG010_TRANSACTION_CONTROL` | Taking over Holgut's transaction (error) |
| `HG011_REQUIRES_NO_TRANSACTION` | Concurrent index DDL without the file directive (error) |

**Warnings** are advisory. Use `validate --strict` in CI to fail on them.
To acknowledge an intentional warning, specify the exact file name, direction,
warning code and a non-empty reason in the YAML config. This applies to every
occurrence of that rule in the selected section.

```yaml
safety_exceptions:
  - file: 20260701153000_init_schema.sql
    direction: down
    code: HG001_DROP_TABLE
    reason: "Rollback removes the users table created by this migration."
```

**Transaction control** cannot be suppressed. Holgut rejects top-level
`BEGIN`, `START TRANSACTION`, `COMMIT`, `END`, `ROLLBACK`, `ABORT` and
`PREPARE TRANSACTION`. Savepoints and `ROLLBACK TO` are allowed.
`up` checks all pending Up sections before executing the first migration.
`down` checks the selected Down section. `redo` checks both before rolling back.
A blocked plan does not mark a version as failed. The Go API returns an error
matching `errors.Is(err, holgut.ErrTransactionControl)`.

These are static checks, not a PostgreSQL syntax checker or a sandbox. They
do not inspect dynamic SQL or quoted function bodies, determine whether a
`WHERE` is selective, predict lock duration, or compare files with database
history. Holgut never rewrites SQL.

## Concurrent Index Migrations

Ordinary SQL files and Go callbacks remain transactional. For a concurrent
index, put the following in its own versioned SQL file. Place the directive
once, before `Up`. Each section must contain exactly one statement.

```sql
-- +holgut NoTransaction
-- +holgut Up
CREATE INDEX CONCURRENTLY users_email_idx ON users (email);

-- +holgut Down
DROP INDEX CONCURRENTLY users_email_idx;
```

The supported pair is a named `CREATE [UNIQUE] INDEX CONCURRENTLY` on one
or more plain columns of a regular table, with optional `USING btree`, and
a matching `DROP INDEX CONCURRENTLY`. Use the same schema qualification
for the table and the drop target, or omit it on both. The schema must
match the history schema. Use ASCII identifiers or double-quoted, single-line
names up to 63 bytes. The index name in CREATE is not schema-qualified.
Expressions, predicates, custom sort options, other access methods, arbitrary
non-transactional SQL and Go callbacks are not supported in this mode.

`validate` checks the pair offline. `plan`, `preflight` and `up --dry-run`
mark these steps as `NoTransaction` (`no_transaction: true` in JSON).
The Go API exposes `PlanStep.NoTransaction` and `MigrationSummary.NoTransaction`.
Catalog checks run at execution time because a previous step can create
the table. Use one session-level lock ID for all runners and coordinate
external DDL separately: the advisory lock does not block unrelated clients.

**Ownership matters.** With `IF NOT EXISTS`, an existing valid, matching
index is accepted and a later Down can remove it. Without that clause,
an existing index is rejected. A missing index before a normal Down is
treated as drift even with `IF EXISTS`. An invalid, shadowed or mismatched
index is never automatically dropped or rebuilt.

### Recovering an interrupted attempt

Holgut persists `started` before running DDL on the locked connection.
It checks the catalog, executes the original SQL outside a transaction,
then checks the result. Only the version change and `succeeded` event
commit together. **DDL cannot roll back with the history write.** An
interrupted operation may have changed the schema even if the reported
version did not advance.

1. Stop competing deployments. Run `holgut status --verbose --format=json`
   against the intended target and inspect the last event, direction,
   checksum and run ID. Check the actual index, for example:

   ```sql
   SELECT i.indisvalid, i.indisready, i.indislive,
          pg_catalog.pg_get_indexdef(i.indexrelid)
   FROM pg_catalog.pg_index i
   WHERE i.indexrelid = pg_catalog.to_regclass('public.users_email_idx');
   ```

2. Compare schema, table, uniqueness and ordered columns with the original
   file. For `INDEX_INVALID` or `INDEX_MISMATCH`, investigate the failure
   and have the owner repair the object or restore the expected state.
   Never assume a name match or successful `IF NOT EXISTS` proves validity.
   See [PostgreSQL concurrent index builds](https://www.postgresql.org/docs/current/sql-createindex.html#SQL-CREATEINDEX-CONCURRENTLY).
3. For a terminal `failed` event, review the cause and retry the intended
   operation after repair. For an unmatched `started` event, first confirm
   the original process is no longer running. Normal writes are blocked.
   Use **only the interrupted direction**, including for a partial redo:

   ```bash
   holgut up --config holgut.yaml --resume-run "$RUN_ID"
   # For an interrupted Down, use down instead of up.
   ```

4. Resume checks the run, direction, current version, original file and
   database objects under the lock. It runs no migration SQL and does not
   advance to a later step. A proven postcondition completes the original
   attempt. A proven precondition closes it as failed (`NOT_APPLIED`, exit 1);
   review before a fresh run. An unverifiable result remains open. Check
   `status --verbose` again before continuing.

In Go, use a dedicated migrator with `Options.ResumeRunID` and call
`Up` or `Down`. Use `errors.Is` with `holgut.ErrOutcomeUnknown`,
`ErrRecoveryRequired`, `ErrNotApplied`, `ErrIndexInvalid` and
`ErrIndexMismatch`. `ErrRequiresNoTransaction` indicates a missing directive.

**Upgrading from A5:** existing transactional migrations need no new
privileges. The first concurrent index attempt upgrades the events table
under the lock. For restricted roles, run the following once as the owner
in the target schema before deploying. Keep all runners on the new version.

```sql
BEGIN;
ALTER TABLE holgut_migration_events
    ADD COLUMN no_transaction boolean NOT NULL DEFAULT false;
CREATE INDEX holgut_events_non_tx ON holgut_migration_events (event_id DESC)
    WHERE no_transaction;
COMMIT;
```

## Batched Migrations

Use a `Batch` migration for a large, keyed update that can safely become
visible in stages. **Only each batch is atomic.** Ordinary migrations keep
their existing transaction boundaries, even when you pass batch flags.

For example, add a new, initially empty `normalized_email` column in an
earlier migration. In `20261231120000_backfill_email.sql`:

```sql
-- +holgut Batch users id
-- +holgut Up
UPDATE users SET normalized_email = lower(email) WHERE id = ANY($1::bigint[]);
-- +holgut Down
UPDATE users SET normalized_email = NULL WHERE id = ANY($1::bigint[]);
```

The template accepts one UPDATE in each direction. Use unquoted lowercase
ASCII identifiers in the header, the same table and key in both statements,
and exactly the key predicate shown above. The assignment must target one
non-key column. Supported expressions are a column, an integer, NULL, a
column plus or minus a nonnegative integer, or lower/upper/btrim of a column.
Extra statements, arbitrary predicates and `NoTransaction` are rejected.
Holgut does not rewrite unbounded SQL or split an arbitrary file into chunks.

The target must be a visible, permanent PostgreSQL table in the current schema,
without inheritance, partitioning or active row-level security. The cursor
must be its single-column smallint, integer or bigint primary key. Use a
stable key and a trusted search path. The runner captures the maximum key at
the start of Up, locks the next ordered keys with `FOR UPDATE`, and passes
them as one array parameter. Down uses the original upper bound in reverse.
There is one worker and one partition (`all`), with no OFFSET or skipped locks.

This is **not** a snapshot. Deleted rows disappear; inserts above the upper
bound are excluded. Do not move keys or insert/reuse keys in the scanned
range. Coordinate concurrent writes, including late commits and triggers,
with the application. Design an idempotent update and a safe compensation.
Down in this example clears the new column; it cannot recover overwritten
values. Back up any data you need to restore.

### Running and resuming

```bash
holgut validate --dir ./migrations
holgut plan --dsn "$DB_DSN" --dir ./migrations
holgut up --dsn "$DB_DSN" --batch-size 500 --batch-limit 2 --batch-delay 100ms
holgut status --dsn "$DB_DSN" --verbose --format json
# Only when the version is incomplete:
holgut resume --dsn "$DB_DSN" --version 20261231120000 --batch-size 250
# Review and apply any later migrations separately:
holgut up --dsn "$DB_DSN"
```

| Flag | Default | Scope |
| --- | --- | --- |
| `--batch-size` | 1000 | Rows per transaction, 1 to 100000 |
| `--batch-limit` | 0 | Pause after N batches per step; 0 means unlimited |
| `--batch-delay` | 0 | Wait between commits, outside the transaction |
| `--batch-timeout` | 1h | Overall budget per batch step, including delays |
| `--batch-statement-timeout` | 30s | Transaction-local statement timeout |
| `--batch-lock-timeout` | 3s | Transaction-local lock timeout, not the advisory lock |

These flags apply to `up`, `down`, `redo`, and `resume`. In Go, configure
`holgut.Options{Batch: holgut.BatchOptions{Size: 500, Limit: 2}}`, inspect
`StatusRow.Batch`, and use `Migrator.Resume(ctx, version)` or
`Migrator.CancelBatch(ctx, version)`. Zero values select defaults.

- SIGINT/SIGTERM requests a stop at a transaction boundary. A deliberate
  pause returns exit code 1 (`errors.Is(err, holgut.ErrBatchPaused)`), so
  deployment scripts cannot mistake partial progress for success.
- `holgut cancel --dsn "$DB_DSN" --version 20261231120000` marks a stopped
  batch cancelled under the same advisory lock. It does not kill a running
  session, undo committed rows, discard the cursor, or unblock later steps.
- After a failure, repair the cause first. After a disconnect or an unknown
  commit outcome, inspect `status --verbose` and confirm the previous runner
  has stopped. A stale `running` checkpoint can be resumed. Never edit the
  migration, replace the target table or reset the cursor to force a retry.
- `resume` continues only the specified unfinished version in its stored
  direction, including after cancellation. A paused Down still has an
  applied history row. After resuming the Down half of a redo, run `up`
  separately. A completed Up is skipped by subsequent `up` runs.

### Progress and dependencies

The first Batch creates `holgut_batch_progress` and `holgut_batch_events`.
Grant schema CREATE for bootstrap, SELECT and INSERT on both tables, and
UPDATE on progress. Keep both tables with migration history when backing up.
The data change and revision-checked cursor commit together. Only the final
batch also commits the version change and success event. Progress includes
direction, state, cursor, upper bound, rows processed, batch count, failures,
run ID and UTC update time. Logs include elapsed time, rows per second and
an approximate ETA from PostgreSQL statistics when available. The batch
journal records control actions, size and delay. A paused attempt ends with
`BATCH_PAUSED` in the migration audit, not an applied version.

Declare a dependency before Up in a **later** SQL file, for example:

```sql
-- +holgut RequiresBatch 20261231120000
-- +holgut Up
ALTER TABLE users ALTER COLUMN normalized_email SET NOT NULL;
-- +holgut Down
ALTER TABLE users ALTER COLUMN normalized_email DROP NOT NULL;
```

Offline validation requires an earlier Batch file. At runtime, an unfinished
batch blocks normal migration runs and planning. A dependent step rechecks
completion before executing. Missing or unreadable progress, a changed
file or a different target table must be investigated, not bypassed.
Completion does not prove a business invariant: verify NULLs and new writes
before adding the constraint. Rehearse with representative data and measure
application latency, WAL and replication lag before choosing production limits.

## Go Migrations

Go migrations are supported through the public Go API.

This mode is intended for projects that want migrations compiled together with the application or
with a custom migration binary. Holgut does not load Go migrations dynamically in the MVP.

Example:

```go
package main

import (
	"context"
	"database/sql"
	"log"

	"github.com/TommyBlackrock/holgut/pkg/holgut"
)

func main() {
	ctx := context.Background()

	migrator, err := holgut.OpenWithGoMigrations(
		ctx,
		"postgres://user:password@localhost:5432/app?sslmode=disable",
		holgut.Options{},
		[]holgut.GoMigration{
			{
				Version: "20260701153000",
				Name:    "create_users",
				Up: func(ctx context.Context, tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `
CREATE TABLE users (
    id bigint PRIMARY KEY,
    email text NOT NULL UNIQUE
);`)

					return err
				},
				Down: func(ctx context.Context, tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, "DROP TABLE users;")

					return err
				},
			},
		},
	)
	if err != nil {
		log.Fatal(err)
	}
	defer migrator.Close()

	if _, err := migrator.Up(ctx); err != nil {
		log.Fatal(err)
	}
}
```

Go migrations run inside the same transaction and version-table flow as SQL migrations.
Callbacks must not commit, roll back, or issue transaction-control SQL. Return
an error to request rollback. Offline validation does not inspect Go code.

## Configuration

Holgut CLI configuration can be supplied with flags, a YAML file, or defaults.

Precedence:

```text
flags > YAML config > defaults
```

Example `holgut.yaml`:

```yaml
dsn: $DB_DSN
migrations_dir: ./migrations
migrations_type: sql
advisory_lock_timeout: 30s
statement_timeout: 2m
lock_timeout: 3s
validate_utf8: true
```

Use it with:

```bash
go run ./cmd/holgut up --config ./holgut.yaml
```

The config file can also be selected with:

```bash
export HOLGUT_CONFIG=./holgut.yaml
```

Environment variables in string fields are expanded with `$VAR` syntax.

## CLI Reference

```text
holgut create [flags] <name>
holgut validate [flags] [--format text|json|sarif] [--strict]
holgut plan [flags] [--format text|json] [--strict]
holgut preflight [flags] [--format text|json] [--strict]
holgut up [flags] [--dry-run [--format text|json] [--strict] | --resume-run <id>]
holgut down [flags] [--resume-run <id>]
holgut redo [flags]
holgut resume --version <14-digit-version> [flags]
holgut cancel --version <14-digit-version> [flags]
holgut status [flags] [--strict] [--verbose] [--format text|json]
holgut audit [flags] [--run-id id] [--version version] [--limit n] [--before-event-id id] [--format text|json]
holgut dbversion [flags]
holgut version
```

Common flags:

```text
--config <path>                 YAML config path
--dsn <dsn>                     PostgreSQL DSN, required for DB commands
--expect-database <name>        require this exact database name
--expect-schema <name>          require this exact current schema
--dir <path>                    migrations directory, default ./migrations
--type <sql|go>                 migration type, default sql
--validate-utf8=<true|false>    validate SQL migration files as UTF-8
--advisory-lock-timeout <dur>   wait for a migration lock, default 30s
```

Exit codes:

```text
0   success
1   execution or check failure, including strict warnings or inconsistent status
2   usage or configuration error
```

`dbversion` intentionally prints only the version string, followed by a newline. This makes it
suitable for shell scripts.

`status` and `dbversion` do not create history. When it is absent, local
migrations are pending and the current version is empty.

## Advisory Lock Timeout

`up`, `down`, `redo`, `resume`, and `cancel` wait up to 30 seconds by default to check out a connection
and acquire the PostgreSQL advisory lock. The limit does not apply to opening the
initial database connection, loading files, running migrations, or waiting for table locks.
The command keeps a single session for the lock and all transactions, including both
steps of `redo`. It works with a pool limited to one connection.

```bash
holgut up --config ./holgut.yaml --advisory-lock-timeout 5s
```

The flag overrides YAML `advisory_lock_timeout`. Both require a positive Go duration.
In the Go API, set `holgut.Options{AdvisoryLockTimeout: 5 * time.Second}`. Zero selects
the default; negative values are rejected. A lock wait timeout matches both
`errors.Is(err, holgut.ErrAdvisoryLockTimeout)` and `errors.Is(err, context.DeadlineExceeded)`.
An earlier caller deadline or cancellation takes precedence. The CLI handles SIGINT
and SIGTERM by canceling the operation and attempting to release the lock.

Use a direct PostgreSQL connection or a session pool. PgBouncer transaction pooling
does not support session-level advisory locks. All runners managing the same history
must use the same lock ID. Do not release Holgut's lock from a migration.

## Transactional Migration Timeouts

For ordinary SQL and Go migrations, set a time limit per PostgreSQL
statement and a separate limit per lock acquisition. For example:

```bash
holgut up --config ./holgut.yaml --statement-timeout 90s --lock-timeout 2s
```

| CLI flag | YAML key | Go option |
| --- | --- | --- |
| `--statement-timeout` | `statement_timeout` | `Options.StatementTimeout` |
| `--lock-timeout` | `lock_timeout` | `Options.LockTimeout` |

Flags override YAML independently. Use Go durations in whole milliseconds
from `1ms` to `24h`. Omit a setting (zero in the Go API) to inherit the
session's value. Explicit zero is rejected in YAML and on the CLI. Invalid
Go options match `errors.Is(err, holgut.ErrInvalidMigrationTimeout)`.

Holgut sets the limits locally inside each transaction for `up`, `down`
and both halves of `redo`. They also cover the version and success event
writes in that transaction. Commit or rollback restores the previous
settings. Neither limit bounds an entire migration, time spent in Go code,
waiting for Holgut's advisory lock, or operations outside that transaction.
Use a shorter lock timeout than statement timeout to distinguish contention
from long execution. The audit records the PostgreSQL SQLSTATE, such as
`55P03` for a lock timeout or `57014` for a cancelled statement.

Batch steps use their own `--batch-statement-timeout` and `--batch-lock-timeout`.
Concurrent indexes run outside a transaction and retain the session's
settings. The two flags above are not accepted for dry runs or recovery.

## Migration State

Holgut stores migration state in the database in a service table named:

```text
holgut_schema_migrations
```

The state table tracks:

- migration version;
- migration name;
- checksum;
- status;
- apply timestamp;
- update timestamp;
- duration;
- last error code for new failures (older rows may contain error messages).

The `status` command merges filesystem migrations and database records. It can report pending,
applied, failed, rolled back, changed, and orphaned migrations.

For ordinary transactional migrations, if a `down` transaction fails and rolls back, the migration stays applied. Holgut returns the
error without changing the recorded version or checksum. A subsequent `up` skips that version.
The same rule applies to the first step of `redo`. If the rollback succeeds but reapplying
the migration fails and rolls back, the migration is marked failed and can be retried with `up`.

All public status timestamps are formatted in UTC.

### Checking History in CI

```sh
holgut status --dsn "$DB_DSN" --dir ./migrations --strict --format=json
```

Plain `status` is informational. With `--strict`, Holgut prints the full report
to stdout, lists affected versions on stderr and exits with code 1 if it finds:

- a changed, orphaned, failed or unrecognized migration state;
- a pending or rolled-back version below the latest applied version;
- an unfinished batch or a completed checkpoint inconsistent with its direction;
- a `NoTransaction` start without a terminal event. Check for a live runner
  before attempting recovery.

New pending versions and ordinary rollbacks above the current version are fine.
A failed transactional Down does not invalidate an applied migration. The check
uses one read-only snapshot, takes no migration lock and never runs migration SQL.
Add `--verbose` to include the latest event in the output. The JSON schema stays
at version 1. In Go, pass the complete result of `m.StatusVerbose(ctx)` to
`holgut.CheckStatus(rows)` after checking the read error. Use `errors.Is` to
identify individual causes such as `holgut.ErrChangedMigration`.

This checks recorded history, not the live schema or whether all migrations
have been deployed. On a fresh database, pending files alone pass. Use
`preflight --strict` to also flag an existing schema without migration history.

## Migration Audit

`holgut_schema_migrations` stores the current state. Holgut only appends to
`holgut_migration_events`, in the same schema. Each actual attempt to run an
SQL or Go migration gets a start event and, when the outcome is known and
the session is available, a terminal event. A no-op, a rejected plan and
read-only commands do not record attempts.

```bash
holgut up --config holgut.yaml --log-format=json --actor release-ci --environment staging
holgut status --config holgut.yaml --verbose
holgut status --config holgut.yaml --verbose --format=json
```

The CLI writes structured run and attempt logs to stderr (text by default); stdout
reports committed steps in execution order, including partial progress on
failure. `up`, `down` and `redo` accept `--actor`, `--environment`, `--trace-id`
and `--git-sha`. Labels are public identifiers, not authenticated identities.
They accept 1-128 ASCII letters, digits or `_.@+-`; the Git revision accepts
7-64 hexadecimal characters and defaults to the Holgut build revision when
available. The actor defaults to the PostgreSQL role, which is also recorded
separately. The host is the server address or `local` for Unix sockets.
Use non-sensitive labels and migration names. Holgut logs neither the DSN
nor SQL bodies, arguments or raw callback errors. New failure records store
a SQLSTATE or a safe category. Treat errors returned by the Go API as private.

### Run Lifecycle Logs

For `up`, `down`, `redo`, `resume` and `cancel`, Holgut logs
`migration_run_started` before loading migrations and `migration_run_finished`
after the attempt to release the advisory lock. The same `invocation_id`
links both events and any intermediate attempt or batch progress logs.
Go callers can use `Options.Logger` and read `Report.InvocationID` even if
the call fails before it obtains a `run_id`. Argument and database-open errors
in the CLI occur before the migration run. Read-only previews do not emit
lifecycle events.

The finish event includes the total duration and counts of planned, applied
and rolled-back steps. `lock_wait_ms` is present if acquisition was attempted
and includes pool checkout. A failure includes its phase in `stage` and a
safe `error_code`. `lock_release_failed` flags a cleanup failure without
discarding committed counts. In addition to `succeeded` and `failed`, the
result distinguishes `noop`, `canceled`, `paused` and `unknown`. Abrupt process
termination can leave a start event without a finish event.

`run_id` still identifies the database audit run; `--resume-run` can reuse it
while getting a fresh `invocation_id`. Neither lifecycle event is written to
the audit table. Output on stdout and exit codes are unchanged.

### Prometheus Metrics

Metrics are off by default. To scrape a running migration from the same host:

```bash
holgut up --config holgut.yaml --metrics-addr 127.0.0.1:9091
curl http://127.0.0.1:9091/metrics  # Run in another terminal while Holgut is running.
```

The flag is available on mutating commands, not on previews. The CLI only
binds loopback, reports the bound address on stderr, and exits without waiting
for a scrape. An unavailable listener fails the command before it connects
to PostgreSQL. Short-lived invocations can be missed, and each starts with
fresh counters. For continuous scraping, keep a `holgut.Metrics` in a
long-lived Go process, pass its address as `Options.Metrics`, and mount its
`Handler()` at `/metrics`. The handler does not access the database.

| Metric | Meaning |
| --- | --- |
| `holgut_migrations_applied_total` | Confirmed Up steps. |
| `holgut_migrations_rolled_back_total` | Confirmed Down steps. |
| `holgut_migration_duration_seconds` | Histogram for confirmed steps, labeled by `direction` (`up` or `down`). |
| `holgut_active_advisory_locks` | Acquired locks still managed by this process, including cleanup. |

Failed, paused, no-op and unconfirmed steps are not counted. A partial
`redo` still counts its confirmed Down. The gauge is process-local, not a
cluster-wide inspection of PostgreSQL locks. The endpoint uses the
[Prometheus text format](https://prometheus.io/docs/instrumenting/exposition_formats/)
without exporting migration names, DSNs or SQL.

Import the [Holgut Migrations dashboard](docs/grafana/holgut-migrations.json)
into Grafana and select the Prometheus data source that scrapes Holgut. It
shows confirmed step counts, active advisory locks and p95 step duration from
the histogram. It only reflects scraped samples; use long-lived Go processes
for continuous monitoring.

### OpenTelemetry Tracing

Tracing and network export are disabled by default. To send OTLP/HTTP
traces to a collector, set the full traces URL for the invocation:

```bash
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:4318/v1/traces \
  holgut up --config holgut.yaml --log-format=json
```

Use HTTPS for remote collectors. The generic `OTEL_EXPORTER_OTLP_ENDPOINT`
alone does not enable Holgut tracing. The CLI exports as service `holgut`
and gives the exporter up to two seconds to flush at exit. Delivery is
best effort; an unavailable collector does not change stdout, the exit
code or the migration outcome.

The CLI command span contains the migration run or read operation.
A write run contains spans for advisory lock acquisition (including
pool checkout) and each migration step. Spans carry the migration
version and direction, and safe error codes instead of driver messages.
Holgut does not add DSNs, SQL, parameters or raw error messages to spans.
Structured logs use `otel_trace_id` and `otel_span_id` to correlate the
run and individual attempts. The audit `trace_id` remains a separate
operator label supplied with `--trace-id`.

For the Go API, pass the application's `trace.Tracer` as
`holgut.Options.Tracer`. Holgut uses the incoming context as the parent
and does not configure or shut down the application's tracer provider.
See the [OpenTelemetry Go instrumentation guide](https://opentelemetry.io/docs/languages/go/instrumentation/).

### Read-Only Health Endpoint

Run a separate server with read-only database credentials:

```bash
holgut health --config holgut.yaml --health-addr 127.0.0.1:8081 --health-timeout 2s
curl -i http://127.0.0.1:8081/livez
curl -i http://127.0.0.1:8081/readyz
```

- `GET /livez` returns 200 if the HTTP server responds, independent of PostgreSQL.
- `GET /readyz` returns 200 if the database and source are readable, migration
  history is consistent, and the highest applied version matches the highest
  local version. A fresh database with no migrations and no untracked objects
  can be ready; a database with pending migrations is not.
- An unready response is HTTP 503 with `ready`, `database_connected`,
  `current_version`, `expected_version` and `reasons`. Versions are empty when
  unavailable or when there is no version. Reasons include `database_unavailable`,
  `timeout`, `version_mismatch`, `failed_migration`, `changed_migration`,
  `orphaned_migration` and `recovery_required`.

Readiness reads history and audit events from one read-only database snapshot.
It does not run migrations or Go callbacks, acquire the migration lock,
create tables, or compare arbitrary schema objects with SQL definitions.
Use a role with schema access and read access to existing history, audit and
batch metadata. A concurrent readiness request returns `503 probe_busy`; it
does not start a second database check. The server keeps running if the DB
is down. Responses never include SQL, credentials, or raw errors.

In Kubernetes, use `/livez` for liveness and `/readyz` for readiness.
To let the kubelet reach the server on the pod IP, explicitly bind
`--health-addr 0.0.0.0:8081` and restrict access with network policy.
The server does not provide TLS or authentication. See
[Kubernetes probes](https://kubernetes.io/docs/concepts/workloads/pods/probes/).
For Go applications, use `Migrator.Health(ctx)` or mount
`Migrator.HealthHandler(timeout)` in your HTTP server.

### Webhook Notifications

To opt in, provide a receiver URL on a write command and inject
`HOLGUT_WEBHOOK_SECRET` through your secret manager:

```bash
holgut up --config holgut.yaml --webhook-url https://gateway.example/migrations
```

Holgut POSTs one `migration_run_finished` event per migration invocation, after
advisory-lock cleanup. It includes invocation and audit IDs (when assigned),
command, outcome, UTC time, duration, step counts and a safe error code.
Read-only commands, CLI usage errors, and connection errors before a run do
not send notifications.

The `X-Holgut-Signature-256` header is `sha256=` followed by the hex HMAC-SHA256
of the exact request body. Verify it with a constant-time comparison, then
deduplicate using the signed `invocation_id` in the body, also supplied as
`X-Holgut-Delivery`. Retries use the same ID and payload. Use a receiver or
gateway to route notifications to Slack, Telegram or email; Holgut does not
send provider-specific payloads.

Remote destinations require HTTPS; only literal loopback IPs may use HTTP.
URLs cannot contain credentials, query parameters or fragments. Redirects
are not followed. A `2xx` response acknowledges delivery. Holgut retries
transport failures, `408`, `429` and `5xx` with backoff, respecting
`Retry-After` within a three-second total budget and at most three attempts.
Delivery is best effort, can produce duplicates and does not change migration
state or exit codes. The final delivery result is logged when a logger is
configured and counted in `holgut_webhook_deliveries_total` when metrics
are enabled.

In Go, create a destination with `holgut.NewWebhook(endpoint, secret)`
and pass it as `holgut.Options.Webhook`.

### Audit History

Use `holgut audit` to inspect the migration journal independently of current
state. It does not load migration files, acquire the advisory lock or create
tables. It reads the migration event journal, not the separate Batch journal.

```bash
holgut audit --dsn "$DB_DSN" --limit 20
holgut audit --dsn "$DB_DSN" --run-id "$RUN_ID" --version 20260701153000 --format json
```

Filters match exactly and can be combined. Pages are ordered by descending
`event_id`, with a default limit of 50 and a maximum of 500. To read the next
page, keep the same filters and pass the returned cursor as
`--before-event-id`. The cursor is exclusive. Each page uses its own
read-only snapshot; a cursor does not freeze the journal across requests.
Timestamps are in UTC.

JSON output has `schema_version: 1`, `journal_exists` and an `events` array.
`next_before_event_id` is present only when more events match. A missing
journal returns `journal_exists: false` and an empty array, not an error.
In Go, call `Migrator.AuditHistory(ctx, holgut.AuditHistoryQuery{...})`
and pass `NextBeforeEventID` back as `BeforeEventID` for the next page.

Attempts are numbered per version and direction across runs. A successful
`redo` records two pairs: down, then up.

- `started` commits before the migration begins. If it cannot be written,
  Holgut does not execute the migration.
- `succeeded` commits with the state change and, for transactional
  migrations, the migration itself. See the separate DDL guarantee above.
- `failed` is recorded after rollback, a confirmed index failure, or a
  batch attempt that stopped short of completion. For an intentional pause
  the code is `BATCH_PAUSED`; previously committed batches remain durable.
  For example, a failed down can leave a version applied. If the failure
  event cannot be written, Holgut returns both errors to the caller.
- A start without a terminal event can mean a running migration, an
  interruption or failed audit delivery. If commit acknowledgement is lost,
  Holgut does not assume rollback. Check the run, version history and actual
  database objects before retrying. Do not treat an unmatched start as failure.

Verbose status reads the last event per version in the same snapshot as the
current state. JSON status uses `schema_version: 1`; `latest_event` is omitted
without `--verbose` or when there is no matching event. In Go, use
`Migrator.StatusVerbose(ctx)`, `StatusRow.LatestEvent` and `Report.RunID`.
`Options.Logger` accepts a `*slog.Logger`; nil disables library logging, not
database events. Check `errors.Is(err, holgut.ErrOutcomeUnknown)` before retrying.

**Upgrading:** run `preflight` first. The next write command creates missing
tables under the advisory lock, without backfilling events or changing past
versions. For restricted deployments, have the schema owner initialize the
tables first and grant the deployment role the access listed above. Keep
table ownership separate from the deployment role. Holgut does not prune
events; plan storage and archival accordingly.

#### Append-only protection

New `holgut_migration_events` and `holgut_batch_events` tables reject
`UPDATE`, `DELETE` and `TRUNCATE` with SQLSTATE `55000`. They still accept
inserts. The statement-level triggers fire in all
[session replication modes](https://www.postgresql.org/docs/16/sql-altertable.html).
The migration state and batch progress tables remain mutable.

Existing installations keep working without a schema upgrade. To protect
their existing journals, stop migration runners and run
[protect-audit-journals.sql](docs/sql/protect-audit-journals.sql) as the
journal owner in a dedicated PostgreSQL session. Set `search_path` to the
intended Holgut schema before running the script. It is repeatable, preserves
existing rows, and protects the Batch journal only if it exists. It may
briefly block other access while installing the guards; lock waits time out
after five seconds. This is an administrative script, not a Holgut migration.

Give deployment roles only the journal privileges they need. An owner or
superuser can disable or replace the guard or remove the table. This protects
against ordinary SQL mutations, not a privileged actor, and does not replace
external audit storage.

## Development

Run all tests:

```bash
make test
```

Run package tests repeatedly when changing planning or source-loading logic:

```bash
go test ./internal/source ./internal/engine ./pkg/holgut -count=10
```

Run race tests in the same mode used by CI:

```bash
make test-race
```

Run integration tests with PostgreSQL:

```bash
make test-integration
```

Build the CLI:

```bash
make build
```

Build the Docker image:

```bash
make docker-build
```

### Migration History Benchmarks

Run `make bench` without PostgreSQL. Each operation processes an entire history
of 100, 1,000 or 5,000 versions. The two packages run sequentially. Fixture
generation, temporary directory cleanup and database access are not timed.

- `BenchmarkSQLHistory/files=N/All` reads short SQL files, parses both sections,
  checks safety rules and computes checksums. Each file inserts one item in
  Up and deletes it by ID in Down.
- `BenchmarkSQLHistory/files=N/Validate` scans the same directory and checks the
  validation report. It does not retain migration bodies or compute checksums.
- `BenchmarkPlanHistory` calls `Engine.Plan` with sorted, in-memory migrations
  and 0%, 90% or 100% already applied. It measures planning, not CLI latency.

For comparisons, use the same Go version, hardware and filesystem, record
the commit and keep the raw output from each run:

```bash
go test -run '^$' -bench 'History$' -benchmem -p 1 -count 5 ./internal/source ./internal/engine
```

Compare `ns/op`, `B/op` (bytes allocated, not peak memory) and `allocs/op`.
File reads can benefit from the OS cache. The PostgreSQL integration suite
checks query counts separately with one and 100 applied versions.

## Project Layout

```text
cmd/holgut                  CLI entry point
internal/adapter/postgres   PostgreSQL store, lock, and driver integration
internal/config             CLI configuration loader
internal/domain             Core domain types
internal/engine             Migration planning and execution engine
internal/generator          Migration file generator
internal/source             SQL and Go migration sources, offline SQL validation
internal/sqlparser          SQL migration section parser
internal/sqlsafety          SQL risk warnings and transaction boundary checks
pkg/holgut                  Public Go API
test/integration            PostgreSQL integration tests
```

## Reliability Model

Holgut keeps migration execution deliberately conservative:

- one global advisory lock per migration run;
- atomic migration and history writes by default; explicit reconciliation for concurrent indexes;
- bounded commits and resumable progress for explicit Batch files;
- failed applications recorded without overwriting an applied version;
- checksum comparison for applied migrations;
- out-of-order and orphaned migration guards;
- UTC status timestamps;
- no manual SQL statement splitting.

This does not replace backup, restore validation, production rehearsals, or operational cutover
planning. Those safety workflows are planned as later Holgut Safety features.

## Roadmap

The implementation roadmap is maintained in `ROADMAP.md`.

Near-term MVP work:

- complete project documentation;
- add Makefile targets;
- add CI checks;
- add release build artifacts;
- tighten CLI integration smoke tests.

Later work:

- safety checks and rehearsal mode;
- backup and restore gates;
- performance verification;
- additional database adapters;
- transfer and cutover modules outside the core migration engine.

## Contributing

Contributions are welcome after the initial MVP is stabilized.

Before sending a change:

- run `go test ./...`;
- keep migration engine changes covered by focused unit tests;
- add integration tests for behavior that depends on PostgreSQL;
- keep public API changes small and documented;
- discuss large feature proposals before implementation.

## Security

Do not open public issues for sensitive security problems in released versions.

Until a dedicated security policy is added, report security concerns directly to the repository
maintainer.

## License

See `LICENSE`.
