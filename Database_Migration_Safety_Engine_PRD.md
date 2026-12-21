# Database Migration Safety Engine

**Product requirements document · v0.1 · Proposed open-source release**  
**Working CLI name** `migcheck` · **Primary interface** GitHub pull request check and local CLI  
**Implementation** Go, PostgreSQL 17, Docker, GitHub Actions

## 1. Product decision

Give a developer reviewing a database migration an answer to three questions before merging.

1. Can the migration finish while the application is busy?
2. Can the currently deployed application and its replacement both use the migrated schema?
3. If requests stall, which statement caused the queue, which requests suffered, and how can the author reproduce it?

The engine runs the proposed SQL against a disposable database under a repeatable workload. It returns an evidence-backed verdict, a short explanation and a command to reproduce the run. A passing check covers the tested schema, data, workload and timing conditions. Production behavior depends on how closely the fixture represents the deployment.

**First adopter.** A backend engineer maintaining a Go or Python service with PostgreSQL, SQL migration files and GitHub Actions. The first reference application is a synthetic student rewards service with account lookups and point redemptions. A developer can run the full demo locally with Docker and a release binary.

**Success moment.** The author sees a dangerous migration pass conventional schema setup, watches the engine reproduce a request pileup, changes the migration, and reruns the same scenario to show the improvement.

## 2. The incident that defines the product

