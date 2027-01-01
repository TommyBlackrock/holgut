# PostgreSQL Migration Recovery

Use this runbook when a **transactional SQL Up** was interrupted and the
client cannot confirm the result. It does not cover `NoTransaction`, Batch,
`down`, `redo`, or Go callbacks with effects outside PostgreSQL. Those
need their own recovery checks. Even transactional SQL can have
non-rollbackable effects, such as [sequence increments](https://www.postgresql.org/docs/16/functions-sequence.html)
or operations on external systems. Account for those before choosing a retry.

## Rehearse Locally

With Go, Bash and a running local Docker engine:

```bash
make rehearse-recovery
```

This builds the current CLI and starts a fresh PostgreSQL 16 container with
temporary storage and an automatically assigned loopback port. It does not
use an existing database or your configured DSN. It may download the
PostgreSQL image and Go modules. The script removes its container and scratch
directory on normal exit and on Ctrl+C. A forced kill may leave a container;
identify it with `docker ps -a --filter label=org.holgut.purpose=recovery-rehearsal`
and verify its identity before removing it. Do not remove another active rehearsal.

The test injects two faults, each in its own schema, using the same SQL
migration. It reads `run_id` from the lifecycle log, then uses the built CLI
and a separate PostgreSQL connection to verify the evidence:

| Simulated fault | Filtered audit (newest first) | Status and database evidence | Decision |
| --- | --- | --- | --- |
| Connection closes before the COMMIT is sent | `started` | `pending`, empty `dbversion`, no history row or probe table | Rollback confirmed; run again |
| Server commits but the COMMIT reply is lost | `succeeded`, `started` | `applied`, matching `dbversion`, one history row and one probe row | Already applied; do not replay |

Both calls report `OUTCOME_UNKNOWN`. The rehearsal then verifies that the
first retry applies exactly once and that the second `up` changes nothing
**in this sandbox, where there is no other pending work**. No failure
injection is enabled in normal Holgut binaries.

## Collect Evidence

1. Pause competing deploys, scheduled runners and automated retries.
   Confirm the previous runner and its database session are no longer active.
   If you cannot establish that, stop. Do not use `up` to probe for readiness.
   Use the same reviewed migration files and the intended database and schema
   from the original deployment. Inspect the authoritative primary, not a
   potentially lagging replica; after an unclear failover, involve the DBA.
2. Find the `run_id` and migration version in the interrupted deployment's
   structured stderr logs (`--log-format=json`). Use the
   `migration_run_finished` event when available; `invocation_id` links its
   logs but is not an audit filter. With only `invocation_id`, find a
   correlated attempt log, or search audit by version and corroborate the
   run using deployment time, direction, actor and checksum. If the run is
   still ambiguous, do not guess by selecting the latest row.
3. Read the audit and status in the target context. `TARGET_DB`,
   `TARGET_SCHEMA`, `RUN_ID` and `VERSION` below refer to the original
   deployment. Set `HOLGUT_CONFIG` to the approved configuration file,
   using your normal secret injection. Keep DSNs and raw SQL out of tickets
   and logs.

   ```bash
   holgut audit --expect-database "$TARGET_DB" --expect-schema "$TARGET_SCHEMA" \
     --run-id "$RUN_ID" --version "$VERSION" --format json

   holgut status --expect-database "$TARGET_DB" --expect-schema "$TARGET_SCHEMA" \
     --strict --verbose --format json

   holgut dbversion --expect-database "$TARGET_DB" --expect-schema "$TARGET_SCHEMA"
   ```

   Audit is ordered by descending `event_id`. Follow `next_before_event_id`
   with `--before-event-id` when present. Match start and terminal records
   by version, direction and attempt. Also query by version without `--run-id`
   to check for a later attempt or rollback. An empty audit page or a start
   without a terminal event does not prove rollback. `dbversion` is the
   highest applied version, not proof that a particular step committed.
   Save the `status` output and exit code: strict mode can report problems
   with other versions, and it does not verify objects or data.
4. From a fresh read-only connection, confirm the target database and schema
   and check the objects and data the migration was supposed to change.
   Use schema-qualified catalog and data queries based on the reviewed SQL.
   Compare the live state with both the expected baseline and expected
   committed state. An object name alone is not enough: verify its definition
   and relevant data invariants. Do not run the migration SQL as a test.

## Decide Whether To Retry

| Evidence agrees | Action |
| --- | --- |
| Runner is stopped, no later attempt applied the version, audit shows an interrupted or failed attempt, and PostgreSQL is confirmed to be at the pre-migration state | Fix the original cause. With the same target and reviewed files, check `preflight --strict` and the pending plan. Retry only through the normal, serialized deployment workflow, and only if it will apply the intended pending work. Verify audit, status and real data afterward. |
| Matching `succeeded`, `applied` with the expected checksum, and the expected database changes are present | Record the earlier run as committed. Do not replay its SQL or use `redo`. Review the plan separately before allowing any remaining pending migrations to run. |
| Evidence is missing or contradictory, runner may still be active, history is changed/orphaned, target is uncertain, or effects cannot be verified | Keep deployments paused and escalate to the DBA or migration owner. Do not edit history, force a version, or retry based only on the exit code, `run_id` or a loose object check. |

For a `failed` history record, `status --strict` is expected to fail. Review
the cause and the actual rollback evidence; do not clear the stored failure
to make the check green. Commands like `audit` and `status` take separate
snapshots, so the pause on competing writers matters.
