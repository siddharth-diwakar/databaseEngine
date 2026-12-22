# Working instructions

## Collaboration and commits

- Work until a small, coherent change is ready to commit, then stop for the user to commit it.
- The user makes the commits. Do not create commits unless the user explicitly asks.
- Keep each change focused and reviewable; split larger work into separate commit-sized steps.
- A commit should deliver meaningful functionality. Do not stop merely because one or two documentation files changed; divide a large implementation step into roughly three or four coherent commits.
- Provide a clear, one-sentence description of what actually changed, suitable as a commit message.
- Record new user instructions and durable project knowledge in this file as they are learned.
- Validate changes with checks appropriate to their scope and report any verification limits.

## Project context

- The product requirements are in `Database_Migration_Safety_Engine_PRD.md` (v0.1).
- The working CLI name is `migcheck`; the planned stack is Go, PostgreSQL 17, Docker, and GitHub Actions.
- The first implementation milestone is the T02 lock-queue reproduction and its matched control, using report, migration, lookup, and observer connections.
- Establish lock preconditions from observed database state; arbitrary sleeps must not coordinate the reproduction.
- Attribute a stall to a migration only when a captured sample contains the waiter-to-blocker path through that migration.
- Validate causal diagnosis before expanding into configuration, GitHub integration, or report styling.
- The engine uses disposable databases and synthetic data; production connections and deployment execution are outside v0.1.

## Implementation plan and environment

