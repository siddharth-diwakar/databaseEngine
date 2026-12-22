# migcheck

Database migration rehearsals for PostgreSQL. The [PRD](Database_Migration_Safety_Engine_PRD.md)
describes the planned CLI and release requirements.

## Run the demo

Requires Go 1.25 or newer and a running local Docker engine using a Unix socket
or Windows named pipe. Remote Docker contexts and TCP endpoints are rejected:

```sh
go build -o migcheck ./cmd/migcheck
./migcheck demo lock-queue
```

The command works outside a Git repository. It pulls the pinned PostgreSQL 17.12
image if needed, creates a disposable database, and runs the lock-queue
reproduction (T02), its matched control, and timeout recovery (T03). It reuses four
dedicated connections across these scenarios and:

1. Verifies that an account lookup finishes while a reporting transaction stays open.
2. Observes the report's granted table read lock, then starts an `ALTER TABLE`.
3. Waits until the observer sees the migration blocked by the report before starting another lookup.
4. Captures both `lookup -> migration` and `migration -> report` in the same sample,
   holding the observed chain for at least 800 ms before committing the report.
5. Verifies that the migration and lookup finish, then restores the original schema.
6. Repeats the observed chain with a 200 ms migration lock budget. Requires SQLSTATE
   `55P03`, rolls back the failed transaction, and verifies the lookup completes
   while the reporting transaction still holds its read lock.
7. Commits the report, retries the same migration in a fresh transaction, and
   requires that retry to commit before closing all four connections.

Output includes timestamped waiter-to-blocker edges grouped by scenario and sample,
the image digest, the adverse `FAIL` verdict, and the passing control. The timed-out
attempt retains its own `FAIL` outcome; only its completed retry is reported as
passing. Recovery timestamps show the lookup finishing before report release and
the retry committing afterward. Established findings remain visible if a later
stage is interrupted. Exit 0 means all expected demo outcomes were reproduced;
the dangerous migration and timed-out attempt still have `FAIL` verdicts.
Exit 1 indicates an unexpected demo outcome. Exit 2 indicates unavailable
infrastructure, incomplete observations, cancellation, or failed cleanup.

Each run uses a labeled internal Docker network, a random localhost port, a
generated password, and a non-root database container with a read-only root
filesystem, bounded tmpfs storage, and CPU, memory, and process limits. The
container receives no host mounts or repository files. Internal networking and
localhost publishing use Docker's documented [network isolation](https://docs.docker.com/reference/cli/docker/network/create/#network-internal-mode---internal)
and [port binding](https://docs.docker.com/engine/network/port-publishing/) behavior.
This bundled demo runs only fixed SQL; separate application, migration, and
monitoring database roles are part of the later migration runner.

Startup is limited to three minutes and the reproduction to ten seconds. On
completion, failure, or Ctrl+C, cleanup has fifteen seconds to remove resources
matching this run's `io.migcheck.run` label, including stopped containers. It keeps
the cached image. A forced process kill or unavailable Docker engine can leave
resources behind; cleanup
errors identify the run label. Connection strings, passwords, and raw database
error details are excluded from displayed diagnostics.

## Migration planning

The internal [`gitplan`](internal/gitplan) package now prepares ordered migration
inputs from two Git revisions. It resolves immutable commit IDs, records blob IDs,
and inspects committed trees directly. The configuration loader now uses these
snapshots to pin base settings and inputs. SQL validation and `migcheck check`
integration follow in later commits.

The migration directory must exist in both revisions; a tracked `.keep` file can
represent an empty migration directory. SQL files may be nested and use a
case-insensitive `.sql` extension. Each filename must begin with an unsigned
64-bit numeric version, unique across the directory tree. Leading zeros do not
create distinct versions. New versions must exceed the highest base version.

Planning rejects edits, deletions, renames, and file-mode changes to historical
migrations, as well as duplicate versions, symlinks, submodules, and escaping or
ambiguous paths. An empty pending list after successful inspection is a SKIP
plan. It is not a completed migration-safety check. Inherited Git repository
overrides and replacement objects are ignored, automatic fetching is disabled,
and Git output and planning time are bounded.

## Configuration inputs

The internal [`config`](internal/config) loader reads `.migcheck.yml` from the
specified base revision and retains its immutable snapshot. Candidate policy edits,
deleted current-client queries, and dirty worktree files leave the reviewed base
settings and inputs intact. The [complete example](internal/config/testdata/valid.yml)
matches the PRD's version-1 configuration.

All fields are required. The loader accepts one YAML document of at most 64 KiB
and rejects unknown or duplicate fields, nulls, incorrect scalar types, and YAML
anchors, aliases, or merge keys. It requires PostgreSQL 17, positive durations and
counts, an offset within the measurement window, a lock timeout below the statement
timeout, distinct nonempty query IDs, and positive weights totaling 100. Seed zero
and a migration offset of zero are valid. Duration and request-count overflow and
nonfinite performance ratios are rejected. Diagnostics omit raw scalar values.

The loader verifies the base migration and probe directories, seed file, and
workload query files against committed Git metadata, rejecting symlinks, submodules,
missing inputs, and noncanonical paths. It records file identities for later SQL
loading. Blob reads bypass Git content filters and enforce size limits while
reading. Empty SQL probe sets remain visible for later INCONCLUSIVE coverage
evaluation. Candidate-probe loading and candidate-configuration change reporting
follow with the rehearsal coordinator.

## Development

Requires Go 1.25 or newer and Git. Run ordinary checks with:

```sh
go test ./...
go vet ./...
```

Planner tests create disposable Git repositories and their own fixture commits,
with hooks and signing disabled. They cover committed snapshots, historical
changes, invalid baselines, literal filenames, input isolation, and cancellation.

To run the reproduction, install PostgreSQL 17 and point the integration tests at
the directory containing `initdb`, `pg_ctl`, and `postgres`:

```sh
MIGCHECK_TEST_POSTGRES_BIN=/path/to/postgresql/17/bin go test -race -v ./internal/lockqueue
```

Each integration test creates a private cluster under `/tmp`, listens only on a
Unix socket in that private directory, and shuts down and removes the cluster on
completion. No existing database is used. Without the environment variable,
database integration tests are explicitly skipped. Verbose output includes the
timestamped blocker chain. Tests also check timeout SQLSTATE, rollback, recovery
ordering, the committed retry schema, deadline cancellation, and session cleanup.

To verify the full Docker lifecycle, isolation settings, reproduction, and cleanup:

```sh
MIGCHECK_TEST_DOCKER=1 go test -race -v ./internal/postgres
```

Docker integration tests are skipped unless explicitly enabled. Ordinary tests
cover command dispatch, error redaction, partial startup, cancellation cleanup,
and rejecting unexpected port bindings without starting Docker.

The workload runner, compatibility probes, and verdict reports are subsequent
implementation steps. These fixed stress scenarios belong to the demo; they do
not establish a default policy for future PR checks.
