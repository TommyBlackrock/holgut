# PostgreSQL Batch Resume Qualification

This regression test verifies checkpoint recovery and dependency ordering on
a reproducible PostgreSQL dataset. It reports timings for diagnosis, not
performance targets.

## Reproduce

Use a dedicated test PostgreSQL instance (CI uses PostgreSQL 16). Set
`HOLGUT_TEST_POSTGRES_DSN` to that instance using the setup in
[Building](../README.md#building), then run:

```bash
go test -mod=readonly -race -count=1 -v \
  -run '^TestPostgresBatchResumeLargeDataset$' ./test/integration
```

The test creates and drops its own schema. It loads 100,003 rows with
sparse signed integer keys and a 128-byte payload, cancels the first run
after three commits of 2,048 rows, then resumes from the saved cursor
with chunks of 4,096 rows. It compares all keys and counters, including
an extra row inserted beyond the original high-water mark while paused.

The dependent migration drops the old payload column. While Batch is paused,
an ordinary `up` must refuse to proceed, the column must still exist, and
the dependent migration must not have a start event. `resume` completes
only the Batch migration. The next `up` applies the dependent migration,
and the audit journal must put Batch success before the dependent start.

## Read the Timings

An independent transaction locks the first key required by `resume`.
The test waits for PostgreSQL to identify the blocker via
[`pg_blocking_pids`](https://www.postgresql.org/docs/16/functions-info.html)
and samples the elapsed wait from
[`pg_locks.waitstart`](https://www.postgresql.org/docs/16/view-pg-locks.html)
before releasing the lock. That sample is a **lower bound** on server-side
lock wait, not the total wait. There is no fixed sleep to simulate a lock.

The client separately measures the first key selection, including SQL
execution and network time, and every resumed chunk from `BEGIN` to the
acknowledged `COMMIT`, including checkpoint and audit writes when applicable.
The first chunk is reported separately from the other 22 chunks.

Example local run: PostgreSQL 16.14 in Docker on macOS arm64, Go race detector
enabled, no application traffic:

| Measurement | Result |
| --- | ---: |
| Sampled server lock wait (lower bound) | 8.3 ms |
| First key selection (including lock wait) | 17.2 ms |
| First resumed chunk | 30.8 ms |
| Remaining chunks, min / median / max | 20.7 / 21.7 / 28.4 ms |

CI asserts that the lock wait occurred, that every expected chunk committed,
and that data, checkpoint, and dependency order agree. It does not compare
timings against thresholds. Treat these figures as a fixture baseline only;
application p95/p99, WAL, autovacuum, and replication under load are separate
qualification work.
