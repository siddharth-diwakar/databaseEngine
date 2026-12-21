# migcheck

Database migration rehearsals for PostgreSQL. The [PRD](Database_Migration_Safety_Engine_PRD.md)
describes the planned CLI and release requirements.

The first implementation is the internal lock-queue reproduction (T02) and its
matched control. It opens four dedicated connections to a fresh database and:

1. Verifies that an account lookup finishes while a reporting transaction stays open.
2. Observes the report's granted table read lock, then starts an `ALTER TABLE`.
3. Waits until the observer sees the migration blocked by the report before starting another lookup.
4. Captures both `lookup -> migration` and `migration -> report` in the same sample,
   holding the observed chain for at least 800 ms before committing the report.
5. Verifies that the migration and lookup finish, then closes all four connections.

The expected adverse case is a migration safety failure. Successfully reproducing
it and the control makes the integration test pass.

## Development

Requires Go 1.25 or newer. Run ordinary checks with:

```sh
go test ./...
go vet ./...
```

To run the reproduction, install PostgreSQL 17 and point the integration tests at
the directory containing `initdb`, `pg_ctl`, and `postgres`:

```sh
MIGCHECK_TEST_POSTGRES_BIN=/path/to/postgresql/17/bin go test -race -v ./internal/lockqueue
```

Each integration test creates a private cluster under `/tmp`, listens only on a
Unix socket in that private directory, and shuts down and removes the cluster on
completion. No existing database is used. Without the environment variable,
database integration tests are explicitly skipped. Verbose output includes the
timestamped blocker chain. Tests also check deadline cancellation and session cleanup.

The Docker-backed CLI, short-lock-timeout recovery, workload runner, and verdict
reports are subsequent implementation steps.