A reporting transaction reads the accounts table and stays open. A migration tries to add a column. PostgreSQL queues the schema change behind the report. New balance reads can then queue behind the waiting schema change, even though those reads could coexist with the report. A statement that executes in milliseconds on an idle database can interrupt the service for seconds. [PostgreSQL locking](https://www.postgresql.org/docs/17/explicit-locking.html) · [Blocker semantics](https://www.postgresql.org/docs/17/functions-info.html)

The demo uses three dedicated connections and a fourth observer. Establish each precondition by observing database state. Arbitrary sleeps make this race difficult to reproduce.

| Order | Connection | Action | Evidence required |
|---|---|---|---|
| 1 | Report A | Begin, read one account, keep the transaction open | Granted table read lock |
| 2 | Migration B | Add a nullable column | B is waiting on A |
| 3 | Lookup C | Read a different account on the same table | C is waiting on B |
| 4 | Observer | Hold the observed chain for 800 ms, then release A | Both edges appear together, and B and C finish |
| 5 | Control | Repeat with the same report and lookup, omitting B | C completes while A remains open |

**Demo SQL** — each labeled block runs on its own connection. The coordinator issues A's final commit after observing the queue.

```sql
-- A
BEGIN;
SELECT balance FROM accounts WHERE id = 1;

-- B
ALTER TABLE accounts ADD COLUMN last_reward_at timestamptz;

-- C
SELECT balance FROM accounts WHERE id = 2;

-- A, after the observation interval
COMMIT;
```

**Second run.** Give B a 200 ms lock budget, let it time out, verify C is released while A remains open, then retry B after A commits. The timed-out attempt is a failed migration. Only a completed retry can qualify for a passing check. Keep this deliberately induced stress case separate from the default PR verdict unless the repository explicitly requires it.

## 3. User experience

### Getting started

```bash
migcheck demo lock-queue
migcheck init
migcheck check --base origin/main --candidate HEAD --out ./migcheck-report
migcheck replay ./migcheck-report/manifest.json
```

| Command | Contract |
|---|---|
| `demo lock-queue` | Run the bundled adverse case and control outside a Git repository. Exit 0 only if both match their expected outcomes. Display the underlying adverse verdict. |
| `init` | Scaffold a commented config, seed file and query examples. Preserve existing files. |
| `check` | Resolve both Git revisions, plan the change, run the rehearsal, emit reports and return the verdict's exit code. |
| `replay` | Reuse the recorded commits, image digest, workload schedule, seed, policy and engine version. Explain missing inputs or mismatches. Timing may vary across hosts. |

### Example PR summary

> **FAIL · Balance lookups blocked during migration 0042**  
> A reporting transaction held a read lock. Migration 0042 waited for exclusive access to `accounts`. New balance reads queued behind the migration.  
> **Longest observed application lock wait** 1,450 ms · allowed 500 ms  
> **Affected query** `get_balance` · **Sampled chain** lookup → migration 0042 → report  
> **Compatibility** 4 of 4 probes passed after migration  
> **Suggested action** Set a shorter lock budget, roll back a failed attempt and retry during a quieter interval. Confirm the retry completed.  
> **Reproduce** `migcheck replay ./migcheck-report/manifest.json`

All example measurements here are illustrative. A real report must link findings to captured events. If the observer misses an edge, identify the observed delay and mark its cause as unknown.

## 4. Release boundary

| Priority | Deliverable |
|---|---|
| P0 — first release | Go CLI, Docker-managed PostgreSQL 17, ordered SQL migrations, synthetic seed data, repeatable concurrent traffic, lock diagnostics, compatibility probes, deterministic policy evaluation, Markdown and JSON reports, read-only GitHub check |
| P1 — after the first user trial | Opt-in stress scenarios for arbitrary tables, statistically stronger performance gates, migration framework adapters, optional sticky PR comment, benchmark history |
| Later | Additional database engines, sanitized workload import, schema-scale modeling, hosted dashboard |

The engine accepts repository files and creates a fresh local database. Production connections, customer data imports, automatic SQL rewrites, deployment execution and automatic rollbacks are outside v0.1. A repository that needs a framework-specific migration runner can export ordered SQL for this version.

## 5. Input contract and migration planning

Read settings from `.migcheck.yml` at the repository root. The base revision defines the policy, loader, seed, representative workload and current application probes. The candidate supplies new migration files and the next application probes. The initial setup PR establishes reviewed configuration before enabling enforcement. Show policy changes in the summary and apply them once merged.

```yaml
version: 1
database:
  major: 17
  migrations: db/migrations
  seed: .migcheck/seed.sql
workload:
  seed: 42
  rate_per_second: 120
  workers: 8
  queue_capacity: 100
  max_account_id: 100000
  warmup_seconds: 5
  window_seconds: 30
  migration_offset_seconds: 5
  repeats: 3
  queries:
    - id: get_balance
      file: .migcheck/queries/get_balance.sql
      weight: 80
    - id: redeem_points
      file: .migcheck/queries/redeem_points.sql
      weight: 20
compatibility:
  probes: .migcheck/probes
policy:
  max_app_lock_wait_ms: 500
  migration_lock_timeout_ms: 2000
  migration_statement_timeout_ms: 15000
  request_timeout_ms: 3000
  p99_warning_ratio: 1.5
  p99_warning_delta_ms: 20
  min_samples_per_query: 500
```

These defaults are starting budgets for the demo. Validate positive durations, migration offset within the measurement window, distinct query IDs, weights summing to 100 and lock timeout below statement timeout. Reject unknown keys, missing inputs, paths escaping the checkout and symlinks. Pin the tested PostgreSQL image digest in the release and record it in every run.

**File conventions**

- Base files such as `0001_accounts.sql` create the schema from an empty database. Sort by unique numeric prefix. Execute base migrations, then the base seed. Only newly appended versions are eligible for the candidate phase. Reject duplicate versions, edits, deletions, renames and out-of-order insertions with file-specific errors. An empty migration diff yields SKIP after successful planning.
- Use a PostgreSQL-aware parser to identify statement boundaries and unsupported commands. Run each file in one transaction by default. Reject explicit transaction control, client meta-commands and includes. A first-line directive `-- migcheck: no-transaction` permits exactly one standalone statement, including `CREATE INDEX CONCURRENTLY`. Preserve file and statement ordinal for diagnostics. [PostgreSQL index creation](https://www.postgresql.org/docs/17/sql-createindex.html)
- The bundled seed creates 100,000 accounts with deterministic balances and an indexed integer primary key. Each workload file contains one parameterized statement. Bind `$1` to a seeded account ID in the configured fixture range, default 1–100,000. The sample redemption uses an atomic conditional update. Count each query's success or error and roll back failed transactions.
- Each probe is one read-only SQL query returning one boolean. Require exactly one row with a true value. Support column names, result types and business invariants. For example, a base probe can use `SELECT balance >= 0 FROM accounts WHERE id = 1`. Run base probes on the baseline and after migration. Run candidate probes after migration. Keep the two sets independently versioned even if the candidate deletes a base probe. Empty required probe sets yield INCONCLUSIVE.

## 6. Execution design

### Paired trials

1. Resolve immutable commit IDs and validate a migration plan. Record all input hashes and generate a deterministic sequence of query IDs, account IDs and intended start times. Shuffle weighted blocks of 100 requests using the seed. With the defaults, each 25-second comparison interval schedules 3,000 requests, including 600 redemptions.
2. Boot an isolated PostgreSQL container, apply the base schema and seed, then verify the base probes. Save a clean database template with all sessions disconnected. Create a fresh clone for each trial arm.
3. Run one **control** arm with application traffic alone and one **candidate** arm with identical scheduled traffic plus the pending migrations. Run arms sequentially, alternating their order across pairs. Use identical warm-up, observer settings and resource limits.
4. After warm-up, schedule traffic at the configured fixed arrival rate. Start the candidate migration at second five of the measured window. Continue measuring for the entire window, including recovery. The control marks the same offset. Record migration completion separately. Stop an overrun at the window deadline and report the exceeded budget.
5. Drain outstanding work within the request deadline, run compatibility probes on completed schemas and collect diagnostics. Discard the clone after every arm. Never reuse an interrupted or partially migrated database.
6. Execute three paired trials by default. Aggregate findings, render the reports and tear down resources on success, failure, timeout or cancellation. Preserve the first conclusive failure even when follow-up diagnostics are incomplete.

### Traffic generation and measurement

Use a monotonic clock, a bounded queue and a fixed connection pool. A slow database must not silently reduce the number of scheduled requests. Record intended arrival, worker start and completion separately. End-to-end latency includes queue time. Start the request deadline at the intended arrival. Count queue overflow, timeouts, SQL errors and successful requests separately.

| Metric | Definition |
|---|---|
| Request accounting | Scheduled = completed successfully + SQL errors + timed out + dropped + cancelled. Every request has exactly one terminal state. |
| Latency | Per query and arm, calculate p50, p95 and p99 using nearest rank over successful requests. Show sample counts and all failure counts next to the percentiles. |
| Throughput | Successful completions within the measurement window divided by window length. Report drained completions separately. |
| Migration impact | Compare the same offset-to-window-end interval in each arm. Include a one-second timeline to expose short stalls hidden by aggregate percentiles. |
| Lock wait | Lower bound from consecutive observations of the same waiting request. Record sampling interval and peak simultaneously waiting clients. |
| Compatibility | Passing, failing and unexecuted probe IDs by revision and phase. Preserve SQLSTATE and sanitized diagnostics. |

### Lock attribution

Use a dedicated observer connection with a fresh snapshot per poll. Tag sessions by role and map backend PID to the active request or migration statement. Sample every 50 ms during measurement. Inspect `pg_stat_activity`, `pg_locks` and `pg_blocking_pids()` for lock waiters. Cap graph traversal and deduplicate PIDs. A queued lock request can block later requests before it acquires the lock. [PostgreSQL activity statistics](https://www.postgresql.org/docs/17/monitoring-stats.html) · [Lock inspection](https://www.postgresql.org/docs/17/view-pg-locks.html)

Preserve timestamped edges from waiter to blocker, including the migration filename, statement ordinal, relation and lock mode when known. Require a same-sample path through a migration session before attributing a request stall to that migration. Label lost observations. A gap exceeding 250 ms during migration makes lock coverage incomplete. Use separate session-level lock and statement budgets. [PostgreSQL timeout settings](https://www.postgresql.org/docs/17/runtime-config-client.html)

## 7. Verdict policy

Use stable finding IDs in JSON and reader-friendly explanations in Markdown. Evaluate the health of the corresponding control before attributing workload failures to the candidate.

| Verdict | Exit | Rule |
|---|---:|---|
| FAIL | 1 | A planned migration fails or exceeds its execution budget, a required probe fails on the migrated schema, or a healthy paired control exposes a candidate-only request error, timeout, drop or migration-linked wait over budget. |
| INCONCLUSIVE | 2 | No conclusive failure and a required measurement is unavailable. Examples include an unhealthy control, invalid configuration, interrupted run, missing probes, insufficient samples, incomplete lock coverage or an unavailable database. |
| WARN | 0 | Required checks pass, but p99 exceeds both the configured ratio and absolute increase in at least two of three valid pairs for the same query. Use a strict majority for other repeat counts. |
| PASS | 0 | All required checks completed within budget. |
| SKIP | 0 | Both revisions were inspected successfully and no eligible migration changes exist. |

Precedence is FAIL, INCONCLUSIVE, WARN, PASS. SKIP is available only during planning. A broken baseline cannot yield PASS. A failure to provision a container is an infrastructure error. A PostgreSQL error returned while executing validly planned candidate SQL is a migration failure. Preserve both kinds of evidence when present.

For each eligible pair, require candidate p99 to exceed both baseline p99 × 1.5 and baseline p99 + 20 ms with the default settings. Apply the minimum successful sample count per query per arm in the comparison interval. Performance warnings are advisory in the first release because shared CI hosts introduce noise. A single repeatable correctness failure deserves attention even when the median run looks healthy. Include trial counts and variability on every summary.

## 8. Reports, CI and isolation

**Output directory**

| File | Required contents |
|---|---|
| `summary.md` | Verdict, principal finding, migration and query IDs, measured value versus budget, effect on users, relevant blocker chain, suggested next action and replay command |
| `report.json` | Versioned schema, verdict, findings, coverage flags, per-arm and per-query metrics, probe outcomes, trial IDs and diagnostic event references |
| `manifest.json` | Engine version, image digest, base and candidate SHAs, policy and fixture hashes, workload seed, runtime limits and host characteristics |
| `events.ndjson` | Bounded, timestamped statement boundaries, sampled waits, blocked-session edges, errors and missing-sample intervals. Report truncation explicitly. |

**Example machine-readable finding.** The fragment below corresponds to the illustrative PR summary. The event IDs resolve to entries in the diagnostic stream.

```json
{
  "id": "APP_LOCK_WAIT_EXCEEDED",
  "trial": 2,
  "arm": "candidate",
  "migration": "0042_add_reward_time.sql",
  "statement": 1,
  "query": "get_balance",
  "observed_lower_bound_ms": 1450,
  "budget_ms": 500,
  "chain": ["lookup", "migration", "report"],
  "event_ids": [431, 460]
}
```

**GitHub workflow.** Run on `pull_request` with read-only repository access. Compare the event's base SHA with the tested merge SHA and display both. Fetch those revisions explicitly. Run the planning step on every PR so a required check can return SKIP. Append the summary to `GITHUB_STEP_SUMMARY`, upload reports even on failure and propagate the exit code. Branch protection can require the check. A PR comment is optional in a later release. [GitHub event behavior](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows)

**Isolation.** Use an ephemeral runner and a pinned engine release. Run the coordinator on the Linux host or in a trusted sidecar on the database network. Keep container lifecycle operations in the trusted runner. Treat candidate SQL, filenames, probe definitions and PR text as untrusted data. Provision via a separate bootstrap role. Run migrations as a restricted schema owner and workload/probes as application roles. Reserve monitoring grants for the observer. Give the database no outbound network route, host mounts, Docker socket, cloud credentials or repository secrets. Connect over an isolated internal network. Apply CPU, memory, storage and wall-clock limits. Avoid executing repository scripts, interpolating untrusted text into shell commands or using privileged PR workflows. Pin third-party actions by full commit SHA. [GitHub secure use](https://docs.github.com/en/actions/reference/security/secure-use)

**Data handling.** Emit query IDs, sanitized object names and SQLSTATE by default. Exclude bound values, raw SQL, result rows, connection strings and raw database error details. Escape Markdown and workflow output. On shutdown remove only run-owned containers, networks and temporary volumes. A later run can identify abandoned resources through unique run labels.

## 9. Acceptance suite

Each fixture includes a forward change, a control and a machine-readable expectation. Keep known outcomes under version control.

| ID | Scenario | Expected evidence |
|---|---|---|
| T01 | Add nullable column under ordinary traffic | PASS, old and new probes succeed, all requests accounted for |
| T02 | Queue an exclusive lock behind an open report, then start a lookup | Required stress case FAIL, lookup → migration → report visible, control lookup finishes |
| T03 | Use a short lock timeout in T02 | Migration FAIL with lock error, lookup recovers before report ends, fresh retry after release succeeds |
| T04 | Rename a column used by a deployed query | FAIL identifying the old query or probe and undefined-column SQLSTATE |
| T05 | Add the new column while keeping the old interface and backfill expected values | Both probe sets pass under the ordinary fixture |
| T06 | Add a uniqueness constraint to seeded duplicate values | FAIL with migration ID and SQLSTATE, no row contents in output |
| T07 | Build a concurrent index | Transaction-wrapped case fails, standalone directive completes on a compatible fixture |
| T08 | Break the base seed or saturate both trial arms | INCONCLUSIVE with the failed baseline requirement |
| T09 | Inject controlled latency into candidate samples for two of three pairs | WARN only when both thresholds are exceeded. One slow pair alone stays below the warning rule. |
| T10 | Edit a historical migration, then test an unrelated PR separately | First run returns INCONCLUSIVE with path, second returns SKIP |
| T11 | Interrupt a run and replay from clean state | Nonzero interrupted result, no resource reuse, same scheduled workload on replay |
| T12 | Remove observer coverage and include sensitive sentinel values | INCONCLUSIVE when no stronger finding exists, no sentinel in report or logs |

### Release targets

These are acceptance targets. Publish actual results with machine specifications, engine commit and fixture versions.

- Detect the controlled blocker chain in 20 of 20 runs and produce zero blocker findings in 20 matched controls.
- Pass every deterministic fixture in CI. Evaluate policy arithmetic with recorded samples independent of runner timing.
- Complete the standard three-pair demo in under six minutes on a documented 4-vCPU, 8-GB Linux host with a warm image cache. Report cold startup separately.
- Demonstrate one end-to-end run against an independent SQL-based application such as Experiment Runner using synthetic data. Document any fixture adaptations.
- Publish a labeled benchmark containing at least ten adverse and ten benign cases. Report counts for detected, missed, false alarms and inconclusive runs. Keep expected labels independent of the engine's verdict.

## 10. Implementation order

| Milestone | Build | Exit demonstration |
|---|---|---|
| 1 · Lock reproduction | Go coordinator, isolated Postgres, three sessions, observer, fixed demo | Show the adverse chain, matched control and timeout recovery from one command |
| 2 · Migration runner | Git planning, configuration, SQL parsing, roles, database template and clean clones | Rehearse a multi-file PR twice using identical inputs |
| 3 · Traffic and probes | Fixed-rate scheduler, paired trials, per-query metrics, old and new contract probes | Show a schema change that applies cleanly yet breaks the deployed client |
| 4 · Verdict and replay | Policy evaluator, redacted reports, immutable manifest, cleanup | Reproduce a failure locally from a CI artifact and explain its cause |
| 5 · Public release | GitHub workflow, acceptance corpus, independent trial, benchmark and quickstart | A new user can run the demo and add a required check using the README |

**First engineering task.** Implement T02 and its control with a single table, one row per account and four database connections. Print the observed waiter-to-blocker chain with timestamps. The hardest product claim is causal diagnosis. Validate it before investing in configuration, GitHub integration or report styling.

**Definition of done.** A developer can open a PR with a harmful migration, identify the affected application operation from the check, reproduce the behavior locally, submit a safer change and verify it against the same workload. The public release includes the source, fixtures, reproducible measurements and known coverage limits.
