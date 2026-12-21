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
- The first slice is implemented in `internal/lockqueue`: four dedicated sessions, observed T02 chain, matched control, bounded execution, and session cleanup. The Docker-backed CLI is the next slice.
- Local integration tests use `MIGCHECK_TEST_POSTGRES_BIN=/opt/homebrew/bin`. PostgreSQL needs shared-memory and Unix-socket access, which the default execution sandbox blocks.
- The initial reproduction passed 20 consecutive runs of the integration suite with Go's race detector on local PostgreSQL 17.12; this is local correctness evidence, not a Linux release benchmark.