- Split the lock reproduction milestone into three commits: the observed lock chain and matched control, the Docker-backed CLI, and short-lock-timeout recovery.
- PostgreSQL 17.12 and Go are available locally. Docker CLI is installed, but its daemon was unavailable when development began.
- Integration tests must create and remove their own disposable database cluster; never connect to an existing user database.
- The first slice is implemented in `internal/lockqueue`: four dedicated sessions, observed T02 chain, matched control, bounded execution, and session cleanup. It was committed by the user as `58c73e6`.
- Local integration tests use `MIGCHECK_TEST_POSTGRES_BIN=/opt/homebrew/bin`. PostgreSQL needs shared-memory and Unix-socket access, which the default execution sandbox blocks.
- The initial reproduction passed 20 consecutive runs of the integration suite with Go's race detector on local PostgreSQL 17.12; this is local correctness evidence, not a Linux release benchmark.
- The second slice adds `cmd/migcheck` and `internal/postgres`: a Docker-backed `demo lock-queue` command with labeled cleanup, an internal network, localhost-only publishing, resource limits, and a pinned image. The user committed it as `9d88824`.
- The official `postgres:17-bookworm` multi-platform digest was resolved from Docker Hub on 2026-12-20 and pinned in `internal/postgres/docker.go`; the manifest identifies PostgreSQL 17.12.
- Enable real container tests with `MIGCHECK_TEST_DOCKER=1`. Ordinary lifecycle tests use an in-memory Docker substitute; those tests do not prove real container behavior.
- Cleanup must include stopped containers (`docker container ls --all`) and filter by the exact run label; never use broad prune operations.
- Reject remote Docker contexts and TCP endpoints before provisioning: a port published on a remote host must never be mistaken for a local disposable database.
- Second-slice verification: build, `go vet`, race-enabled unit tests, and local PostgreSQL integration tests passed. The real Docker integration test was attempted but could not provision because the engine was unavailable, including after a bounded Desktop startup attempt. Rerun it when the engine is available before treating Docker behavior as verified.
- The third slice adds T03 to the demo: restore the original schema, observe the same chain under a 200 ms lock timeout, require SQLSTATE `55P03`, explicitly roll back, verify lookup recovery while the report lock remains granted, then retry and commit in a fresh transaction after report release.
- The user committed the third slice as `eec88c8`.
- Keep timeout-attempt failure evidence distinct from retry success, and preserve completed findings when later diagnostics fail. Samples must identify their scenario so adverse and timeout evidence cannot be combined into one chain.
- Docker was still unavailable at the start of the third slice; continue using disposable local PostgreSQL 17 clusters to verify SQL behavior without treating that as Docker validation.
- Third-slice verification: 20 consecutive race-enabled runs of the local PostgreSQL integration suite passed, as did CLI tests, Docker lifecycle unit tests, `go vet`, and the build. Docker remained unavailable at the final check, so real container validation is still pending.
- Use monotonic timestamps for elapsed-time and observer-gap checks; UTC timestamps are for displayed evidence. Converting a Go time to UTC removes its monotonic reading.
- The current PRD milestone is migration planning and running: Git revision validation, configuration and SQL parsing, separate database roles, and clean database clones. Keep dividing that milestone into meaningful commit-sized steps.
- Divide the migration runner milestone into four initial slices: immutable Git planning, strict configuration loading, PostgreSQL parsing and execution, then separate database roles and clean clones. Subdivide further when a slice becomes too large.
- The first runner slice adds `internal/gitplan.Build`: resolve both commits, inspect committed trees, record blob IDs, order numeric versions, enforce append-only migration history, and produce an empty pending list only after valid inspection of both snapshots. CLI wiring follows configuration and SQL validation.
- Migration filenames use unsigned 64-bit numeric prefixes (leading zeros normalize to the same version), recursively across the configured directory, with case-insensitive `.sql` extensions. Both committed directories must exist; `.keep` can represent an empty migration history.
- Git planning must ignore inherited `GIT_*` repository overrides and replacement objects, disable automatic fetching, avoid checkout/filter execution, preserve NUL-delimited filenames, and escape diagnostic paths. Required objects must already be available locally.
- Disposable Git test repositories may create fixture commits with hooks and signing disabled. The user remains responsible for commits in this workspace.
- Git-planner verification: the race-enabled repository test suite, `go vet`, and CLI build passed. That commit introduced the internal planning API; public `check` integration remains later work.
- The user committed the Git planner as `2818868`.
- The second runner slice adds `internal/config.Load` and immutable Git snapshots: load `.migcheck.yml`, seed, workload-query files, and current probes only from the supplied base commit; retain blob IDs and the snapshot for later SQL reads. Candidate policy edits and deleted candidate probes must not replace base inputs.
- Version-1 configuration requires every schema field in one YAML document (maximum 64 KiB). Reject unknown/duplicate keys, nulls, incorrect types, anchors/aliases/merges, unsupported database/version, invalid budgets, duplicate query IDs, weights not totaling 100, and duration/request-count overflow. Workload seed zero or negative and migration offset zero are valid.
- Snapshot reads use raw blob IDs with Git filters disabled and enforce per-input byte limits while reading. Configuration validation checks committed file/directory types and preserves empty SQL probe sets for a later INCONCLUSIVE finding.
- Configuration-slice verification: the full race-enabled test suite, `go vet`, and build passed. Tests cover base-policy pinning despite candidate deletions and dirty files, strict YAML/schema validation, unsafe/missing inputs, bounded raw blob reads, empty probe sets, and cancellation.
- The user committed configuration loading as `4196d43`.
- The SQL parser slice adds `internal/sqlparse` using `pg_query_go/v6 v6.2.5` (bundled PostgreSQL 17.7 grammar), targeting the PostgreSQL 17 runtime. Builds of this package require CGO and a C compiler. Parser calls are serialized because the C library redirects process stderr.
- Migration SQL is limited to 1 MiB and 1,024 statements. Preserve parser-provided source byte spans and one-based ordinals; reject NUL bytes and invalid UTF-8 before passing strings to C. Syntax diagnostics retain character positions without guessing statement ordinals or exposing raw parser messages.
- Default migration files are transactional; the first-line no-transaction directive permits exactly one statement. Reject explicit transaction control throughout the structured SQL tree, transaction settings, client meta-commands/includes, and COPY. Quoted function bodies remain opaque. Concurrent-index SQL without the directive remains transactional for the server to report its execution failure.
- Keep SQL private in statement metadata and expose it only through the explicit `SQL()` accessor. Default formatting and JSON must exclude SQL and bound values. Verify the planned blob identity and mode before parsing a committed migration.
- The next slice is statement execution. pgx v5.13.0 switches zero-argument `Conn.Exec` to simple protocol even when an execution mode is supplied; use an extended-protocol API such as `PgConn.ExecParams` to preserve one server statement per parsed request, and test that contract against PostgreSQL.
- Parser-slice verification: the full race-enabled test suite, `go vet`, and build passed. Tests cover PostgreSQL statement boundaries, nested transaction control, directives, COPY and client-command rejection, invalid encodings, input limits, redaction, concurrent parsing, and planned-blob identity. Execution and server-role isolation remain subsequent slices.
