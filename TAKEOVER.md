# KavachFlow Takeover Log

**Takeover date:** 2026-11-09 (Asia/Karachi)  
**Repository:** `/root/Desktop/kavachflow`  
**Branch:** `master`  
**Starting commit:** none (`No commits yet on master`)  
**Git remote:** none configured  
**Repository snapshot:** 106 files outside `.git`; two pre-existing ELF binaries under `bin/`  
**Takeover mode:** local implementation and verification; do not claim staging or production validation without a real environment.

## Starting point and baseline

I read `/root/codex-session-01a1bbd9-994e-7a00-ad55-455c015d242f.md` (6,865,816 bytes; 114,475 lines) and checked the current repository rather than trusting the transcript's earlier snapshots. The transcript ends while evidence-retention work is being added: `RetentionSourceRepository`, `Registry.PruneBeforeContext`, and `RunRetention` exist, but the PostgreSQL and in-memory repository methods, rollback tests, and runtime startup wiring are absent from the current source.

The current repository is a Go 1.26.10 project using Google ADK Go, the Google Gen AI SDK, PostgreSQL/pgx, and Redis. The baseline working tree contained only untracked project files, had no commits, and had no Git remote. No source changes were made before this baseline was captured.

### Baseline commands (run 2026-11-09)

| Command | Result | Notes |
|---|---|---|
| `go build -p 1 -buildvcs=false ./...` | **PASS** (exit 0) | All packages built; no binary output path was specified. |
| `go vet -p 1 ./...` | **PASS** (exit 0) | No diagnostics. |
| `go test -count=1 -p 1 ./...` | **PASS** (exit 0) | All ordinary package tests ran successfully. `cmd/agent-worker`, `cmd/migrate`, and `internal/agenttools` have no test files. |
| PostgreSQL/Redis integration tests | **NOT RUN against services** | Integration tests are build-tagged and require dedicated PostgreSQL/Redis service configuration; baseline had no such services configured. |

### Already present at takeover

- Go service and API, embedded owner dashboard, OIDC/session primitives, control-plane policies, approval broker, gateway and audit repository operations.
- PostgreSQL repository and migrations through `009-task-dependency-arrays`; Redis queue/outbox and quota infrastructure.
- Bounded ADK worker, but it currently does not execute task code inside the Docker sandbox.
- Exa/Jina/Gemini provider adapters, evidence persistence, URL checks, Agent Reach health/doctor integration, and Agent Browser health detection (interactive browser execution remains disabled).
- Basic scoped memory service, skill registry/scanner, credential-vault primitive, and Docker sandbox runner.
- CI workflow, dependency configuration, README, SECURITY.md, RESEARCH_REVIEW.md and plan.md.

### Unfinished at takeover

- Evidence retention is only a repository interface plus registry and scheduler skeleton. There is no `PostgresStore` or local `Store` retention method, no atomic PostgreSQL delete+audit transaction, no integration rollback test, and no process wiring/configuration.
- Worker-to-sandbox execution, bounded workspace/artifact lifecycle, and live isolation proof.
- Full parent orchestration with dynamic subagent creation/delegation, controlled communication, signed manifests and independent verification.
- Complete dashboard CRUD/routing/live updates.
- A real Agent Reach search/content adapter, isolated Agent Browser, 50-query quality benchmark and network-boundary SSRF validation.
- Full skill lifecycle and memory proposal/validation/deletion/retrieval lifecycle.
- Managed KMS/Secret Manager, full key management and authoritative usage reconciliation.
- Real staging/CI execution, backup/restore, observability, independent security validation and signed release pipeline.

## Priority tracker

Status meanings are intentionally distinct: **Implemented** means code exists; **Tested locally** means relevant tests were actually run and passed; **Validated in staging** requires execution against a designated staging environment. A foundation or partial component does not make its whole priority complete.

| Order | Priority | Status | Existing foundation / exit condition |
|---:|---|---|---|
| 0 | Evidence retention | **Tested locally** | Completed against disposable PostgreSQL 16 and Redis 7: migrations, RLS, bounded deletion, per-record audits, audit-failure rollback, Redis sessions/queue/policy relay. No staging validation claimed. |
| 1 | Execution isolation | **Partially complete; core tested locally** | Bounded task workspaces, immutable artifact export, optional default-deny `sandbox_exec` integration and live rootless-Docker isolation tests pass. Authenticated owner inventory/download, audited deletion and opt-in bounded retention cover registered raw sandbox outputs; migration 018 reconciles legacy objects and ordinary/race PostgreSQL integration pass locally. A constrained owner-gated detached Git worktree manager and durable task/worktree ownership records from migration 019 also pass fresh ordinary/race PostgreSQL integration. Worker edit handoff, owner diff/result APIs, branch mutation and staging validation remain. No staging validation is claimed. |
| 2 | Parent orchestrator and subagents | **Implemented and locally tested; external model validation pending** | Signed bounded delegation, bounded parallel worker dispatch, durable child reports/resumption, typed signed messages, profile-isolated runtimes, tool-free verifier/retries, claims and owner-reviewed merges are implemented. Live Gemini profile validation and verifier calibration against a representative labeled set remain; no credentials are configured. |
| 3 | Owner dashboard | **Incomplete; foundations exist** | Embedded dashboard, navigation, API routes and some approval/control views exist. Agent/task/approval/permission/memory/skill/credential/research workflows and live updates remain incomplete. |
| 4 | Web intelligence | **Incomplete; provider foundations exist** | Exa/Jina/Gemini adapters and provider health integrations exist. A real Agent Reach search/content adapter, isolated browser execution, specialist research tools, quality routing, benchmark and network-boundary security validation remain. |
| 5 | Skills and memory | **Incomplete; basic foundations exist** | A basic skill registry/scanner and scoped persistent memory exist. Discovery, provenance/pinning, robust scanning, sandbox evaluation, owner-reviewed memory lifecycle, full-text retrieval, versioning and adversarial/deletion tests remain. |
| 6 | Credentials and quota | **Incomplete; local foundations exist** | An encrypted in-memory vault primitive and estimated shared quota reservations exist. Persistent encrypted storage, managed key protection, owner key lifecycle, actual usage reconciliation and validated priority/429 recovery remain. |
| 7 | Production infrastructure | **Incomplete; deployment foundations exist** | Compose, migrations, CI configuration and security headers exist. A real staging deployment, remote CI, HA/recovery drills, observability, independent security assessment and signed release/deployment pipeline remain. |

## Priority 0 — Evidence retention

**Status:** Tested locally (completed against disposable real services).
**Current task:** Closed. Implementation, migration, PostgreSQL transaction/rollback test and Redis integration tests all ran and passed against throwaway local service instances. No staging validation is claimed.

### Design decisions and implementation

1. Keep retention disabled in development unless the owner explicitly configures a maximum evidence age. Production requires an explicit policy. No default deletion age is invented.
2. Prune in deterministic, bounded batches ordered by `retrieved_at` and `id`; do not use an unbounded delete.
3. Use PostgreSQL row locking (`FOR UPDATE SKIP LOCKED`) so multiple instances can run the cleanup without selecting already-locked rows.
4. Delete each selected source and insert its audit record in the same PostgreSQL transaction. If an audit insert or commit fails, the evidence deletion rolls back.
5. Provide equivalent local in-memory repository behavior for development tests.
6. Wire the background retention loop into API lifecycle with context cancellation, explicit validated configuration and structured error reporting. Persistent registries do not retain duplicate in-memory evidence copies.
7. Bound cleanup age (1ns–10y), interval (1ns–30d) and batch (1–5000); after opt-in, defaults are 1h and 250 records per batch. A failing batch is logged and retried on the next interval.

### Research sources

- PostgreSQL 18 `DELETE` and `RETURNING`: https://www.postgresql.org/docs/current/sql-delete.html
- PostgreSQL `ALTER TABLE` syntax and table ownership: https://www.postgresql.org/docs/17/sql-altertable.html
- PostgreSQL `SELECT`, `FOR UPDATE`, `SKIP LOCKED` and the required column-level UPDATE privilege: https://www.postgresql.org/docs/current/sql-select.html
- PostgreSQL row-security behavior: https://www.postgresql.org/docs/17/ddl-rowsecurity.html
- Go database transaction semantics: https://go.dev/doc/database/execute-transactions
- Go `context` cancellation: https://pkg.go.dev/context
- Go `time.Ticker`: https://pkg.go.dev/time#Ticker

### Current test status (2026-11-09)

- TDD red phase observed: the initial local-store and registry tests failed because the repository methods were absent; the nil-error-reporter case also failed before validation was added.
- Targeted tests `go test -count=1 -p 1 ./internal/platform ./internal/evidence ./cmd/kavachflow`: **PASS**.
- Full `go build -p 1 -buildvcs=false ./...`: **PASS**.
- Full `go vet -p 1 ./...`: **PASS**.
- Full `go test -count=1 -p 1 ./...`: **PASS**.
- Full `go test -race -count=1 -p 1 ./...`: **PASS**.
- `go mod tidy -diff`, `node --check internal/dashboard/app.js`, `gofmt -l` across Go files, and `git diff --check`: **PASS**.
- Runtime smoke test against a `/tmp` binary: no retention env keeps it disabled; explicit `720h` / `15m` / batch `50` logs it enabled; interval without max age exits non-zero. **PASS**.
- Provisioned test infrastructure after confirming Docker/Podman were unavailable: installed/used the already-present PostgreSQL 16 and Redis 7 packages; initialized a fresh PostgreSQL cluster and database under `/tmp/kavachflow-test-infra`; started PostgreSQL on loopback port 55432 and Redis on loopback port 56379. Test data is disposable and separate from any application database.
- `go test -count=1 -p 1 -tags=integration -v ./...` with `KAVACHFLOW_REQUIRE_INTEGRATION=1`, `KAVACHFLOW_TEST_DATABASE_URL` and `KAVACHFLOW_REDIS_ADDR`: **PASS** against live PostgreSQL 16 and Redis 7. The PostgreSQL case applied schema plus migrations `002` through `008`, tested restricted migrator/runtime logins and RLS, bounded oldest-first retention, per-record audits and audit-failure rollback. Redis session, policy/audit relay and queue integration tests all executed and passed. No service-backed integration case skipped.
- The same full tagged suite under the race detector, `go test -race -count=1 -p 1 -tags=integration -v ./...`: **PASS**, no skips.
- Test-driven live debugging corrected two existing DDL/privilege defects: schema and `002-hardening.sql` had invalid multi-table `ALTER TABLE` statements; PostgreSQL row-locking required `UPDATE` privilege on at least one selected column, so migration `008` grants only `UPDATE(id)` to the runtime role. The tagged integration test then passed on a fresh database.
- Priority 0 is complete for local implementation and test-infrastructure verification. Staging/production retention behavior is not claimed.

### Remaining environment blockers (later priorities)

- No designated staging host or real staging environment has been provided.
- No Git remote is configured. Local commits are possible; remote CI/release verification cannot be triggered until a remote is configured by the owner.
- No real OIDC tenant/MFA policy or cloud KMS/Secret Manager access is configured in this environment.

## Priority 1 — Execution isolation

**Status:** Tested locally against a real dedicated rootless Docker daemon. No staging/production validation is claimed.

### Design decisions and implementation

1. `WorkspaceManager` creates a fresh, random per-run directory below the configured workspace root with private permissions. Input paths are checked as relative paths and written through Go's rooted filesystem API. The aggregate input workspace byte budget is enforced before writing.
2. The container never bind-mounts the host workspace. Inputs are streamed as a tar archive over `docker exec` into a bounded tmpfs at `/workspace`; the tmpfs is `noexec`, `nosuid` and `nodev`. The host workspace size limit cannot exceed the container memory limit.
3. The runner accepts only an allowlisted image pinned by SHA-256 digest, uses `--pull=never`, and requires an explicitly configured Docker Unix socket. It probes that exact daemon and refuses rootful Docker, missing cgroup v2/systemd, or missing built-in seccomp capability.
4. Container policy is fixed to no network, read-only root, built-in seccomp, `no-new-privileges`, all capabilities dropped, non-root UID/GID 65532, and finite memory/swap, CPU, PID and runtime limits. The integration test inspects the actual root mount (`ro`), network interfaces (only `lo`), `NoNewPrivs`, `CapEff`, `Seccomp`, and live cgroup values.
5. Output is streamed from `tar` inside the container through the host parser. The parser rejects absolute/traversal paths, duplicate names, symlinks, hardlinks and special files; it enforces aggregate byte/file counts before publication. Artifacts are stored as read-only content-addressed SHA-256 objects and returned as references. Stdout/stderr are capped at 1 MiB each.
6. Containers are removed even on context cancellation. The former `Runner.Run` bind-mount code path is disabled; callers must use `RunIsolated` with `WorkspaceManager`, so the legacy unbounded host mount cannot bypass the storage boundary.
7. `sandbox_exec` is a distinct ADK tool. The worker binds both an execution lease and task ID to each invocation. The tool verifies the task matches the active lease, then passes through `ExecutionGateway` for kill-switch, revocation, default-deny permission and audit checks. An owner must explicitly allow `sandbox_exec` / `execute` on the exact `task:<task-id>` resource. Missing/mismatched leases and missing permission do not reach Docker.
8. Worker registration is opt-in. `KAVACHFLOW_SANDBOX_IMAGE`, `KAVACHFLOW_SANDBOX_DOCKER_HOST` (Unix socket), and `KAVACHFLOW_SANDBOX_ARTIFACT_ROOT` are mandatory; invalid or incomplete settings fail closed. With no sandbox settings, the tool is not registered. The configured rootless daemon is preflighted before registration.
9. Artifact storage and hashes are implemented. Registered raw sandbox exports and proposal-linked artifacts appear in the authenticated owner's cursor-paginated inventory; downloads verify content hashes and require an audit write. Bounded text preview is available for merge proposals. Retention/deletion, reconciliation of legacy objects and project repository/worktree integration remain open. Host filesystem and host terminal tools remain disabled.

### Current test status (2026-11-09)

- TDD red phases were observed for workspace manager, runner integration, task-bound tool authorization and worker sandbox configuration before their implementations were added.
- `go build -p 1 -buildvcs=false ./...`: **PASS**.
- `go vet -p 1 ./...`: **PASS**.
- `go test -count=1 -p 1 ./...`: **PASS**.
- `go test -race -count=1 -p 1 ./...`: **PASS**.
- `go test -count=1 -p 1 -tags=integration ./...`: **PASS** against fresh disposable PostgreSQL 16 and Redis 7 services plus the dedicated rootless Docker daemon; no integration cases skipped.
- `go test -race -count=1 -p 1 -tags=integration ./...`: **PASS** against a separate fresh PostgreSQL 16 database, Redis 7 and the same rootless Docker daemon; no races or integration skips.
- Real container tests verify task input import, read-only root mount, `network=none` (only loopback interface), built-in seccomp active, no-new-privileges, zero effective capabilities, memory/CPU/PID cgroups, bounded tmpfs, artifact export and cancellation cleanup. A second end-to-end test invokes the ADK tool through the execution gateway after an explicit owner grant and verifies the same isolation and artifact lifecycle.
- `go mod tidy -diff`, `node --check internal/dashboard/app.js`, `gofmt -l` across Go files, and `git diff --check`: **PASS**.
- A live integration attempt exposed that `docker cp` omitted files created on the tmpfs in this rootless configuration. The final implementation streams tar directly through `docker exec`, and the integration tests now verify the exported file content and hashes.
- A previous integration attempt reused a PostgreSQL database with tables owned by a prior disposable migration role. The final full suites each used a fresh test database; no application database was changed.
- **Not validated:** designated staging topology, external egress controls outside the container network namespace, daemon restart during active execution, artifact retention/deletion behavior in staging, and production durability/backup policy.

## Priority 2 — Parent orchestration and subagents

**Status:** Orchestration and collaboration features are implemented and tested locally. External model behavior and calibrated verifier quality remain unvalidated; no staging validation is claimed.

### Implemented

1. **Dependency-aware scheduling.** A task can be claimed only after every declared dependency exists and is `completed`. Missing prerequisites remain recoverable; rejected or failed prerequisites produce an explicit terminal dependency error instead of retrying forever.
2. **Owner-controlled result verification.** `POST /api/tasks/{id}/verification` accepts `accept` or `reject` and an optional note up to 1000 bytes. The task state and `task.verified` audit record are atomic. Only the owner-authenticated API route exposes the decision.
3. **Persisted parent-child linkage.** Child tasks store `parent_task_id` and delegation depth. Depth is capped at two; only five active children are permitted per parent. The PostgreSQL repository serializes child creation on the parent row, so concurrent calls cannot exceed the limit.
4. **Signed execution envelopes.** Ed25519 manifests bind child task, parent task, target agent, issuer, tool and memory allowlists, model, LLM-call budget, expiry and nonce. The signing key is stable and owner-configured. Manifest verification and current worker-profile intersection happen before a child can claim the task.
5. **Default-deny delegation.** `delegate_task` is registered only when `KAVACHFLOW_AGENT_MANIFEST_SIGNING_KEY` is configured. The tool is still denied unless the parent has an explicit owner grant for `delegate_task`; target workers must already be owner-created and activated. A child receives no inherited parent permission.
6. **Worker capability confinement.** Direct and delegated worker runs bind a copy of the owner-configured tools and memory scopes to the invocation. A signed manifest narrows those capabilities further. `task-private` is automatically retained as the worker's own result scope; migration `011-worker-task-private-result-scope.sql` backfills existing workers without widening any other scope. Profile slices are copied on repository ingress and egress.
7. **Durable result aggregation.** Child output, owner accept/reject notes, and terminal failure reasons are retrieved through an error-returning repository method. Parent resumption is represented by a transactional `task.resume` outbox event and a matching audit record. PostgreSQL row locks serialize sibling verification/failure transitions; the final terminal child queues one parent resume. Children which finish before the parent's first result are also detected and cause a parent resume rather than leaving it stuck in `awaiting_children`.
8. **Terminal failure propagation.** A rejected/failed dependency immediately fails its dependent task. Exhausted worker retries are persisted as a `failed` task plus audit before dead-letter handoff. Parents resume after every child is `completed`, `rejected` or `failed`; failure reasons are included in the parent's untrusted child-report context. A failed event retries its dead-letter handoff if Redis was unavailable after the database transition.
9. **Bounded parallel worker scheduling.** Redis batches and recovered pending entries are both processed by the same worker pool. `KAVACHFLOW_WORKER_CONCURRENCY` defaults to four and is bounded from one to eight. Cancellation stops new scheduling and waits for active handlers. Sandbox workspaces are unique per task/run and are exported as immutable SHA-256 artifacts.
10. **Migration readiness.** Current schema readiness requires every applied migration marker from `002-hardening` through `017-sandbox-artifact-deletion` (including evidence-retention, task-tree, message, merge, ADK session, raw artifact inventory and deletion lifecycle migrations) before the worker accepts work.
11. **Signed agent messaging.** Parent and child agents can send bounded messages through `send_agent_message` and read only their own inbox through `read_agent_messages`. Sender identity and task ID come from the live execution lease, not tool arguments. The Ed25519 signature binds task, sender, recipient, nonce, key ID, content, content hash and timestamp. The receiver verifies the signature and hash before exposing the message. The repository rejects inactive senders, out-of-tree recipients, duplicate IDs/nonces and messages outside the sender's running task. PostgreSQL uses a unique nonce and append-only runtime privileges (SELECT/INSERT only); message creation and its audit event are one transaction. Tool authorization remains default-deny and owner-scoped.

### Remaining validation for Priority 2

- **Verifier quality:** run live Gemini validation and calibrate the verifier against a representative labeled task/result set. Keep owner accept/reject as the final authority; model output is advisory.
- **Per-agent model profiles:** validate eligible profile/model combinations against live Gemini and measure actual usage. No Gemini credentials are present in this environment; usage reconciliation is also tracked under P6.
- **Operational staging:** validate delegated execution, worker restarts, cancellation and parent resumption against the designated staging topology before production use.

### Corrected Part 1 verification record (2026-11-10 UTC / 2026-11-11 Pakistan local)

The VPS clock reported `2026-11-10` UTC (`date -Is`); `TZ=Asia/Karachi date -Is` reported `2026-11-11` at UTC+05:00. The authoritative environment date for this run is **2026-11-10 UTC**. All date labels for this Part 1 verification below use UTC and show the Pakistan local date separately where useful. This record supersedes earlier unqualified November 11 labels and the previously unverified tagged-integration claims.

**Local-only verification (confirmed by the current independent review; not rerun in this correction):**

- `go test -count=1 -p 1 ./...` — reported **PASS**.
- `go test -race -count=1 -p 1 ./...` — reported **PASS**.
- `go vet -p 1 ./...` — reported **PASS**.
- `go build -p 1 -buildvcs=false ./...` and API binary build — reported **PASS**.
- `go mod tidy -diff` — reported **PASS**, no module changes required.
- `node --check internal/dashboard/app.js` — reported **PASS**.
- Repository-wide `gofmt -l` — reported **PASS**, no files listed.
- `git diff --check` — reported **PASS** by the independent review and rerun after this correction's documentation edit.

These local-only results are distinguished from the service-backed integration runs below; they were not all repeated during this verification correction.

**Service versions and provenance for the authoritative runs:**

- PostgreSQL `16.15` (`Ubuntu 16.15-0ubuntu0.24.04.1`), Redis `7.0.15`, Go `1.26.10`.
- Docker CLI `29.1.3`; a **new, transient rootless Docker Engine `29.9.3`** was provisioned for the authoritative final runs, with a dedicated data root, exec root, RootlessKit state directory and Unix socket in `/var/tmp`. RootlessKit was `3.3.0`, slirp4netns `1.2.1`, cgroup v2. The daemon reported `name=rootless`, `name=cgroupns` and `name=seccomp,profile=builtin`.
- The fresh daemon was configured with `--bridge=none --iptables=false --ip6tables=false`; the sandbox integration cases themselves run with `--network none`. Its data root began empty. The already-cached `alpine:3.21` image was exported from the pre-existing rootless image cache and loaded into the new daemon, preserving the digest `sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab`.
- A separate, pre-existing rootless Docker user service was not used for the authoritative final runs and was not stopped or modified.

**Authoritative ordinary service-backed run — exit 0:**

A fresh database `kavachflow_service_verify_test` was created in the new PostgreSQL cluster on `127.0.0.1:56542`; it had zero public tables before the test. Fresh Redis on `127.0.0.1:56496` returned `PONG` and `DBSIZE 0`. The exact command/environment was:

```sh
KAVACHFLOW_REQUIRE_INTEGRATION=1 \\
KAVACHFLOW_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:56542/kavachflow_service_verify_test?sslmode=disable' \\
KAVACHFLOW_REDIS_ADDR='127.0.0.1:56496' \\
KAVACHFLOW_SANDBOX_DOCKER_HOST='unix:///var/tmp/pvfy-dk-M3VBux/docker.sock' \\
KAVACHFLOW_SANDBOX_TEST_IMAGE='alpine@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab' \\
go test -count=1 -p 1 -tags=integration -v ./...
```

Result: **exit 0; 293 `=== RUN` records, 201 top-level PASS, 92 nested subtest PASS, 293 total PASS, zero skips, zero failures**.

**Authoritative race-enabled service-backed run — exit 0:**

A separate fresh database `kavachflow_service_verify_race_test` and fresh Redis process on `127.0.0.1:56497` were used, with the same new transient rootless Docker daemon. The exact command/environment was:

```sh
KAVACHFLOW_REQUIRE_INTEGRATION=1 \\
KAVACHFLOW_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:56542/kavachflow_service_verify_race_test?sslmode=disable' \\
KAVACHFLOW_REDIS_ADDR='127.0.0.1:56497' \\
KAVACHFLOW_SANDBOX_DOCKER_HOST='unix:///var/tmp/pvfy-dk-M3VBux/docker.sock' \\
KAVACHFLOW_SANDBOX_TEST_IMAGE='alpine@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab' \\
go test -race -count=1 -p 1 -tags=integration -v ./...
```

Result: **exit 0; 293 `=== RUN` records, 201 top-level PASS, 92 nested subtest PASS, 293 total PASS, zero skips, zero failures and zero data-race reports**. Both test process exit codes were captured independently by the job runner as `0`.

**Proof of service-backed execution in both complete runs:**

The following tests each appeared as `--- PASS` in both logs:

- `TestPostgresMigrationsRLSAndAtomicCompletion` — fresh schema install, migrations `002`–`013`, upgrade from the checked-in pre-010 schema snapshot, restricted migrator/runtime roles, RLS, role membership escalation, migration readiness and rollback. The test also invokes its delegation/concurrency and evidence-retention integration helpers.
- `TestRedisOwnerSessionStoreTTLAndAtomicTake` — Redis-backed session TTL and atomic take.
- `TestRedisPolicyStateAuditOutboxAndRelay` — Redis policy state, audit outbox and relay.
- `TestRedisQueueRoundTrip` — Redis stream queue round trip.
- `TestSandboxStartupPreflightUsesConfiguredRootlessDaemon` — preflight against the newly provisioned daemon.
- `TestOwnerAuthorizedSandboxToolExecutesInRootlessContainer` — owner-authorized execution and artifact export in a real rootless container.
- `TestRootlessDockerRunsWithEnforcedIsolationAndExportsArtifacts` — container network isolation, read-only root, seccomp, no-new-privileges, zero effective capabilities, CPU/memory/PID controls and artifact export.

No application or production database was used. The ordinary and race runs used different initially empty PostgreSQL databases and separate empty Redis processes. `cmd/migrate` reported `[no test files]`; this is not a skipped integration case.

**Discarded attempts and corrections (not counted as passes):**

- An early race attempt reused a database that had already been migrated by an earlier attempt. The PID-specific new migrator then failed to reapply `schema.sql` to tables owned by the previous migrator (`SQLSTATE 42501: must be owner of table tasks`). That run was excluded. A new empty database was created and the complete race suite then passed.
- A first isolated rootless Docker attempt used incompatible RootlessKit settings (`--slirp4netns-sandbox=true` with `--detach-netns`) and failed. A second attempt hit the host's unavailable bridge netfilter sysctl. The successful daemon used `slirp4netns` sandbox/seccomp `auto` and disabled the default bridge/iptables; both complete suites passed on it.
- One intermediate `/tmp`-based run was interrupted when its temporary directories and processes disappeared. It is not counted as either authoritative result. The full ordinary and race suites were rerun successfully using the stable `/var/tmp/pvfy-*` paths and the newly provisioned daemon described above.

**Cleanup and final temporary-path evidence:**

- The authoritative run created `/var/tmp/pvfy-pg-LeZgUN` (fresh PostgreSQL cluster, loopback port `56542`), `/var/tmp/pvfy-rd-Di8UWi` (two Redis 7.0.15 processes on `56496` and `56497`, image-transfer archive and run logs), and `/var/tmp/pvfy-dk-M3VBux` (transient rootless Engine 29.9.3 data/exec roots, RootlessKit state, Unix socket and unit name `pvfy-docker-pvfy-dk-M3VBux.service`).
- Before removal, the two exact test databases were explicitly dropped; Redis received `SHUTDOWN NOSAVE` on both run-owned ports; PostgreSQL was stopped with `pg_ctl -m fast -w stop`; the transient rootless Docker systemd user unit was stopped and reset; the socket and processes were verified absent. The three directories and the three `/root/.kvf-*-path` markers were then removed. Follow-up probes confirmed port `56542`, Redis ports `56496`/`56497`, and the transient Docker socket/unit were inactive/absent. `docker ps -a` on the newly provisioned daemon was empty before stop.
- The pre-existing rootless Docker daemon at `/run/user/1000/docker.sock` was left running and untouched. It also had zero containers at final inspection.
- **Unexpected disappearance of older temporary paths:** at initial inspection, `/tmp/kavachflow-test-infra` (333 MB, birth `2026-11-09 14:29 UTC`) and `/tmp/kavachflow-part1.0ZRvmx` (107 MB, birth `2026-11-10 18:32 UTC`) were present, permission-restricted and contained live PostgreSQL/Redis services on ports `55432`/`56379` and `57432`/`57379`, respectively. This verification issued no deletion, `dropdb`, `pg_ctl stop` or Redis shutdown command against those older paths/services. After an intermediate run was interrupted, both directories and all those service listeners disappeared. Their disappearance was not performed by this verification and its cause is unknown; it must not be described as cleanup by this task.
- **Later P2-tagged temporary path:** `/tmp/kavachflow-p2-message-Zdgpux` appeared after the authoritative suites (birth `2026-11-10 21:02:22 UTC`, owner `postgres:postgres`, mode `0700`, approximately 88 MB). Its read-only inventory showed a PostgreSQL data directory/log and Redis pid/log files. A PostgreSQL process on loopback port `56783` and Redis process on `56784` were initially observed; at the final probe both services were stopped, pid files had been removed, and both ports refused connections. The PostgreSQL and Redis logs recorded shutdown requests at `21:03:58 UTC`, but this verification did not issue those shutdown commands. The directory remains and was not removed or modified; its creator and purpose are not confirmed. Do not treat it as disposable Part 1 test data.
- **Late unverified source files:** `infrastructure/database/migrations/014-typed-agent-messages.sql` appeared with birth/mtime `2026-11-10 20:59:22 UTC`, after the successful race suite had completed at approximately `20:58:50 UTC`. It is untracked and was not opened, changed or exercised. The authoritative service-backed runs therefore validate only `schema.sql` plus migrations `002`–`013`; migration `014` and typed-message behavior remain unverified by this correction. Additional untracked `internal/worker/verifier.go` (birth `2026-11-10 21:05:43 UTC`) and `internal/worker/verifier_test.go` (birth `2026-11-10 21:04:51 UTC`) also appeared after the initial status capture; their contents were not inspected or tested in this verification. Preserve these concurrent changes and do not assume they passed the checks recorded above.
- At final inspection, `/tmp/kavachflow-p2-message-Zdgpux` was the remaining KavachFlow-named directory in the shallow `/tmp`/`/var/tmp` scan. Ports `55432`, `57432`, `56379`, `57379`, `56384`, `56385`, `56783` and `56784` were not accepting connections at that final probe. This records observed state, not who stopped the older services or the later P2 services. Other matching temporary files outside the inspected directory roots were not deleted by this task.

No staging, production, remote CI or deployment validation is claimed. The complete tagged integration and race gates are locally verified against fresh PostgreSQL, Redis and a newly provisioned rootless Docker daemon for the schema/migration set through `013` only. Migration `014`, the late untracked verifier files, the remaining P2-tagged temporary directory, and staging/production behavior remain unverified.

## Change log

| Date | Priority | Change | Files touched | Verification |
|---|---|---|---|---|
| 2026-11-09 | Step 0 | Created takeover tracker after reading the Codex session and capturing the current repository baseline. | `TAKEOVER.md` | Baseline build, vet and default test suite passed before this file was created. |
| 2026-11-09 | Priority 0 implementation | Implemented bounded owner-configured retention and test-first unit/integration coverage; initial code commit `66e68a1`. | `cmd/kavachflow/main.go`, `cmd/kavachflow/retention_config.go`, `cmd/kavachflow/retention_config_test.go`, `internal/evidence/registry.go`, `internal/evidence/retention.go`, `internal/evidence/retention_test.go`, `internal/platform/evidence_retention.go`, `internal/platform/retention_test.go`, `internal/platform/postgres_integration_test.go`, `internal/platform/postgres_retention_integration_test.go`, `README.md`, `plan.md`, `RESEARCH_REVIEW.md` | Local unit/build/vet/race checks passed. PostgreSQL integration initially unavailable; later provisioned disposable services. |
| 2026-11-09 | Priority 0 live integration fixes | Fixed invalid table-wise RLS DDL in `schema.sql` and `002-hardening.sql`; added narrow row-lock privilege migration `008-evidence-retention.sql`; validated all PostgreSQL and Redis integration cases on real local services. | `infrastructure/database/schema.sql`, `infrastructure/database/migrations/002-hardening.sql`, `infrastructure/database/migrations/008-evidence-retention.sql`, `TAKEOVER.md`, `README.md`, `plan.md`, `RESEARCH_REVIEW.md` | `go test -count=1 -p 1 -tags=integration -v ./...` **PASS** against fresh PostgreSQL 16 database and Redis 7; no integration skips. Full build, vet, default tests, race tests, and tagged integration race suite passed before commit. |
| 2026-11-09 | Priority 1 execution isolation | Added bounded per-run workspaces, validated tar artifact export, content-addressed immutable objects, a no-network rootless Docker runner, owner-authorized `sandbox_exec`, opt-in worker wiring and live integration coverage. Disabled the legacy unbounded bind-mount runner. | `internal/sandbox/workspace.go`, `internal/sandbox/workspace_test.go`, `internal/sandbox/runner.go`, `internal/sandbox/runner_test.go`, `internal/sandbox/runner_integration_test.go`, `internal/agenttools/sandbox_exec.go`, `internal/agenttools/sandbox_exec_test.go`, `internal/agenttools/sandbox_exec_integration_test.go`, `internal/agenttools/lease_context.go`, `internal/agenttools/lease_context_test.go`, `internal/worker/handler.go`, `cmd/agent-worker/main.go`, `cmd/agent-worker/sandbox_config.go`, `cmd/agent-worker/sandbox_config_test.go`, `cmd/agent-worker/sandbox_config_integration_test.go`, `README.md`, `TAKEOVER.md` | Full build, vet, unit, unit-race, tagged integration and tagged integration-race suites **PASS** on fresh PostgreSQL 16 databases, Redis 7 and a dedicated rootless Docker daemon. `go mod tidy -diff`, JS syntax, gofmt and `git diff --check` **PASS**. No staging validation claimed. |
| 2026-11-09 | Priority 2 foundation | Added dependency-aware task claims, owner-only audited accept/reject verification, worker pending-dependency recovery and migration `009-task-dependency-arrays.sql`. | `internal/platform/repository.go`, `internal/platform/store.go`, `internal/platform/postgres.go`, `internal/platform/task_orchestration_test.go`, `internal/platform/postgres_integration_test.go`, `internal/worker/handler.go`, `internal/worker/handler_test.go`, `cmd/agent-worker/main.go`, `internal/api/api.go`, `internal/api/api_test.go`, `infrastructure/database/schema.sql`, `infrastructure/database/migrations/009-task-dependency-arrays.sql`, `README.md`, `TAKEOVER.md` | Targeted unit and fresh-PostgreSQL tagged integration tests **PASS**. |
| 2026-11-10 | Priority 2 orchestration, collaboration controls and messaging | Added Ed25519 manifests, owner-activated workers, default-deny `delegate_task`, atomic child/outbox/manifest/audit persistence, bounded parallel scheduling, per-invocation capability narrowing, durable child-report aggregation, serialized parent resumption, terminal failure propagation, worker result-scope migration `011`, signed task-tree messaging, recipient-only inbox tools and append-only message migration `012`; then added expiring shared-file claims, overlap prevention, owner-managed claim release, immutable-artifact merge proposals, owner review/apply APIs and migration `013`. | `cmd/agent-worker/main.go`, `cmd/agent-worker/worker_pool.go`, `cmd/kavachflow/project_merge_config.go`, `internal/agenttools/delegate_task.go`, `internal/agenttools/agent_messages.go`, `internal/agenttools/workspace_files.go`, `internal/agenttools/lease_context.go`, `internal/orchestration/manifest.go`, `internal/platform/model.go`, `internal/platform/repository.go`, `internal/platform/store.go`, `internal/platform/postgres.go`, `internal/platform/file_claims.go`, `internal/sandbox/project_merge.go`, `internal/worker/handler.go`, `infrastructure/database/schema.sql`, migrations `010`–`013`, related unit/integration tests, `README.md`, `TAKEOVER.md` | Initial unit and tagged integration suites passed; final complete ordinary/race and tagged ordinary/race suites were subsequently verified on 2026-11-10 UTC / 2026-11-11 Pakistan local with zero skips (see the corrected Part 1 verification record). Independent verification, per-agent model/runtime isolation and typed message categories remain. |
| 2026-11-10 UTC | Part 1 baseline hardening | Closed PostgreSQL runtime-role escalation/readiness gaps; validated ownership for all protected tables, including `agent_messages`, `file_claims` and `merge_proposals`; checked inherited `USAGE` and `SET ROLE` privileges separately; bound execution leases to running assigned tasks; bounded worker retry/model budgets and added regression tests. | `internal/platform/postgres.go`, `internal/platform/postgres_integration_test.go`, `internal/controlplane/gateway.go`, `internal/controlplane/gateway_test.go`, `internal/worker/handler.go`, `internal/worker/handler_test.go`, `cmd/agent-worker/main.go`, `cmd/agent-worker/worker_pool.go`, `cmd/agent-worker/worker_pool_test.go`, sandbox test fixtures, `README.md`, `TAKEOVER.md` | Corrected verification on 2026-11-10 UTC / 2026-11-11 PKT: full ordinary and race unit suites; full PostgreSQL/Redis/rootless-Docker integration and integration-race suites (293 executions each, 0 skips/failures); vet/build/module tidy/JS syntax/gofmt/diff checks all **PASS**. Cleanup and pre-existing temporary paths are detailed above. No commit or push. |

## Current handoff snapshot for the next agent (2026-11-10 UTC / 2026-11-11 Pakistan local)

**This section is the authoritative continuation brief.** Use it together with `plan.md`; where older prose above conflicts with this section, use this snapshot and verify the code before making assumptions. The backlog count is **41 remaining grouped workstreams**, not 41 individual commits or small tickets. Each item is a workstream that may need to be split into implementation and test tasks.

### Repository state and operating constraints

- Repository: `/root/Desktop/kavachflow`; branch: `master`.
- Latest committed revision: `b9231e1 feat: gate dependent tasks on owner verification`.
- The current working tree contains substantial **uncommitted modifications and new files**, including the signed orchestration, worker pool, agent messaging, file claims, merge proposal, workspace file tools, project merger and migrations `010`–`015`. **Do not reset, clean, checkout over, or discard this work.** Inspect `git status` and `git diff` before touching shared files.
- `git remote -v` returns no configured remote. No remote CI, push, PR or release has been run. Continue locally; do not add a remote, push, publish, or create a PR unless the owner explicitly asks.
- This correction used a newly initialized PostgreSQL 16.15 cluster, separate fresh Redis 7.0.15 processes and a newly provisioned transient rootless Docker Engine 29.9.3, all with independent temporary data roots for each required test path. The transient daemon and test resources were stopped and removed after verification. A separate pre-existing rootless daemon was left untouched. Older restricted `/tmp` directories observed at the start later disappeared during an interrupted run; this task did not remove them and their disappearance is unexplained (details in the corrected verification section). No application database was used.
- No designated staging host, real OIDC tenant/MFA policy, cloud KMS/Secret Manager project, or production credentials are configured.
- **Documentation alignment:** `README.md` records shared-file claims, owner-reviewed artifact merges, the authenticated cursor-paginated artifact inventory, audited downloads/deletion, retryable tombstones and opt-in retention, plus owner task-result/verifier-output controls; legacy-object reconciliation, repository/worktree integration and external verifier evaluation remain open.
- Keep all privileged actions default-deny and owner-authorized. Treat worker/agent outputs and retrieved web content as untrusted. Do not mark a task complete merely because a model reports success; retain human owner acceptance.

### What has been implemented so far

#### Priority 0 — Evidence retention: locally complete and tested

- Added explicit owner-configured, opt-in evidence retention with bounded age, interval and batch-size validation; retention remains disabled unless configured.
- Implemented deterministic oldest-first bounded pruning, PostgreSQL row locking with `SKIP LOCKED`, atomic evidence deletion plus per-record audit insertion, and rollback when audit persistence fails.
- Added equivalent in-memory behavior, API lifecycle startup/cancellation and structured error reporting.
- Fixed invalid multi-table RLS DDL and added the narrow `UPDATE(id)` privilege required by PostgreSQL row locking (`008-evidence-retention.sql`).
- Validated with ordinary tests, unit race tests, and full tagged integration plus tagged integration race tests against disposable PostgreSQL 16 and Redis 7. **No staging/production validation is claimed.**

#### Priority 1 — Execution isolation: core implemented and tested; two workstreams remain

- Added unique per-run bounded workspaces, validated relative paths, byte/file limits, and tar-stream import/export without bind-mounting the host workspace.
- Added a rootless-Docker runner using an allowlisted digest-pinned image, `--pull=never`, no network, read-only root, bounded tmpfs, non-root UID/GID, dropped capabilities, `no-new-privileges`, seccomp, and memory/CPU/PID/runtime limits.
- Added output validation that rejects traversal, absolute paths, duplicate entries, links and special files; artifacts are immutable SHA-256-addressed objects and stdout/stderr are bounded.
- Disabled the legacy unbounded bind-mount execution path. Added an opt-in `sandbox_exec` tool, bound to the active task/execution lease and routed through kill-switch, revocation, permission and audit checks. Missing configuration or owner grant fails closed.
- Ran real rootless-Docker integration checks for mount/network/security/cgroup properties, artifact export/hash and cancellation cleanup.
- Still open: artifact retention/deletion controls and project repository/branch/worktree integration (see P1.1–P1.2).

#### Priority 2 — Parent orchestration and subagents: two workstreams remain; typed messaging is complete locally

- Added dependency-aware task claims; unfinished dependencies are recoverable and rejected/failed dependencies fail dependents explicitly.
- Added owner-only, one-time accept/reject task-result verification with an atomic audit record.
- Added parent/child task linkage, delegation depth capped at two, a maximum of five active children per parent, transactional task/outbox/manifest/audit creation, and serialized child creation.
- Added Ed25519-signed, expiring manifests binding parent/child/agent identity, issuer, tool and memory allowlists, model, LLM-call budget and nonce. Workers must be owner-created/activated; delegation is default-deny and does not inherit parent grants.
- Bound each worker invocation to copied owner-configured tool and memory scopes; signed manifests narrow those scopes further. Added task-private result scope and migration `011`.
- Added durable child result/failure aggregation and transactional `task.resume` outbox/audit events; sibling completion is serialized, parent resumption is idempotent, terminal failure reasons are surfaced as untrusted context, and failed dead-letter handoff is retried.
- Added a bounded worker pool (`KAVACHFLOW_WORKER_CONCURRENCY`, default 4, range 1–8) for fresh and recovered Redis entries; cancellation stops new scheduling and waits for active handlers.
- Added signed, durable parent/child messages. Sender/task identity is lease-derived; Ed25519 binds task, sender, recipient, nonce, key ID, content hash and timestamp. Inbox reads are recipient-only, task-tree scoped and signature-verified. PostgreSQL runtime permissions are append-only; message and audit insertion are transactional. Migration `012`.
- **Additional collaboration implementation completed after the earlier tracker text:** expiring shared-workspace file claims with normalized paths, a maximum 15-minute claim lifetime, task-tree overlap/conflict prevention, expiry/release and audit records; owner can inspect/release claims. Added merge proposals tied to immutable SHA-256 artifacts and optional base hashes, owner review, compare-and-swap protection, rooted filesystem writes, cross-process locking, atomic replacement and audit. Added owner APIs and migration `013-file-claims-and-merge-proposals.sql`. The merge feature is configuration-gated by `KAVACHFLOW_PROJECT_ROOT` and `KAVACHFLOW_SANDBOX_ARTIFACT_ROOT`; absent/invalid configuration fails closed.
- Added typed signed-message kinds (`coordination`, `result`, `blocker`, `review_request`), strict kind validation, backward-compatible normalization of older callers to `coordination`, and migration `014-typed-agent-messages.sql`. The kind is covered by the message signature and persisted by PostgreSQL. Coordination can route between active task-tree participants; result, blocker and review-request kinds are restricted to ancestors in both repositories. Result payloads can cite merge proposals by proposal ID/hash and evidence by stored source ID/content hash; repository writes resolve each reference. Sending is owner-permission-gated for the exact recipient, and recipient/task-tree scope is enforced again by the repository. Unit tests and fresh PostgreSQL ordinary/race integration cover malformed/unresolved references, permission denial and routing. Message contents remain untrusted. P2.3 is locally complete; live multi-agent Gemini behavior is not claimed.
- Implemented an independent, tool-free ADK verifier runtime with a distinct durable session app. It receives explicit acceptance criteria and worker output encoded as untrusted JSON data, emits a bounded strict-JSON report, and must quote exact excerpts from the worker output for every criterion. The report is atomically persisted with the task-private result. Verifier outages or malformed reports are recorded as `needs_owner`; no result changes task state, which remains subject to owner accept/reject. The owner view presents criterion findings and evidence; owner-triggered retries reuse saved worker output and invoke no tools. Unit coverage includes worker/verifier disagreement, missing evidence, malformed output and verifier outage. Live Gemini model behavior and calibrated verifier quality remain unverified.
- Added owner-configured worker model, additional system instructions and model-call budget to agent profiles. The worker resolves a distinct cached ADK runtime/session app by model plus instruction profile. `KAVACHFLOW_ALLOWED_WORKER_MODELS` is a deployment allowlist; the primary model is included automatically. Delegation must match the owner-assigned worker model and its budget, and the signed manifest carries that selected model and bounded budget. Runtime calls use the shared project quota ledger. Unit and fresh PostgreSQL integration tests cover model allowlisting, profile persistence, budget bounding and delegation selection. Profile edit/version lifecycle and runtime-instance operational metrics are locally implemented and tested. Still required: live multi-model Gemini validation. Provider usage reconciliation is tracked under P6.4.
- Fresh PostgreSQL 16 integration and race integration passed for migration 014, typed message persistence/routing, agent-profile JSON round-trip, signed model/call budget enforcement, schema readiness and legacy schema upgrade through migrations 010–014. Exact commands used the throwaway database URL on loopback port 56785 for profile persistence and port 56787 for typed-routing checks, with `KAVACHFLOW_REQUIRE_INTEGRATION=1`, `-count=1 -p 1 -tags=integration`, and corresponding `-race` invocation.
- P2.2 research: Google ADK Go uses explicit `Agent`, `Runner`, and `SessionService` boundaries; separate session app/runtime instances isolate profile contexts: https://github.com/google/adk-go/blob/main/AGENTS.md and https://github.com/google/adk-docs/blob/main/docs/sessions/session/index.md. OWASP recommends limiting agent capabilities and controlling tool authority: https://genai.owasp.org/llmrisk/llm062025-excessive-agency/.

#### Existing foundations in the remaining priorities

- **Dashboard:** embedded owner dashboard, navigation, owner-authenticated APIs and some approval/control views exist. The UI is not a complete owner console; much of its current rendering remains generic table-based UI.
- **Web intelligence:** Exa/Jina/Gemini adapters, evidence persistence, URL checks and provider health/doctor integrations exist. Agent Reach is health-detected but not a complete search/content adapter; Agent Browser is health-detected but interactive isolated browsing is unavailable.
- **Skills and memory:** a basic skill registry/scanner and scoped persistent memory foundations exist. Scanner depth, skill discovery/pinning/loading/sandbox evaluation, shared-memory proposal lifecycle and robust full-text retrieval/versioning remain incomplete.
- **Credentials and quota:** an AES-GCM vault primitive and shared estimated quota reservations exist. The vault is in-memory rather than persistent managed secret storage; authoritative provider usage reconciliation is absent.
- **Production:** Compose/container configuration, schema/migrations, CI workflow configuration and baseline security controls exist. There is no configured remote CI run or staging deployment; HA, disaster recovery, observability and independent security/release gates remain.

### Remaining backlog — grouped workstreams

The following IDs are stable handles for Codex to use in plans, commits and progress updates. Do not close an item based only on code presence: add tests, run the relevant suite, record evidence and update this file.

#### P1 — Execution isolation and developer workflow (2 remaining)

1. **P1.1 — Owner-facing artifact lifecycle (implemented locally; staging validation pending).** A cursor-paginated, authenticated owner inventory covers registered raw sandbox outputs and merge-proposal artifacts. Raw exports are registered against the running task/agent in the same PostgreSQL transaction as the audit event; duplicate/invalid registrations fail atomically. Owner downloads verify content hashes and fail closed if access auditing fails; text previews remain bounded and render inert text. Audited tombstone deletion and opt-in bounded retention are implemented, with proposal reference protection. Migration 018 adds durable tombstones for legacy content-addressed objects without inventory rows; bounded reconciliation scans only old, valid immutable objects, preserves referenced content, retries interrupted deletion, and records audited state transitions. Unit tests and fresh PostgreSQL ordinary/race integration pass locally. Staging validation of shared artifact storage, restart recovery and retention timing remains open.
2. **P1.2 — Repository and worktree integration (partially implemented).** Added `read_project_file` for one exact owner-granted path in an explicitly configured project root. The worker uses `os.Root`, rejects symlink components and non-regular files, caps each read at 1 MiB, rejects non-UTF-8 content and common credential patterns, and serializes reads with owner-approved project merges. Added a constrained Git worktree manager that validates the repository, creates detached per-task trees under a separate private root, reports bounded tracked/untracked diffs, and removes only manager-owned trees. Project content remains outside the sandbox container. Still required: worker edit handoff into task worktrees, durable task/worktree persistence, owner-reviewed diff/result APIs, and any explicit branch mutation workflow. No arbitrary Git command is exposed to an agent.

#### P2 — Orchestration and subagent completeness (feature implementation complete locally; validation remains)

3. **P2.1 — Independent result verifier (implemented locally; model quality pending).** A distinct tool-free runtime/session app receives task objective, criteria and untrusted worker output. It returns a bounded structured report with exact quoted evidence and uncertainty. The owner view presents criterion findings and evidence. The owner can queue up to three durable verifier-only retries; an outbox event reuses saved worker output, runs no worker tools, uses a distinct durable verifier session, and writes an audited output revision without changing owner authority. Each verifier invocation is limited to two attempts; stale-running retry recovery is bounded. Unit tests and fresh PostgreSQL ordinary/race integration cover retry authorization, caps, duplicate delivery, saved-output reuse, state transitions and audit persistence. Remaining validation: live Gemini behavior and calibration against a representative labeled set.
   - Research: Google recommends structured-output schemas and explicitly says application code must still validate semantic correctness: https://ai.google.dev/gemini-api/docs/structured-output
   - Research: OWASP guidance flags overreliance on model outputs and recommends independent validation and human oversight for consequential actions: https://genai.owasp.org/llmrisk2023-24/llm09-overreliance/ and https://genai.owasp.org/llmrisk/llm062025-excessive-agency/
4. **P2.2 — Per-agent model/runtime isolation (implemented locally; live validation pending).** Owner-editable, versioned profiles persist model, instructions and bounded call budget; a deployment allowlist controls eligible models, runtimes and durable sessions are isolated per profile, and signed delegation binds the profile version/model/budget. Worker logs expose cached-profile count, runtime creations and cache hits without logging owner instructions. Unit and fresh PostgreSQL ordinary/race integration cover profile edits, stale versions, model allowlisting and delegation enforcement. Remaining validation: live multi-model Gemini behavior. Provider usage reconciliation is tracked under P6.4.

#### P3 — Complete owner dashboard (9 remaining)

6. **P3.1 — Agent management UI.** Complete create, inspect, edit, activate/deactivate and lifecycle management, including per-agent profile, model, tool/memory scope and status.
7. **P3.2 — Task lifecycle UI.** Complete task creation, dispatch, dependencies, parent/child tree, live status, logs/results, retries, cancellation and failure inspection.
8. **P3.3 — Approval lifecycle UX.** Build end-to-end request/review/approve/deny/expire/revoke flows with exact scope, expiry, requester, audit trail and clear pending/consumed states.
9. **P3.4 — Permission and tool-policy editor.** Provide safe owner controls for tool grants, exact resource scopes, per-agent/task policies, kill switches and revocations; show effective policy and audit history.
10. **P3.5 — Memory management UI.** Browse records by scope/agent, inspect provenance, review proposals, validate/edit/delete records and manage retention/deletion status.
11. **P3.6 — Skills management UI.** Discover skills, inspect metadata/dependencies/provenance, review scan results, pin versions, install/enable/disable and view usage.
12. **P3.7 — Credentials and API-key UI.** Add owner-only secret create/rotate/revoke/test/status workflows without ever returning secret material after initial write; integrate with the eventual persistent vault/KMS layer.
13. **P3.8 — Web-research workspace.** Provide research sessions, query history, source/evidence inspection, citations, claim verification, comparisons and exportable reports.
14. **P3.9 — Real-time control-plane updates.** Stream or poll task, agent, approval, audit, health and quota changes with reconnect/backoff, authorization and bounded server/resource use.

#### P4 — Web intelligence quality and security (7 remaining)

15. **P4.1 — Real Agent Reach search/content adapter.** Implement actual search and content retrieval, source normalization, timeouts, size limits, provenance and failure handling; current integration is health/doctor-oriented.
16. **P4.2 — Isolated Agent Browser.** Provide a real browser execution adapter in an isolated runtime with strict egress controls, ephemeral profiles, download handling and auditable operations; current browser integration reports health but cannot open isolated sessions.
17. **P4.3 — Specialist research tools.** Add `search_news`, `search_docs`, `search_rss`, `verify_claim` and `deep_research` with typed inputs/outputs, evidence references, authorization, bounded budgets and tests. Current agent-facing set is essentially `search_web` and `open_url`.
18. **P4.4 — Quality-aware source routing.** Add provider selection/fallback, deduplication, relevance/quality ranking, freshness handling and contradiction comparison, while preserving source provenance and avoiding unsupported confidence claims.
19. **P4.5 — 50-query benchmark.** Create a reproducible representative 50-query benchmark measuring retrieval quality/recall, source validity, latency, provider failures and cost/quota consumption; store baselines and regression thresholds.
20. **P4.6 — Network-boundary SSRF protections (partially implemented).** The default Web Intelligence HTTP transport now disables environment proxies and redirects, requires HTTPS/443, resolves and rejects mixed/private/special-purpose DNS answers, and dials the validated IP directly so a second resolution cannot rebind the connection. The URL classifier includes IANA IPv4/IPv6 special ranges. Unit tests cover pinned dial targets, mixed/private answers, reserved IPv6, disallowed port, cancellation and redirect suppression. Still required: verify egress rules in the actual deployment network namespace, test DNS rebinding and redirect behavior through real provider/browser paths, and enforce download limits at every network boundary. Injected custom `http.RoundTripper` values are trusted code and bypass the default transport policy.
21. **P4.7 — Live provider/free-tier validation.** Verify current provider availability, API behavior, free-tier limits, rate limits, terms and failure modes with real credentials or documented test fixtures; record date and evidence for each provider.

#### P5 — Skills and memory lifecycle (9 remaining)

22. **P5.1 — Skill discovery and metadata.** Add discovery/catalog ingestion, source identity, manifest/schema validation, dependencies, compatibility and install/update status.
23. **P5.2 — Robust skill security scanning.** Replace or augment the current simple pattern scanner with proper SAST, dependency/advisory and secret scanning; test malicious and obfuscated skill packages.
24. **P5.3 — Immutable skill pinning and provenance.** Pin exact versions/content hashes, capture source and author provenance, verify integrity/signatures where available and prevent silent upstream mutation.
25. **P5.4 — ADK SkillToolset integration.** Load approved, pinned skills into the ADK agent runtime with clear tool boundaries, scoped instructions and deterministic enable/disable behavior.
26. **P5.5 — Isolated skill sandbox evaluation.** Run skill install/build/test/evaluation in a disposable restricted sandbox; enforce resource/network limits and prevent evaluation from accessing owner secrets or production state.
27. **P5.6 — Shared-memory proposal workflow.** Add agent-proposed shared memory with evidence/provenance, owner review/accept/reject and atomic audit; keep private/task scopes separate and default-deny cross-agent access.
28. **P5.7 — PostgreSQL full-text memory retrieval.** Replace the current broad in-memory/substring scan behavior with indexed PostgreSQL full-text retrieval, scoped ranking and query benchmarks; define freshness and relevance rules.
29. **P5.8 — Memory versioning and conflict handling.** Add versions, optimistic concurrency/CAS, edit history and conflict review so concurrent agents cannot silently overwrite validated memories.
30. **P5.9 — Memory deletion and adversarial testing.** Prove deletion of primary and derived data, enforce retention, and test poisoning, prompt injection, cross-agent leakage, secret disclosure and retrieval isolation.

#### P6 — Credentials, quotas and provider reliability (5 remaining)

31. **P6.1 — Persistent encrypted vault.** Replace the in-memory-only vault with durable encrypted secret storage, safe restart/recovery behavior and strict tenant/owner scoping.
32. **P6.2 — KMS/Secret Manager envelope encryption.** Integrate a managed key service for envelope encryption, key versioning and rotation; fail closed when the managed key service is unavailable or unauthorized.
33. **P6.3 — Owner key-management lifecycle.** Add owner workflows and APIs for provisioning, rotating, revoking, testing and auditing keys, with clear recovery/incident procedures and no secret readback.
34. **P6.4 — Actual usage reconciliation.** Reconcile estimated quota reservations against authoritative provider token/usage/billing records; handle delayed, missing and corrected usage events and prevent double counting.
35. **P6.5 — Priority scheduling and 429 recovery.** Implement/validate priority-aware scheduling, resumable quota pauses, backpressure and provider failover; exercise real or faithful 429/rate-limit responses, retry-after handling and no-budget-exhaustion regressions.

#### P7 — Staging, operations and production assurance (7 remaining)

36. **P7.1 — Real staging deployment.** Deploy to a designated staging environment and validate real OIDC/MFA, TLS, provider credentials, migrations, dashboard access, sandbox policy and operational configuration. Do not call local containers staging.
37. **P7.2 — Remote CI execution.** Configure an owner-approved Git remote and run the actual CI workflow remotely, including required secrets/services and tagged integration gates; document branch protection and artifact retention.
38. **P7.3 — Database/cache HA and recovery.** Define and test PostgreSQL/Redis high availability, failover, backups, point-in-time recovery, restore drills, migration rollback/forward strategy and data-loss objectives.
39. **P7.4 — Observability and alerting.** Add OpenTelemetry-compatible traces, structured logs, metrics and dashboards for task lifecycle, agents, approvals, queue lag, provider usage, sandbox health, security denials and quota; configure actionable alerts.
40. **P7.5 — Independent security assessment.** Run SAST, dependency and container-image scanning, SBOM/license checks and independent penetration/security review. Specifically test prompt injection, memory poisoning, SSRF, sandbox escape boundaries, inter-agent privilege escalation and secret leakage.
41. **P7.6 — Signed release/deployment pipeline.** Produce reproducible/versioned builds, signed artifacts/images, provenance/attestation, controlled promotion and rollback with owner approval.
42. **P7.7 — Live isolation and interruption assurance.** Validate daemon restart/crash behavior, in-flight model-call and sandbox cancellation, global/per-agent revocation during active work, cgroup enforcement, egress denial and artifact durability/retrieval through a real staging-like lifecycle. The existing local tests cover core container isolation and cancellation cleanup but do not prove every operational interruption/restart scenario.

### Recommended Codex execution order

1. **Protect and establish the current baseline first.** Read this file, `plan.md`, `git status`, `git diff`, all migrations `010`–`013`, and the touched tests. Preserve all uncommitted work. Run the current unit and tagged integration tests before modifying behavior; record any environmental skips/failures precisely.
2. **Close P2 external validation before adding more orchestration scope.** Run live Gemini verifier and per-agent profile validation when credentials are available, and evaluate the verifier against a representative labeled corpus. The owner report, retry workflow, runtime profile isolation, and P2.3 schemas/category authorization are implemented and locally tested. Keep owner approval as the final authority.
3. **Close P1.** Add safe owner artifact retrieval, then repository/worktree integration. Keep host execution disabled and route every sensitive operation through the existing execution gateway and audit controls.
4. **Build the owner console (P3) against stable APIs.** Complete APIs first where needed, then UI workflows and live updates; do not create decorative UI with inert controls.
5. **Finish web intelligence, skills/memory and credentials/quota (P4–P6).** Build security controls and measurable benchmarks alongside each adapter/lifecycle, not as a final afterthought.
6. **Only then claim production readiness (P7).** A local pass is not staging validation. Obtain explicit owner authorization before configuring remote/public infrastructure or deploying.

### Required verification and handoff discipline

- At minimum, rerun formatting/static checks (`gofmt`, `go vet`, `go build`, `go mod tidy -diff`, `node --check internal/dashboard/app.js`, `git diff --check`) and the complete ordinary unit suite after each coherent tranche.
- For database, Redis, worker, messaging, claims, merge and sandbox changes, run the tagged integration suite against **fresh disposable** PostgreSQL/Redis/rootless-Docker test resources. Do not silently skip tagged cases.
- Rerun `go test -race -count=1 -p 1 ./...` and `go test -race -count=1 -p 1 -tags=integration ./...` after any subsequent source or migration changes. Both full race suites passed on the current post-migration-`013` tree on 2026-11-10 UTC / 2026-11-11 Pakistan local; see the corrected verification section.
- Add regression tests first for authorization boundaries, invalid state transitions, transaction rollback, retries/recovery, cancellation, concurrency and cross-agent isolation.
- Update this file after each tranche: check off only work that is implemented **and** tested, record exact commands/results, list migrations, identify unverified environment-dependent claims, and keep the 42-item count synchronized.
- Keep commits local unless instructed otherwise. Do not push, publish, configure a remote, deploy, or expose credentials without explicit owner authorization.

## Continuation update — 2026-11-10 UTC

This continuation preserves the pre-existing uncommitted worktree. It adds migrations `014-typed-agent-messages.sql` and `015-adk-durable-sessions.sql`, independent verification, per-agent runtime profiles, owner artifact retrieval, and task-result review presentation; it does not claim production readiness.

### Changes in this continuation

- Added signed agent-message kinds `coordination`, `result`, `blocker`, and `review_request`. Kind is included in the Ed25519 signing payload and PostgreSQL record. Unknown kinds are rejected. Empty kind from older caller code normalizes to `coordination`. Added migration `014`, updated schema readiness to require it, and extended the pre-010 upgrade test to apply it.
- Added a separate tool-free ADK verifier app/session configured by `KAVACHFLOW_VERIFIER_MODEL` (defaults to the worker model). The verifier receives the task objective, acceptance criteria, and worker response encoded as an explicitly untrusted JSON field. Gemini is asked for schema-constrained JSON; local validation independently enforces bounded fields, exact acceptance-criterion coverage, status consistency, and evidence quotes that must occur verbatim in worker output.
- Persisted the advisory verifier report alongside the worker output in the same audited task-output write. `pass`, `fail`, and `needs_owner` never transition the task; owner accept/reject remains the only decision that changes it. Invalid verifier output or a verifier error persists as `needs_owner` while preserving the worker output.
- Added owner-configured worker model, additional instructions and bounded per-agent model-call budgets. A deployment allowlist controls profile model selection; distinct ADK app/session runtimes are cached by profile; signed delegation carries the selected profile and bounded budget. Fresh PostgreSQL ordinary/race tests cover profile JSON persistence and delegation policy enforcement. Live multi-model validation and owner profile edit/version UI remain open.
- Restricted result, blocker and review-request message kinds to child-to-ancestor delivery in both in-memory and PostgreSQL repositories; coordination messages remain available to active members of the task tree. Result payloads require a summary and optional bounded artifact/blocker/context arrays; blocker payloads require a reason; review requests require a summary and at least one bounded question. Decoding rejects unknown, duplicate, wrong-case and trailing fields. These shapes establish structure only; content remains untrusted.
- Artifact retrieval: added owner-authenticated proposal-linked artifact download, hash verification, private/no-store attachment headers and dashboard download controls. Authorization and hash/header regression tests pass. (The later continuation below adds a standalone proposal inventory and text preview.) Retention/deletion controls and worktree integration remain open.
- Added verified immutable artifact retrieval through an owner-authenticated endpoint keyed by a merge-proposal record, plus task-page download controls. The API checks owner authentication and proposal existence, verifies the content-addressed file hash before serving, uses an attachment response with `nosniff`, and disables caching. Regression coverage checks anonymous denial, successful exact bytes, safe headers and unknown proposal denial. This advances P1 artifact access but does not yet provide preview, retention/deletion, or a full artifact inventory.
- Added owner-only `GET /api/tasks/{id}/children` to expose task-private child output; the task view now presents worker output and advisory verifier JSON, plus audited accept/reject controls for awaiting-verification results. API tests cover anonymous denial, correct report contents and unknown task IDs. The verifier remains advisory and the owner remains the only state-changing authority.
- Production review found the ADK runtime called GORM `AutoMigrate` using the restricted PostgreSQL runtime login. Removed runtime schema mutation, added migration `015-adk-durable-sessions.sql` for the pinned ADK 2.7.1 session/event/app/user-state tables, granted runtime data access, and extended schema readiness to require all four tables and the migration marker. The PostgreSQL integration exercises actual ADK session create, event append and read using the runtime role without migration privileges. ADK upgrades now require reviewed schema migrations.
- Updated README and this tracker to distinguish local implementation, partial task-view report presentation, unverified live Gemini behavior, and the still-missing calibrated verifier/retry lifecycle.

### Research consulted

- Gemini structured outputs: https://ai.google.dev/gemini-api/docs/structured-output
- OWASP LLM09 Overreliance: https://genai.owasp.org/llmrisk2023-24/llm09-overreliance/
- OWASP LLM06 Excessive Agency: https://genai.owasp.org/llmrisk/llm062025-excessive-agency/
- Owner-only task-output access follows OWASP API1 object-level authorization guidance: https://api-security.owasp.org/editions/2023/en/0xa1-broken-object-level-authorization/.
- Typed payload validation uses Go's `encoding/json.Decoder.DisallowUnknownFields` and explicit duplicate/exact-case checks: https://pkg.go.dev/encoding/json. OWASP advises treating model output as untrusted and enforcing agent authority outside the model: https://genai.owasp.org/llmrisk/llm062025-excessive-agency/.
- ADK Go 2.7.1 documents that the database session service does not create/alter tables and that `AutoMigrate` changes schema; managed-schema deployments must provision release schema changes before deployment: https://github.com/google/adk-go/blob/v2.7.1/session/database/service.go. KavachFlow now uses a versioned migration and keeps runtime credentials out of schema changes.

Gemini's structured JSON mode improves response shape but does not establish semantic truth; the application validator and owner review remain necessary. The verifier output itself is advisory and can still be wrong.

### Verification in this continuation

- Targeted `go test -count=1 ./internal/worker ./internal/agentruntime ./cmd/agent-worker`: **PASS** after adding the verifier and schema-constrained generation config.
- Fresh disposable PostgreSQL 16.15 integration and race integration passed on port 56819 using separate databases. Coverage includes schema readiness, migrations through 015, legacy snapshot upgrade through 015, message payload/routing checks, profile persistence and delegation enforcement, and ADK runtime-role session creation, event append and read. The disposable server is stopped and its two databases were dropped; the owner-managed temporary data/log directory remains at `/tmp/kavachflow-payload-pg.C68mGB`.
- Final combined-tree verification after task-result UI and migration 015: `go test -count=1 -p 1 ./...`, `go test -race -count=1 -p 1 ./...`, `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, `node --check internal/dashboard/app.js`, repository Go formatting check, and `git diff --check`: **PASS**. A real browser session was not run because `agent-browser`, Chromium and Playwright are not installed in this environment.
- No full Redis/rootless-Docker tagged suite was run in this continuation. Do not treat earlier post-013 full integration results as validation of migration 015 or these latest changes.
- All test databases were dropped and every temporary PostgreSQL/Redis process created in this continuation was stopped. Temporary data/log directories `/tmp/kavachflow-p2-message-Zdgpux`, `/tmp/kavachflow-p2-profile-Kr1hpD`, and `/tmp/kavachflow-p2-msg-route-NzuAIU` remain without live services because the environment rejected recursive deletion. No unrelated service or directory was modified.
- No live Gemini request, staging deployment, remote CI, OIDC/MFA, managed KMS, or production validation is claimed.
- Artifact endpoint review followed OWASP API1 object-level authorization guidance: proposal IDs are resolved server-side, the endpoint is owner-only, and the raw SHA-256 content address is not accepted as authorization. Source: https://api-security.owasp.org/editions/2023/en/0xa1-broken-object-level-authorization/.

## Continuation update — 2026-11-11 UTC

Continued the open P2.2 per-agent profile lifecycle without changing the broader 42-workstream backlog. Profile edits now have an owner-only API and dashboard workflow, optimistic version checks, audit logging, and protection against queued or running tasks using a changed profile.

### Profile lifecycle changes

- Added `PUT /api/agents/{id}/profile`, protected by the existing owner authentication middleware. The handler validates deployment-allowed model names, a 1–20 model-call budget, instruction size, and the expected profile version.
- Profile edits are allowed only for paused worker agents. Updates increment `profile_version`; stale writes return conflict. The audit record logs the selected model and budget but never copies profile instructions.
- The in-memory store rejects edits while nonterminal tasks are assigned to the worker, and validates worker activation while holding the same store lock used for profile edits. PostgreSQL performs the edit, pending-task check and audit write in one transaction while holding an exclusive agent-row lock. Task creation takes a shared lock on an assigned agent row and checks the worker is active, serializing assignment against profile edits. This follows PostgreSQL's documented row-lock conflict behavior: https://www.postgresql.org/docs/17/explicit-locking.html.
- Signed delegation manifests carry `profile_version`. The worker rejects a manifest when the loaded profile version differs; repositories also enforce the version during delegated task creation. Older manifests with an omitted version normalize to version 1 for compatibility.
- The Agents dashboard now displays profile version/model-call budget, provides activation/pause controls, and edits model, instructions and budget through the version-checked API. Model names outside the deployment allowlist are rejected.
- Added API and store regression coverage for owner profile updates, stale versions, paused-only edits, pending assigned work, model allowlisting, instruction redaction in audit, and PostgreSQL persistence/delegation checks.

### Verification for this continuation

- Focused ordinary tests: `go test -count=1 ./internal/platform ./internal/api ./internal/worker ./internal/agenttools ./internal/orchestration` — **PASS**.
- Full ordinary suite and race suite: `go test -count=1 -p 1 ./...` and `go test -race -count=1 -p 1 ./...` — **PASS**.
- `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, `node --check internal/dashboard/app.js`, and `git diff --check` — **PASS**.
- PostgreSQL integration on fresh databases: `go test -count=1 -p 1 -tags=integration ./internal/platform -run TestPostgresMigrationsRLSAndAtomicCompletion` and its `-race` equivalent — **PASS**. Coverage included profile version JSON round-trip, owner-audited profile update under the restricted runtime role, a queued-task update conflict, and delegation bound to the updated profile version.
- One initial fresh-database integration attempt failed because the added profile-version check treated a legacy omitted version as zero. The compatibility normalization was added to both repositories; ordinary and race PostgreSQL integration then passed on separate fresh databases.
- JavaScript syntax was checked, but browser interaction was not exercised because this environment has no installed Agent Browser, Chromium or Playwright.
- The temporary PostgreSQL cluster at `/tmp/kavachflow-profile-pg.BsWWYh` was stopped after verification. The three disposable databases were dropped; the test data directory remains because the environment rejected its deletion command. The unrelated PostgreSQL service on port 5432 was left untouched.

### Remaining P2.2 and readiness limits

Per-agent profile editing/versioning is implemented and locally verified. Live validation of every allowed model against Gemini and reconciliation of provider-reported usage remain open. The overall project is not production-ready; the P1 and P3–P7 workstreams below remain open, and no staging or production deployment is claimed.

## Continuation update — 2026-11-11 UTC: typed artifact and review references

Continued P2.3 with stronger schemas for typed agent reports and persisted evidence references.

- Result messages now encode artifacts as `{proposal_id, content_sha256}` objects. Schema validation requires a generated-format 24-character lowercase hexadecimal proposal ID, a 64-character lowercase SHA-256 digest, and unique proposal references. The repository then verifies the proposal ID, digest and common root task against persisted merge-proposal state before storing the signed message.
- Review requests now require a summary, specific questions and unique one-based acceptance-criterion indexes. Indexes are bounded by the task's stored acceptance criteria in both the in-memory repository and PostgreSQL transaction; out-of-range references are rejected.
- The agent tool description explains these wire contracts. Strict field-name validation now applies within nested artifact objects, preventing Go JSON's case-insensitive field matching from accepting alternate spellings.
- Unit tests cover valid and malformed artifact references, duplicate references, invalid criterion indexes, unresolved proposal digests, valid proposal resolution, and criterion bounds. Fresh PostgreSQL integration exercises both accepted and rejected artifact/review references under the restricted runtime role.
- Research basis: PostgreSQL row-level/task state remains authoritative, and these checks stay in the repository rather than relying on agent-generated claims. PostgreSQL row-lock behavior documentation: https://www.postgresql.org/docs/17/explicit-locking.html. JSON decoding behavior and strict decoder controls: https://pkg.go.dev/encoding/json.
- Focused ordinary tests passed: `go test -count=1 ./internal/platform ./internal/agenttools ./internal/orchestration ./internal/worker`. PostgreSQL integration and race integration both passed on separate fresh databases through `TestPostgresMigrationsRLSAndAtomicCompletion`, which includes the delegation-bound collaboration tests.
- Full repository verification after these changes: `go test -count=1 -p 1 ./...`, `go test -race -count=1 -p 1 ./...`, `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, `node --check internal/dashboard/app.js`, and `git diff --check` — **PASS**.
- PostgreSQL ordinary and race integration both passed on fresh databases after the contract changes. The cluster on loopback port 57041 was stopped and databases `kavachflow_contract_test` and `kavachflow_contract_race_test` were dropped. Its temporary data directory `/tmp/kavachflow-contract-pg.yR1Y6r` remains because recursive deletion was rejected by the environment. The existing PostgreSQL service on port 5432 was not touched.
- No live Gemini, staging, production, remote CI or browser-session validation is claimed.

## Continuation update — 2026-11-11 UTC: owner artifact text preview

Advanced P1.1 with an owner-only preview path for immutable merge-proposal artifacts. Existing artifact listing remains scoped to proposals attached to owner-visible tasks; a global inventory, retention and deletion workflow remains open.

- Added `GET /api/merge-proposals/{id}/preview`. The API resolves the proposal server-side, reads its content-addressed artifact through the hash-verifying project merger, and returns only valid UTF-8 text no larger than 256 KiB. Invalid UTF-8, binary control data and oversized objects fail with `415` or `413`; the response is private/no-store JSON with `nosniff`.
- Added a task-dashboard Preview text action next to Download. It displays verified text using a `<pre>` node and `textContent`, so artifact markup remains inert. Binary and oversized files remain available through the authenticated download endpoint.
- API regression coverage checks anonymous denial, metadata/hash/content agreement, response headers and the 256 KiB limit. The fixture includes markup-like content. Dashboard asset tests assert the API route and text-only DOM sink.
- Research basis: OWASP recommends context-appropriate output encoding and treating untrusted content as text; the preview uses DOM `textContent` instead of an HTML parser. https://cheatsheetseries.owasp.org/cheatsheets/Cross_Site_Scripting_Prevention_Cheat_Sheet. UTF-8 validation uses the Go standard library contract: https://pkg.go.dev/unicode/utf8.
- Full ordinary and race suites, `go vet`, `go build`, `go mod tidy -diff`, dashboard JS syntax and `git diff --check` all passed after this change. The API test exercises preview behavior; no real browser session was run because Chromium/Playwright/Agent Browser are unavailable.
- P1.1 remains partial: the inventory covers merge-proposal records, not every raw sandbox object; retention/deletion controls and worktree/repository integration remain open. The project is not production-ready.

## Continuation update — 2026-11-11 UTC: orchestration evidence references

- Result payloads now accept up to 20 evidence references in `{evidence_id, content_hash}` form. Strict JSON key/case/duplicate checks, hexadecimal lengths and duplicate-reference rejection apply. Both the in-memory and PostgreSQL repositories verify each reference against the persisted evidence source and exact content hash before appending the signed message.
- The send-message tool description now states the payload contract and exact-recipient owner permission requirement. Existing gateway authorization checks the agent's explicit `send_agent_message` / `send` permission for `agent:<recipient>`; repositories independently enforce that the recipient belongs to the active task tree and that typed reports go to an ancestor.
- Added tests for valid and malformed evidence references, hash mismatch denial, exact-recipient permission denial, and PostgreSQL ordinary/race persistence. No schema migration was needed because the typed payload is stored in the existing signed content field.
- Verification: `go test -count=1 ./internal/platform ./internal/agenttools ./internal/orchestration` passed. Fresh disposable PostgreSQL ordinary and race integration both passed with `KAVACHFLOW_REQUIRE_INTEGRATION=1`, `-count=1 -p 1 -tags=integration ./internal/platform`; separate databases were used. The suite initially exposed that the new fixture had a zero retrieval timestamp and was pruned by the retention integration case; setting the fixture timestamp fixed the test isolation issue.
- P2.3 is **complete locally**. P2.1 and P2.2 are now implemented and locally tested, including durable verifier-only retries and profile-runtime metrics. Their external validation remains open: live Gemini behavior, a calibrated representative verifier evaluation set, and live multi-model profile behavior. No Gemini credential is present in this environment.

## Continuation update — 2026-11-11 UTC: raw sandbox artifact ownership and orchestration status

- Added durable raw sandbox artifact metadata bound to the running task and assigned agent. The worker registers metadata and its audit event transactionally before returning artifact references; invalid, duplicate, mismatched or unaudited registrations fail closed. PostgreSQL migration `016-sandbox-artifact-inventory.sql` adds bounded inventory records with forced RLS and restricted runtime privileges; schema readiness now requires migration 016.
- Added authenticated, cursor-paginated owner inventory and hash-verified, audited downloads for registered raw sandbox outputs. The Artifacts dashboard presents raw sandbox outputs separately from merge proposals. API tests cover anonymous denial, successful owner listing/download, response headers and audit failure. Dashboard asset tests assert inventory and download wiring.
- Verification: focused tests across platform/controlplane/agenttools/API/dashboard passed. Fresh disposable PostgreSQL 16 ordinary/race integration passed for migration 016, registration/audit rollback and owner-scoped metadata. A combined fresh PostgreSQL 16 + Redis 7 ordinary/race integration run also passed for `internal/platform`, `internal/auth`, `internal/controlplane` and `internal/queue`, exercising delegation/message/verifier persistence, Redis sessions, policy relay and queue recovery. The integration harness rejected two initial disposable database names before any mutation because they were missing or lacked the required `test` suffix; reruns used fresh `kavachflow_orchestration_test` databases and passed. Temporary containers were removed by shell cleanup traps. Docker sandbox integration was not rerun in this tranche.
- Corrected stale Priority 2 summary text: signed bounded delegation, typed signed messaging, per-agent runtime profiles and the independent tool-free verifier/retry lifecycle are implemented and locally tested. Remaining P2 work is external validation only: live Gemini profile behavior and verifier calibration against a representative labeled set, plus staging lifecycle validation. No Gemini credential or designated staging environment is available, so those checks are not claimed.
- P1.1 remains partial. At this snapshot, artifact retention/deletion, safe reconciliation of older content objects without inventory rows, and repository/worktree integration remained open. The next continuation records the deletion lifecycle implementation. The project is not production-ready.

## Continuation update — 2026-11-11 UTC: audited artifact deletion and opt-in retention

- Research basis: PostgreSQL row locks serialize state transitions; `SKIP LOCKED` is appropriate for bounded concurrent cleanup consumers but is not a general-purpose consistent read. The implementation uses bounded age queries and a durable per-record tombstone, with PostgreSQL advisory transaction locks keyed by content address to serialize proposal creation against deletion. Go `os.Root` confines removal to the configured artifact tree. Sources: PostgreSQL locking https://www.postgresql.org/docs/17/explicit-locking.html and `SELECT` https://www.postgresql.org/docs/current/sql-select.html; Go rooted filesystem API https://pkg.go.dev/os#Root.
- Added migration `017-sandbox-artifact-deletion.sql`: lifecycle status `active/deleting/deleted`, bounded cleanup index, and runtime `UPDATE(status)` only. Schema readiness now requires 017. PostgreSQL tests verify runtime cannot update artifact names or directly delete rows.
- Owner deletion now runs as a recoverable two-phase operation: transactionally audit and tombstone; verify the content hash and remove the object through `os.Root`; then transactionally mark deleted and audit. Failures leave a hidden, retryable tombstone visible in owner inventory. Repeated deletion reconciles a missing object. Proposal creation and deletion share a per-object advisory lock; deletion refuses any proposal reference, and proposal creation rejects a non-active inventory object. Shared raw records protect their common content until the last record is deleted.
- Added owner-only `DELETE /api/sandbox-artifacts/{id}` and dashboard Delete/Retry deletion controls. The endpoint refuses proposal-referenced content and requires audit writes; anonymous access is denied. Download is unavailable while an object is deleting.
- Closed the worker-export/deletion race found in final review. Worker export publication and the subsequent hash verification plus metadata registration use the same cross-process `flock` under `.kavachflow-locks/artifact-store.lock` as API reads/deletion. A file removed in the export-to-registration gap is detected and rejected before a task-visible artifact reference is returned. Lock acquisition is context-bounded, the lock directory/file must be private, and worker/API processes must share a filesystem with working `flock` semantics. The locked shared-root volume requirement still needs staging validation.
- Added bounded retention via `KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_MAX_AGE`, optional interval and batch. It is disabled unless an explicit age is configured; production with configured artifact storage must set an age. Cleanup skips proposal-referenced content and uses the same tombstone flow. Batch size is 1–5000, maximum age ten years, interval at most thirty days; deletion never applies to unregistered filesystem objects.
- Unit tests cover proposal reference protection, cursor inventory of retryable tombstones, idempotent deletion, bounded retention, tamper detection, cross-service lock coordination and configuration validation. API tests cover anonymous denial, proposal-reference conflict and successful object removal. Fresh PostgreSQL 16 ordinary/race integration passed migration upgrade through 017 and injected audit-failure rollback for both tombstone start and completion. Full integration did not rerun Redis or Docker in this tranche.
- Final gates after adding the cross-process lock: `go test -count=1 -p 1 ./...` and `go test -race -count=1 -p 1 ./...` passed all 18 packages; `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, dashboard JS syntax, repository-wide gofmt and `git diff --check` passed. Importing `x/sys/unix` required moving `golang.org/x/sys` to a direct module dependency; `go mod tidy` applied that correction.
- Remaining P1.1 work: safe bounded reconciliation of older unregistered objects and repository/worktree integration. No staging or production validation is claimed.

## Continuation update — 2026-11-11 UTC: durable verifier retry and runtime profile observability

- Added owner-only `POST /api/tasks/{id}/verification/retry`. It queues a durable `task.verify` outbox event, permits at most three owner retries, rejects tasks without a saved worker output, and records audit events. The queue/claim/complete/abort lifecycle is transactional in PostgreSQL and mirrored in the in-memory repository; stale verifier-running work can be recovered after three minutes.
- The verifier retry reuses the latest persisted worker output, strips the prior verifier report, invokes a distinct tool-free verifier session, and persists an audited output revision. It does not rerun worker tools or alter owner accept/reject authority. Each model invocation is bounded to two attempts, with a fresh verifier session per attempt. The dashboard exposes the action only while awaiting verification.
- Added runtime pool metrics for successful profile runtime creations, cache hits, cached profiles and sorted allowed models. Worker startup logs these counts without logging owner instructions.
- Regression tests cover owner authorization, three-retry cap, outbox persistence, duplicate claims, stale recovery, abort recovery, no worker-runtime invocation, saved-output reuse, output versioning, owner API behavior and dashboard controls.
- Focused packages, full ordinary suite, full race suite, `go vet`, `go build`, `go mod tidy -diff`, dashboard JavaScript syntax, formatting and `git diff --check` passed. Fresh disposable PostgreSQL ordinary and race integration results are recorded after completion below.
- Remaining P2 acceptance work is model-facing: validate allowed worker profiles against live Gemini and calibrate verifier quality against a representative labeled corpus. No credential was available, so those checks are not claimed. The wider project still has 41 grouped P1/P3–P7 workstreams; this does not imply production readiness.

### Final verification for this continuation

- `go test -count=1 -p 1 ./...` — **PASS**, 18 packages.
- `go test -race -count=1 -p 1 ./...` — **PASS**, 18 packages.
- `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, `node --check internal/dashboard/app.js`, changed-Go-file `gofmt` check, and `git diff --check` — **PASS**.
- Fresh disposable PostgreSQL 16: `KAVACHFLOW_REQUIRE_INTEGRATION=1 KAVACHFLOW_TEST_DATABASE_URL=... go test -count=1 -p 1 -tags=integration ./internal/platform` and the corresponding `-race` invocation — **PASS**. Separate empty databases were used for ordinary and race runs. The added verifier-retry integration exercises owner-only queueing, `task.verify` outbox persistence, duplicate claim denial, versioned saved-output update, return to `awaiting_verification`, and non-owner denial. The disposable container was removed by the run cleanup trap.
- The PostgreSQL platform suite ran in this tranche. Redis/outbox relay and Docker sandbox suites were not rerun in the final tranche; their previously recorded integration results remain separate evidence.
- No live Gemini credential was available. Live inference, multi-model behavior, and labeled-set verifier calibration remain unverified. No production/staging readiness is claimed.

## Continuation update — 2026-11-11 UTC: SSRF-resistant provider egress

- Research basis: OWASP's SSRF guidance explicitly says validating DNS answers before a later request does not prevent DNS rebinding; the connection must be bound to a validated address. Go documents `Transport.DialContext` as the transport's connection hook. The current IANA special-purpose registries identify non-global IPv4/IPv6 blocks, including translation and documentation ranges.
- The default provider HTTP transport now disables ambient proxies, limits service requests to HTTPS on port 443, disables redirect following, applies a 30-second default timeout and 10/15-second TLS/header timeouts, resolves each provider hostname during dialing, rejects the whole answer set if any address is non-public, and connects to the already-validated IP while preserving the original hostname for TLS verification.
- The shared public-address classifier now requires IPv6 destinations to be within global-unicast 2000::/3 and blocks IANA special/translation/documentation ranges including 64:ff9b::/96, 64:ff9b:1::/48 and 3fff::/20. Existing private, loopback, link-local, multicast and reserved IPv4 blocks remain denied.
- Research: OWASP SSRF Prevention Cheat Sheet, https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html; Go `http.Transport.DialContext`, https://pkg.go.dev/net/http#Transport; Go resolver documentation, https://pkg.go.dev/net#Resolver.LookupIPAddr; IANA IPv4 Special-Purpose registry, https://www.iana.org/assignments/iana-ipv4-special-registry; IANA IPv6 Special-Purpose registry, https://www.iana.org/assignments/iana-ipv6-special-registry.
- Limitation: an explicitly injected custom RoundTripper is a trusted code-level override and does not receive the default transport protections. No externally configurable HTTP transport is exposed by the service. This code guard does not replace deployment-level firewall/egress policy, nor does it control how an upstream hosted reader resolves a URL it is asked to fetch. Those provider and deployment boundaries remain open verification work.
- Verification: `go test -count=1 ./internal/webintel ./internal/agenttools`, `go test -count=1 -p 1 ./...` (18 packages), and `go test -race -count=1 -p 1 ./...` (18 packages) — **PASS**. `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, `node --check internal/dashboard/app.js`, and `git diff --check` — **PASS**. Pinned `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` — **PASS**, “No vulnerabilities found.”
- Database/Redis/Docker integration suites were not rerun for this HTTP transport-only change. No external provider live request or deployment network-namespace/egress test was performed.
- CodeRabbit review could not run: CLI 0.9.3 is installed but not authenticated; `coderabbit auth login --agent` returned `environment_unsupported` because browser login is unavailable. It requires an Agentic API key or user-controlled browser login. No CodeRabbit review result is claimed.

## Continuation update — 2026-11-11 UTC: orchestration regression review

- Reviewed the P2 orchestration acceptance coverage after the artifact lifecycle changes. Existing tests exercise signed delegation, invalid/expired manifest denial before task claim, parent waiting/resume after child owner verification, child failure propagation, recipient-scoped signed messaging, bounded worker concurrency/cancellation, verifier-only retry and per-agent runtime profile enforcement. These are locally verified behaviors; they do not establish live Gemini quality or staging reliability.
- Added a regression for content-address reuse: after an artifact inventory record is deleted, merge proposals for that digest are rejected; when the same immutable object is legitimately re-registered as active, a proposal is accepted. Corrected the test fixture to use an owner-activated worker, which is required for file claims.
- Fresh disposable PostgreSQL 16 integration and race integration passed the full `internal/platform` tagged suite after migration 017 and this proposal-eligibility change, each against a separate empty database. The disposable test container was removed by a cleanup trap.
- Final local gates: `go test -count=1 -p 1 ./...` and `go test -race -count=1 -p 1 ./...` passed all 18 packages; `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, dashboard JavaScript syntax, repository-wide gofmt and `git diff --check` passed.
- P2 implementation is locally complete. Remaining acceptance evidence requires owner-provisioned Gemini credentials for live model/profile checks and a staging topology for restart, cancellation and parent-resume checks. No credential or staging host is configured here. P1.2 Git worktree integration and the remaining P3–P7 workstreams remain open; KavachFlow is not production-ready.

## Continuation update — 2026-11-11 UTC: bounded owner-granted project reads

- Added `read_project_file`, exposed only when the worker's sandbox and project-root configuration are enabled. The active task lease and explicit tool capability are checked first; the permission engine then requires an owner grant for the normalized exact `project:<path>` and `read` operation. The authorization is audited before any file access.
- Reads use Go's rooted filesystem API, reject symlink path components and non-regular files, are capped at 1 MiB (256 KiB by default), and reject non-UTF-8 data. Common credential filenames and detectable credential assignments are refused. A shared artifact-volume flock serializes reads with owner-approved project file merges. Returned contents are marked untrusted in the tool description.
- Research basis: Go `os.Root` confines filesystem operations to a configured root and prevents traversal outside it: https://pkg.go.dev/os#Root. Owner permissions remain the authorization boundary; rooted filesystem confinement is defense in depth.
- Regression coverage verifies denial without an owner grant, denial of an adjacent ungranted file, exact-path access and authorization audit, credential-content and binary rejection, size bounds, traversal and symlink rejection. Focused sandbox, agenttools and worker tests pass.
- Credential screening is a conservative filename plus pattern heuristic. It reduces common accidental exposures but is not a general-purpose secret scanner and cannot prove arbitrary file content contains no secret; production must continue to grant only reviewed source paths.
- This is a read-only foundation for repository-aware agents. It does not yet provide Git repository identity, persistent task worktrees, diff capture, or owner-reviewed Git branch handoff. Deployment integration remains open.
- Final verification after the implementation: `go test -count=1 -p 1 ./...`, `go test -race -count=1 -p 1 ./...`, `go vet -p 1 ./...`, `go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`, dashboard JavaScript syntax, repository-wide gofmt, and `git diff --check` — all **PASS** (18 Go packages in each test run). No new DB schema was added; PostgreSQL integration was not repeated for this filesystem-read-only tool change. The most recent fresh PostgreSQL ordinary/race platform integration still covers the current migration set and passed in the prior continuation.

## Continuation update — 2026-11-11 UTC: owner-gated Git worktree tools

- Added a constrained `GitWorktreeManager` and worker tools `create_task_worktree` and `inspect_task_worktree_diff`. The manager validates the configured repository, resolves only a verified commit, creates detached task worktrees under a separate private root, captures bounded tracked and untracked diffs, and removes only the task's manager-owned path.
- The worker tools bind every operation to the active lease and require an explicit owner permission for `task:<task-id>`. No arbitrary Git command, branch creation, push, remote access or host shell is exposed. Git output is untrusted content and remains bounded by `KAVACHFLOW_GIT_MAX_DIFF_BYTES` (default 4 MiB, maximum 64 MiB).
- Configuration requires `KAVACHFLOW_PROJECT_ROOT` and `KAVACHFLOW_GIT_WORKTREE_ROOT` together; the repository must already be a valid Git checkout. Focused tests cover detached creation, tracked/untracked diff capture, unsafe IDs/revisions, size limits, owner denial and authorized tool use.
- Research basis: Git documents detached `worktree add`, managed `worktree remove`, and worktree administrative cleanup: https://git-scm.com/docs/git-worktree. Git documents bounded/stateless diff formats and `--no-index` comparison: https://git-scm.com/docs/git-diff.
- Full race/static gates remain required after this tool integration. The remaining P1.2 work is task/worktree persistence, worker editing through an isolated handoff, owner diff/result API integration, and staging validation.

## Continuation update — 2026-11-11 UTC: durable task/worktree ownership

- Added migration `019-task-worktrees.sql` and the matching canonical schema. Active task worktrees are tied to a running worker task, have a unique manager-owned path, and retain the repository root and verified 40-character base commit.
- Added in-memory and PostgreSQL repository methods for create, lookup and removal. Reactivation is allowed only with the original immutable ownership fields; duplicate active records and path conflicts are rejected. Creation/removal are transactionally audited.
- Updated Git worker tools to persist the record after filesystem creation and remove the filesystem tree if durable registration fails. Focused tests plus fresh disposable PostgreSQL 16 ordinary and race platform integration pass.
- Runtime grants are least privilege: `SELECT`, `INSERT`, and column-limited `UPDATE(status, updated_at)`. Worker editing through an isolated handoff, owner diff/result APIs, branch mutation and staging validation remain open.

## Continuation update — 2026-11-11 UTC: owner API Keys dashboard

- Added an owner-only API Keys tab with add, masked listing and delete controls, backed by `GET/POST/DELETE /api/keys`.
- Added encrypted in-process credential storage, audit events for add/delete, secret masking, and regression tests proving the plaintext is not returned or retained as the stored value.
- This is a development control-plane feature only: the vault is cleared when the API process restarts, and the separate worker still loads `GEMINI_API_KEY`/`GOOGLE_API_KEY` at startup. Persistent KMS/Secret Manager storage and runtime worker key reload remain Priority 6 work.

## Continuation update — 2026-11-11 UTC: legacy artifact reconciliation

- Added migration `018-orphan-artifact-reconciliation.sql` and the matching canonical schema. It creates an RLS-protected durable tombstone table for content-addressed objects that have no inventory record.
- Reconciliation scans only the configured `objects/<two-hex-shard>/<64-hex-digest>` layout, uses a bounded cursor and scan budget, requires an old regular immutable file, and holds the shared artifact-store lock. It refuses or preserves an object when an active/deleting inventory record or merge proposal references the digest.
- The two-phase lifecycle audits tombstone creation, filesystem removal and completion. Interrupted `deleting` rows are retried; a previously completed tombstone can be reopened when the object is present again; a newly discovered reference changes a pending tombstone to `preserved`. No unregistered file is deleted without a verified content address and size.
- Retention now runs registered-artifact pruning and bounded legacy reconciliation. Unit tests cover bounded scanning, unsafe cursors, actual old-file removal, preservation of registered references, pending recovery and shared-store behavior. Fresh disposable PostgreSQL 16 ordinary and race platform integration passed after migration 018, including pre-010 upgrade readiness, runtime-role checks, injected audit rollback, pending tombstones and completion/retry.
- Final gates after migration 018: full ordinary and race Go suites, `go vet`, `go build`, `go mod tidy -diff`, dashboard JavaScript syntax, repository-wide gofmt and `git diff --check` — **PASS**. P1.1 is locally implemented. Shared-volume durability, daemon restart timing and retention behavior still require staging validation; P1.2 Git worktree lifecycle remains open.

## Continuation update — 2026-11-11 UTC: single-owner parent orchestration, Agent Skills and model routing

- Kept the operating model single-owner. The parent runtime and every parent-delegated specialist are pinned to `gemini-3.5-flash-lite`; alternate model IDs in a worker profile or deployment allowlist cannot be used to delegate a sub-agent task. The parent and specialist runtimes use explicit MEDIUM thinking configuration. Each task-specific specialist has an isolated ADK runtime/session namespace and its runtime is released when its task reaches owner review or a terminal state.
- Added parent-only `discover_skills` and `install_skill` tools. Discovery searches authenticated GitHub code search for `SKILL.md`, resolves immutable commit SHAs, reads the exact pinned manifest, and returns a transparent score based on popularity, maintenance, repository quality, license, compatibility and skill metadata plus a bounded content preview. The parent is instructed to research official/maintainer documentation, inspect candidates and install only the smallest useful set.
- Installation is pinned to a public non-archived repository and exact commit. It verifies license metadata, sparse-checks out only the selected skill directory, rejects symlinks/special files/oversized trees, parses Agent Skills frontmatter, runs the existing pattern scanner, stores a framed SHA-256 content hash and writes the installed registry record with an audit event. Public `git clone` subprocesses run with isolated HOME/config and no inherited GitHub tokens or credential helpers. Skill scripts are not executed on the host. The dashboard describes the scanner as a heuristic, not a security certification.
- Worker runtimes reload the persistent installed-skill registry at provisioning time, verify the on-disk bytes against the DB hash, and expose only the selected skill IDs through ADK's skill toolset. Manually registered sources are always forced to `pending` / `manual-registration-only`; an API request cannot forge an installed or scan-passing status.
- `delegate_task` can auto-provision a task-specific worker when `agent_id` is omitted. It requires `gemini-3.5-flash-lite`, a selected installed/scan-passing skill, task-private memory and bounded acceptance criteria/budgets. It grants only the exact parent-authorized tool permissions requested, copies deny/approval rules as well as allow rules, and rolls back by pausing an orphaned specialist if durable task creation fails. Strict independent verifier passes may complete a parent-managed child and enqueue the parent's resume event; failures/unclear results still require owner review.
- Corrected policy evaluation to deny-overrides independent of rule insertion order, and approval-required matching grants cannot be shadowed by a bare allow. Added regression coverage.
- Google Search grounding is an independent optional provider route. Code prefers `gemini-2.5-flash-lite`, then `gemini-2.5-flash`, only after both explicit free-tier flags are set; an explicit unsupported model override disables that route. It never silently uses Gemini 3.x grounding in a free-only configuration. Search results preserve the actual grounding URL/title citations and do not misattribute a generated model answer as source-page text; Jina/Exa remain the fallback. Local provider-attempt quota is deliberately far below Google's published 500 RPD shared 2.5 free-tier limit.
- **Google access caveat:** the current Google Models page says 2.5 access is limited to users/projects that actively used those models previously; new projects are directed to newer models. The pricing page lists free 2.5 Flash/Flash-Lite Search grounding up to 500 RPD shared, but no free-tier Google Search grounding for Gemini 3.5. If this API project never used 2.5 and is ineligible, Google's free native Search route may return unavailable; Jina/Exa fallback will be used rather than a paid 3.x grounding call. See Google Models and Pricing pages: https://ai.google.dev/gemini-api/docs/models and https://ai.google.dev/gemini-api/docs/pricing.
- Added `infrastructure/database/migrations/020-parent-skill-orchestration.sql` and synchronized the canonical schema seed for parent model/tools/permissions. The migration was syntax-exercised in a rollback-only PostgreSQL transaction; it has **not** been applied to the live database.
- Added `deploy/systemd/kavachflow-agent-worker.service` and documented worker-only secrets. It requires `GEMINI_API_KEY`, a dedicated least-privilege `GH_TOKEN`, and a stable `KAVACHFLOW_AGENT_MANIFEST_SIGNING_KEY`; it uses `/var/lib/kavachflow/skills` and a service-owned GH config directory. It must not borrow `/root/.config/gh`.
- Deployment blockers confirmed on the VPS: only `kavachflow.service` is installed; no `kavachflow-agent-worker.service` exists. The `kavachflow` account has no authenticated GitHub CLI session, and `/var/lib/kavachflow/skills` has not been created. No worker-only env file or stable manifest signing key has been provisioned. Consequently skill discovery/install and task execution are **not live** yet. Do not enable the worker unit until those prerequisites and migration 020 are provisioned deliberately.
- Local verification after the implementation: `node --check internal/dashboard/app.js`, `git diff --check`, `go test -count=1 -mod=mod ./...`, `go test -race -mod=mod ./...`, `go vet ./...`, `go build -buildvcs=false -o /tmp/kavachflow-verify ./cmd/kavachflow`, `go build -buildvcs=false -o /tmp/kavachflow-worker-verify ./cmd/agent-worker`, and a systemd unit syntax check using a temporary copy — all **PASS**.
- No production binary was replaced; no service was restarted; migration 020 was not applied; no Git commit, push or PR was created. This is a source-tree implementation, not a live deployment. The previously identified public development-session/authentication exposure remains unresolved and must be addressed before public production operation.

## Deployment continuation — 2026-11-12: public-auth lockdown, migration 020 and worker provisioning

This entry supersedes the prior 2026-11-11 continuation's statements that migration 020 was unapplied, no API binary had been replaced, and the worker unit/directories were absent.

### Public authentication hardening

- Removed implicit development dashboard-session issuance based on loopback binding alone. A reverse proxy makes public requests appear loopback-local, so development sessions now require `KAVACHFLOW_DEV_DASHBOARD_SESSION=true` **and** a loopback listener. The default is disabled.
- Removed the predictable built-in `dev-owner-token` fallback. A bearer owner token is accepted only in development when an explicit `KAVACHFLOW_OWNER_TOKEN` is configured; production bearer requests cannot bypass OIDC even if that variable is accidentally populated.
- Added regression tests for explicit loopback-only session opt-in, disabled default bearer access, and production rejection of bearer-token fallback. Updated README configuration notes.
- Live `/etc/kavachflow/kavachflow.env` now explicitly sets `KAVACHFLOW_DEV_DASHBOARD_SESSION=false` and an empty `KAVACHFLOW_OWNER_TOKEN`. Existing OIDC variables are not configured. No Basic Auth was added and Nginx was not modified.
- Deployed API binary SHA-256: `2238f8c27bd00cd39fd2b39270feef07ba36d21316f23548b4078a72a0c0b3b1`. The previous binary is preserved at `/opt/kavachflow/kavachflow.pre-auth-hardening-20261111-194432` for rollback.
- Public verification after restart: `/api/session/login` returns `503` (OIDC not configured; no development session is issued); `/api/session` returns `{"authenticated":false}` without a cookie; anonymous `/api/overview` returns `401`; `/healthz` and `/readyz` return `200`; `/` remains available as a static dashboard shell. The service is active and bound only to `127.0.0.1:18088` behind the existing TLS Nginx proxy.
- This is a deliberate fail-closed interim state, not completed production identity configuration. The private dashboard/API is unusable until a real OIDC provider is selected and configured with issuer, audience/client ID, confidential client secret, owner subject allowlist, provider-specific MFA claim/value, and exact HTTPS origin/callback. `KAVACHFLOW_ENV` remains `development` so startup does not falsely claim production readiness; owner routes remain denied by default.

### Database migration 020

- Created and verified a PostgreSQL custom-format backup before applying the migration: `/var/backups/kavachflow/kavachflow-pre-020-20261111-194047.dump` (71,805 bytes; SHA-256 `aa254cffe80b037171eb14073e0ae157d3a3d3b1e2e87ac4234aa0d1e8e8fc91`). `pg_restore -l` successfully read the archive.
- Exercised migration 020 inside an explicit `BEGIN`/`ROLLBACK` before applying it. Added the missing `schema_migrations` insert to the migration and updated `SchemaReady` to require all 19 migrations through `020-parent-skill-orchestration`.
- Applied migration 020 to the live `kavachflow` database after the backup. Verified it is recorded; parent model is `gemini-3.5-flash-lite`; `discover_skills`, `install_skill` and `delegate_task` permissions exist; the parent remains `paused` until worker credentials and owner identity are ready.

### Worker provisioning (intentionally inactive)

- Built and installed `/opt/kavachflow/agent-worker`; SHA-256 `370e3f384e2d51eb93ffe16606fa3baad4a209b58cb5855acd2a111be4a5afdb`.
- Installed `/etc/systemd/system/kavachflow-agent-worker.service`, ran `systemd-analyze verify`, and reloaded systemd. The unit is **disabled and inactive** by design; it was not enabled or started.
- Created `/var/lib/kavachflow/skills` and `/var/lib/kavachflow/gh`, owned by the `kavachflow` service account with mode `0750`.
- Created `/etc/kavachflow/agent-worker.env` with root ownership and mode `0600`. It contains empty `GEMINI_API_KEY` and `GH_TOKEN` entries, the pinned model `gemini-3.5-flash-lite`, bounded concurrency `2`, and a persistent generated Ed25519 manifest-signing seed. The signing seed is stored only in the protected env file and was not printed. No GitHub CLI credentials exist for the service account.
- Do not start/enable the worker until the owner fills `GEMINI_API_KEY` and a dedicated least-privilege `GH_TOKEN`, validates `gh auth status` as `kavachflow`, and configures OIDC for the owner dashboard. The parent agent stays paused; no autonomous job was run.

### Verification and remaining limits

- `go test -count=1 -mod=mod ./...` — **PASS**.
- `go test -race -count=1 -mod=mod ./...` — **PASS**.
- `go vet ./...`, `node --check internal/dashboard/app.js`, `git diff --check`, API build, and worker build — **PASS**.
- The deployed API starts successfully against the live database with migration 020 present; `/readyz` returns `200`. Public auth behavior was verified through the live TLS hostname.
- Gemini inference, authenticated GitHub skill search/install, worker queue consumption, delegated tasks and full owner dashboard operation remain unverified because the requested provider credentials and OIDC setup are not yet present.
- All existing repository work remains uncommitted. No commit, push or PR was created. Preserve the full worktree; do not reset or clean unrelated changes.

## Google OIDC provider selection and implementation — 2026-11-12

- Owner selected Google as the intended single-owner identity provider.
- Verified Google's current discovery document at `https://accounts.google.com/.well-known/openid-configuration`: canonical issuer `https://accounts.google.com`, HTTPS authorization/token/JWKS endpoints, RS256 signing, authorization-code grant, and both `client_secret_basic` and `client_secret_post` token endpoint auth methods. The existing client uses authorization code + PKCE S256 + confidential-client Basic authentication, which matches Google's advertised capabilities.
- Extended the OIDC authorization request to ask for the standard `amr` ID-token claim as essential using `claims={"id_token":{"amr":{"essential":true}}}`. The existing MFA gate remains strict and checks for `amr` array value `mfa`.
- Added the Google-documented `accounts.google.com` legacy ID-token issuer alias, but only when the configured issuer is exactly `https://accounts.google.com`; arbitrary provider issuer aliases remain rejected.
- Added regression tests proving the authorization URL requests `amr` and verifier accepts exactly the canonical/legacy Google issuer values while denying lookalike domains.
- Google docs state the security bundle claim requires the OAuth app to be published In production, Verification Status Verified, and Settings > Advanced Settings > Authentication strength claims enabled. The `amr` claim may still be absent when Google cannot provide the authentication method; when present, `mfa` means a multi-factor authentication event occurred. KavachFlow will reject a Google login without that claim/value.
- README now documents the recommended Google issuer, client-ID audience, immutable `sub` allowlist, MFA claim/value, exact callback URI, minimal `openid` scope, Google app verification prerequisites and the secret-handling boundary.
- Official references: https://developers.google.com/identity/openid-connect/openid-connect; https://developers.google.com/identity/siwg/security-bundle; https://accounts.google.com/.well-known/openid-configuration; https://developers.google.com/identity/protocols/oauth2/web-server.
- Full ordinary/race Go suites, `go vet`, dashboard JavaScript syntax, `git diff --check`, and API build passed after this update. The updated API build has not yet been installed on the VPS. OIDC is still not configured because Google OAuth client ID/secret and the owner's immutable Google `sub` have not been provided/configured. The live auth lockdown remains in force; do not enable Google owner login until those values and Google's app-verification/security-claim prerequisites are complete.

### Google OIDC update: API build deployed — 2026-11-12

- Deployed the Google-compatibility OIDC API build after saving the preceding API binary at `/opt/kavachflow/kavachflow.pre-google-oidc-20261111-200008`.
- Live API binary SHA-256: `c937900468a0e76ffa8579278338bce540e8b562a9012e997dcb785bbd5ff742`.
- The service restarted cleanly and remains active. Public checks remain fail-closed: login `503` pending OIDC configuration; anonymous overview `401`; predictable development bearer token `401`; health/readiness `200`; dashboard shell `200`.
- The API's deployed authorization request now includes the essential `amr` claim request, with strict `mfa` enforcement and the exact Google legacy issuer alias support. Google OAuth client credentials, allowlisted Google `sub`, published/verified application status, and enabled Authentication strength claims are still outstanding. No owner session has been created and no Google account has been enrolled.

### Reverse-proxy TLS termination and final production gate — 2026-11-12

- The existing deployment terminates public HTTPS at Nginx and proxies to the API over HTTP on `127.0.0.1:18088`. The API previously required its own TLS certificate/key in `KAVACHFLOW_ENV=production`, which would have forced an unnecessary HTTPS upstream change or prevented use of the current TLS boundary.
- Added `KAVACHFLOW_TLS_TERMINATED=true` support. It is accepted only in production, only on a loopback bind, and only when local TLS cert/key paths are absent. Invalid values, partial certificate pairs, public binds and conflicting TLS modes fail closed. Added table-driven regression tests.
- The existing Nginx configuration remains unchanged. The flag is not enabled yet; the service remains in development mode with implicit development sessions disabled, no owner bearer token, and no OIDC variables.
- Updated README with the flag and exact Google OAuth client setup/subject discovery notes. Google OAuth Playground may be temporarily registered as a second callback to extract the owner's `sub`; remove that callback afterwards. Never share an ID token or client secret.
- Full ordinary and race Go suites, `go vet`, dashboard JS syntax, `git diff --check`, and API build passed. Deployed the updated API binary; SHA-256 `6ffe218341587b384af68f0f4e9e2549e7c862f348c44046f8f7da512fd6930d`. Previous binary is preserved at `/opt/kavachflow/kavachflow.pre-proxy-tls-mode-20261111-200624`.
- Post-deploy public check: `/api/session/login` 503 (no IdP configured), anonymous `/api/overview` 401, development bearer token 401, `/healthz` 200, `/readyz` 200; API service active. Worker remains disabled and inactive.
- A final production-mode blocker must be owner-selected: `KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE` is required in production. No default deletion age is applied. This must be an explicit retention decision; do not invent a retention period. If project artifact storage is enabled later, it also requires its own explicit artifact-retention policy.

## Deployment continuation — 2026-11-12: OIDC removed; owner password login deployed

This entry supersedes the previous Google OIDC selection/configuration and deployment notes. Google OIDC is no longer part of the active application. Historical entries above are retained as an audit trail only.

### Authentication replacement

- Removed the active OIDC verifier and authorization-code/PKCE login implementation, associated tests, API callback route, MFA assurance fields in the session record, OIDC environment lookups, and Google-specific setup/configuration from the current README/security/plan/research docs.
- The browser now displays an owner sign-in form with username and masked password fields. It submits a same-origin JSON POST to `/api/session/login`; no password or bearer token is stored in browser storage or returned to browser JavaScript.
- The API compares the username in constant time and verifies a bounded-parameter scrypt password hash using constant-time digest comparison. The stored credential is a salted derived hash; plaintext is not written into `/etc/kavachflow/kavachflow.env`.
- Login requests must be same-origin when an Origin header is supplied, reject cross-site Fetch Metadata, accept JSON only, and are throttled to five attempts per client IP per 15 minutes. The Nginx `X-Real-IP` value is trusted only when the immediate API peer is loopback.
- Successful login creates an opaque Redis-backed session, persists the audit event before issuing the cookie, and returns a session CSRF token. Cookies use `__Host-kavachflow_owner_session`, `Secure`, `HttpOnly`, `Path=/`, `SameSite=Strict`. Owner API mutations still require the session-bound CSRF header. Logout revokes the Redis session and audits it. Session lifetime is at most eight hours.
- Session records no longer have OIDC/MFA claim fields or assurance validation. `KAVACHFLOW_OWNER_TOKEN` remains only as an explicitly configured development-only API test escape hatch; it is absent from the live environment.

### Live configuration and deployment

- Live `/etc/kavachflow/kavachflow.env` now contains `KAVACHFLOW_OWNER_USERNAME=ali`, a scrypt password hash in `KAVACHFLOW_OWNER_PASSWORD_HASH`, `KAVACHFLOW_SECURE_COOKIES=true`, and `KAVACHFLOW_PUBLIC_ORIGIN=https://kavachflow.srv1869613.hstgr.cloud`. The exact password and hash were not printed to logs or committed.
- Removed any `KAVACHFLOW_OIDC_*`, `KAVACHFLOW_OWNER_TOKEN` and `KAVACHFLOW_DEV_DASHBOARD_SESSION` entries from the active environment. OIDC variables remaining: zero. The environment file is root-owned, group `kavachflow`, mode `0640`.
- Preserved a pre-change environment backup at `/etc/kavachflow/kavachflow.env.pre-password-auth` (root-owned mode `0600`).
- Deployed API binary SHA-256: `940c41d3414ba95d0f7b9a91a28c0df23cb141cf4ccaae59ad098e2faf9de031`. Previous binary is preserved at `/opt/kavachflow/kavachflow.pre-final-password-20261111-210925`.
- Invalidated six legacy session-store keys under `kavachflow:sessions:*` to ensure previous development-cookie sessions cannot be reused.
- API service is active behind the existing Nginx TLS proxy. `KAVACHFLOW_ENV` remains `development` because production mode still requires an explicitly chosen evidence-retention age; secure cookies are explicitly enabled independent of that mode. The backend remains bound to `127.0.0.1:18088`.
- The worker remains inactive and disabled pending Gemini API key and GitHub token setup.

### Verification

- Added password verifier tests and API tests covering successful password verification, wrong password/username rejection, cross-origin denial, Secure/HttpOnly/SameSite cookies, session issuance, CSRF-protected mutation, logout revocation and secure cookie operation behind the reverse proxy.
- Full `go test -count=1 -mod=mod ./...` — **PASS**.
- Full `go test -race -count=1 -mod=mod ./...` — **PASS**.
- `go vet ./...`, `node --check internal/dashboard/app.js`, `git diff --check`, `go mod tidy`, and API build — **PASS**.
- Independent password-hash derivation check confirms the configured scrypt hash matches the password supplied by the owner.
- Live public checks: dashboard `200`; failed password login `401` and no cookie; anonymous session reports `authenticated:false`; anonymous overview `401`; health/readiness `200`; worker inactive. The old callback handler has been removed. The successful login exchange is covered by the local API test suite; an interactive browser sign-in was not performed with the owner's password.
- The password provided in the conversation is weak and has been exposed in chat. Rotate it to a unique, high-entropy password after initial sign-in. To rotate, generate a fresh scrypt hash and replace only `KAVACHFLOW_OWNER_PASSWORD_HASH`, then restart the API; do not store the plaintext password in the env file.
- The previously created Google OAuth client is unused. Its client secret was uploaded in the conversation; delete that unused OAuth client in Google Auth Platform to revoke the unused client credentials.
- All prior uncommitted work is preserved. No commit, push or PR was created.

## Deployment continuation — 2026-11-12: nullable collection crash fix and dashboard input audit

### Tasks / Overview collection crash

- Root cause: the PostgreSQL repository can return nil slices for collections with no rows. Go's JSON encoder serializes a nil slice as `null`, but the dashboard assumed list responses were always arrays and called `.filter()` / `.map()` directly. This produced the reported `null is not an object (evaluating 'tasks.filter')` in Tasks and `data.tasks.filter` in Overview when the database had no tasks.
- API responses now normalize empty list fields to JSON arrays (`[]`) for Overview agents/tasks/approvals/capabilities and list endpoints for agents, tasks, approvals, memory, skills, permissions and audit. Added `/api/config` as an authenticated, non-secret endpoint returning only the default and allowlisted worker models.
- Dashboard now uses defensive `asArray` / `list` helpers for API collections and normalizes overview/nested/paginated collection fields, so an older server returning `null` also renders safely.

### Dashboard form/input audit

- Reusable agent form: worker model is a select populated from the deployment allowlist; model-call budget is a finite 1–20 option select; tools are a multi-select of tools that are always registered in the current worker setup; memory scopes are a multi-select with task-private preselected and workspace optional; installed skill multi-select retained. The submit handler reads selected options rather than comma-separated free text.
- Worker profile editor: model and model-call budget are selects.
- Permission form: tool is a select of registered tool names; operation options are synchronized with the selected tool (e.g. `install_skill` → `install`, `discover_skills` → `discover`, `search_web` → `read`). Resource remains an exact free-form value but has a datalist of existing public-web, GitHub, task and agent scopes; this avoids falsely restricting legitimate project-specific resource paths. Updated the policy hint to correctly describe deny-overrides and approval-required grants.
- Credentials provider and manual evidence provider fields are selects populated with the provider identifiers used by the application.
- Task form: dependencies are a multi-select of existing task IDs; when none exist, it shows a disabled “No existing tasks to depend on” entry. Workspace remains editable and offers a datalist of workspace identifiers already used by existing tasks. Objective and acceptance criteria remain free-form because they are genuinely custom text.
- Search queries, URL fields, source titles, passages, instructions, notes, resource paths, workspace names and skill metadata remain appropriately editable; these do not have a closed authoritative choice set. Existing controlled status/effect/category/scope/result fields remain selects.
- Removed two duplicate UI actions found during the audit: a repeated disabled assignment on the research-search button and a repeated confirmation dialog on worker restore.

### Tests and live verification

- Added API regression tests asserting empty collection responses are JSON arrays and `/api/config` exposes only the expected allowlisted model values. Added dashboard asset coverage for the defensive collection helpers and dropdown inputs.
- Full `go test -count=1 -mod=mod ./...` — **PASS**.
- Full `go test -race -count=1 -mod=mod ./...` — **PASS**.
- `go vet ./...`, `node --check internal/dashboard/app.js`, `git diff --check`, and API build — **PASS**. After the final task-form-only change, targeted API/dashboard/main tests, JS syntax check and diff check also passed.
- Deployed API binary SHA-256: `4d05355d1a92f5b21cad908168324b575c3ffe66ab3e5cb10cde8e365bf551f5`. Previous binary preserved at `/opt/kavachflow/kavachflow.pre-final-dropdown-deploy-20261112-165638`.
- Post-deploy public checks: `/`, `/app.js`, `/styles.css`, `/healthz`, `/readyz` return `200`; anonymous `/api/session` is unauthenticated; anonymous `/api/overview` and `/api/tasks` return `401`. API service active; worker remains inactive as intended pending worker provider credentials.
- Authenticated Playwright checks: Overview renders normally; Tasks renders the empty state instead of a TypeError; Agent and Permission screens render; selected permission tool updates its operation dropdown correctly; on a 390px mobile viewport there is no horizontal overflow; Tasks dependency picker correctly indicates no existing tasks; browser console reports zero errors/warnings.
- The current database has no task rows at the time of the browser check, so the Tasks screen correctly says “No tasks yet. Create your first task above.” A reusable agent profile is managed under Agents; it does not itself create a task record.
- All existing uncommitted work preserved. No commit, push or PR created.

## Live task-flow repair — 2026-11-13

### PostgreSQL task listing

- Fixed `PostgresStore.Tasks()` to scan all 11 selected columns, including `parent_task_id`, `delegation_depth`, and timestamps. Acceptance/dependency JSON decode errors and `rows.Err()` are now recorded instead of silently ignored; a successful list clears the last repository error.
- Added a PostgreSQL integration regression fixture that creates a task and asserts it is returned with the expected parent/depth, acceptance criteria, workspace, and timestamps.
- Fixed the pre-010 upgrade integration fixture to include migration `020-parent-skill-orchestration`, matching the current `SchemaReady` contract.
- The isolated PostgreSQL 16 integration suite passed, including migration/RLS/transaction rollback coverage and the new task-list regression. The test cluster was created under `/var/tmp`, stopped, and removed; no production migrations or production database rows were changed by that test.

### Independent verifier structured output

- Wired the verifier's JSON contract through ADK's dedicated `llmagent.OutputSchema` field. The verifier previously supplied only `GenerateContentConfig.ResponseSchema`, which bypassed the ADK structured-output response path.
- Simplified the Gemini schema to supported structural fields and moved bounds/semantic validation to the application. The validator still enforces allowed status values, exact acceptance-criterion coverage, exact evidence quotes from worker output, report size, and field bounds.
- Added redacted, bounded diagnostics for verifier model/parse failures and tests for both the output-schema shape and diagnostic secret redaction.
- Live verifier retry after the schema simplification reached Gemini and returned `503 UNAVAILABLE` (high provider demand), instead of the prior `400 INVALID_ARGUMENT`. The worker safely persisted `needs_owner`; it did not auto-approve. The smoke task's verifier retry budget is exhausted, so it remains awaiting owner review.

### Deployment and live task test

- API binary SHA-256: `2bc3dc26ed24df17aca36988bb3520bf269945c1c6196cade84d13b1e1269e85`; prior API binary preserved at `/opt/kavachflow/kavachflow.pre-task-list-fix-20261113`.
- Worker binary SHA-256: `28c4df134ff67c5daa45ad80315d0db6083d856eaea5ff7be640a49d853c610e`; prior worker binaries preserved under `/opt/kavachflow/agent-worker.pre-*` rollback filenames.
- `kavachflow.service` and `kavachflow-agent-worker.service` are both active and enabled at boot. `/healthz` and `/readyz` both return `200`.
- The worker consumed all four existing queued test tasks. All four now show `awaiting_verification`; no task was auto-accepted. The Playwright smoke task `dfe4e08bdc9b1622a0a90fb9` saved the exact output `KavachFlow test task completed.` and did not make external calls or file/configuration changes.
- Authenticated Playwright verification confirms all four tasks appear on the Tasks page, API reachable, no horizontal overflow, and zero browser console errors.
- Full `go test -count=1 ./...`, full `go test -race -count=1 ./...`, `go vet ./...`, `node --check internal/dashboard/app.js`, `gofmt` verification, `git diff --check`, and the full platform integration-tagged suite against an isolated PostgreSQL 16 cluster — **PASS**.
- Worker remains limited by missing `GH_TOKEN` (authenticated GitHub skill discovery/install cannot work until a dedicated least-privilege token is configured). Sandbox execution also remains disabled because the explicit digest-pinned image, rootless Docker socket, and persistent artifact root have not been provisioned. Neither limitation prevents the basic text-only smoke task from running.
- All prior uncommitted repository work was preserved. No commit, push, or PR was created.

## UI/UX structure and responsive hardening — 2026-11-13

### Skills and design guidance applied

- `ui-ux-pro-max`: design-system consistency, information density, interaction states, responsive breakpoints and accessible controls.
- `frontend-design` and `frontend-app-builder`: audit the actual product before changing it, preserve its visual identity, group related actions and keep reusable layout patterns.
- `high-end-visual-design`, `design-taste-frontend`, and `minimalist-ui`: maintain the warm editorial typography and green palette, use restrained hierarchy, and avoid decorative noise or generic dashboard restyling.
- `sleek-design-mobile-apps`: touch-first navigation, short-screen handling, and compact mobile layout patterns.
- `frontend-testing-debugging`: test the rendered site and real interactions at multiple breakpoints; inspect browser console and network activity after deployment.
- `web-design-guidelines`: semantic controls, real navigation links, visible focus, skip navigation, reduced motion, labeled forms, dirty-form protection and responsive content.
- `accessibility-and-inclusive-visualization`, `dashboards-and-real-time-visualization`, `visualization-strategy-and-critique`, and `data-visualization`: meaningful status hierarchy, owner-action prioritization, workflow relationships, honest operational signals, keyboard access and legible data surfaces.
- Catalogue entries outside this web control-plane task were reviewed and not forced into the implementation: `dashboard-expert` is Mixpanel-specific, `understand-dashboard` launches a separate code-knowledge-graph viewer, `ui-toolkit` is for Zoom Video SDK, and `building-native-ui` is Expo/React Native-specific. The project is a custom server-rendered/embedded web dashboard, so applying those stacks would have been inappropriate.

### Structural and interaction changes

- Added a keyboard-accessible skip-to-main-content link; the primary page heading is focusable and receives focus when the owner navigates between views.
- Converted sidebar, mobile-primary and mobile-More navigation destinations to semantic anchors with real route URLs. Ordinary clicks retain in-app transitions and browser history; modified clicks preserve native open-in-new-tab behavior.
- Added a current-view refresh control for authenticated sessions. Form edits disable refresh, and navigation/unload prompts protect unsaved changes.
- Replaced whole-content live announcements with explicit busy state. Horizontally scrollable table regions gain keyboard focus, region semantics and contextual accessible labels.
- Restructured Overview around the actual workflow relationships: owner actions awaiting a decision, the task-intake → agent-execution → verification → owner-decision pipeline, latest task updates, and clear shortcuts to the relevant operational views. Counts are calculated from the existing overview API response; no synthetic worker/database health is presented as live.
- Retained existing owner capabilities rather than duplicating backend routes: agent lifecycle/profile controls, task creation and review, child reports, file claims and merge proposals, artifact inventory/preview/download/review/apply/delete, approvals, credentials, skills, permissions, memory, research/evidence and audit.
- Improved 44px interactive control sizing, focus-visible styles, table-region focus, balanced heading wrapping, short-width layout, 320px reflow, reduced-motion behavior and short-landscape navigation. A viewport wider than the phone breakpoint but too short for the full sidebar uses the compact bottom navigation.
- Added structural dashboard regression assertions for navigation semantics, focus affordances, responsive rules and overview workflow surfaces.

### Research basis

- WCAG 2.2 reflow guidance: content should reflow at a 320 CSS-pixel viewport without loss of information or function; two-dimensional data tables may use their own contained horizontal scroll region.
- WCAG text contrast: normal text requires at least 4.5:1 contrast; large text requires 3:1. Live browser calculations for the primary theme tokens measured at least 6.81:1 for normal ink/text/muted/green text over the light page background, and 6.14:1 in the dark theme.
- Keyboard use requires a visible focus indicator and a logical focus path. The dashboard uses a skip link, page-heading focus on view changes, focus-visible styling and keyboard-scrollable data regions.
- GOV.UK and USWDS design-system guidance informed consistent components, styles, patterns and research-led iteration. Vercel Web Interface Guidelines informed semantic links/buttons, accessible labels, reflow, forms, loading/empty states and reduced-motion handling.

### Validation and deployment

- Full `go test -count=1 ./...`, `go vet ./...`, `node --check internal/dashboard/app.js`, `git diff --check`, and production build — **PASS**.
- Playwright against the live site: 320×720, 390×844, 768×1024, 1024×768 and 844×390. Document/body width matched the viewport and no non-fixed element overflowed the viewport in the checks. The short-landscape layout hides the full-height sidebar and centers the compact dock.
- Playwright exercised keyboard Tab to reveal the skip link, clicked it and confirmed focus reached `#main-content`; exercised the mobile More menu and its semantic Activity & Audit link, verifying the `/audit` route, active page state, closed menu and focus on the page heading; checked browser history and the theme switch. Theme-token contrast calculations exceeded WCAG AA normal-text threshold for the sampled text/background combinations.
- Live browser console: **0 errors, 0 warnings**. Anonymous `/api/session` returned `200`; this browser session was not authenticated, so owner-protected data mutation workflows were not exercised in this Playwright session. Existing Go dashboard/API tests cover those contracts.
- Production `/healthz` returned `{"status":"alive"}` and `/readyz` returned `{"status":"ready"}`. `kavachflow.service` is active and enabled. The agent-worker service was left untouched and remained active.
- Deployed API/dashboard binary SHA-256: `be8eb35f2a204a76e5b710cd381425e3de173197d7d0e824ddd1e442359a9b38`. Previous binary preserved at `/opt/kavachflow/kavachflow.pre-ui-final-20261113` (SHA-256 `8d15f5d94f652c7eb477187678d42addeaec9d3520dec8330170656f7f32958b`).
- All prior worktree changes were preserved. No commit, push or PR was created.

## Paper-task research workflow repair — 2026-11-13

### Findings from task `416d5e965408b6a1a5c9488b`

- The task executed and persisted a private text result, but the task is still `awaiting_verification`. The output is approximately 1,812 words and has no registered sandbox artifact/file.
- The first web-research call failed across all available providers. Exa's hosted MCP endpoint returned Streamable HTTP Server-Sent Events, but the client decoded the response as plain JSON. It also used stale tool argument names: current Exa search requires `objective`, and page fetch requires the `urls` array. Exa formats search findings as human-readable `Title` / `URL` / `Published` / `Highlights` blocks rather than the only JSON format the parser previously accepted.
- GitHub `gh api` form-field requests defaulted to POST. Read-only Search API calls need explicit GET. In addition, the original code-search results did not expose the nested skills reliably, so a repository/tree fallback was needed.
- The independent verifier had only two attempts with a 100 ms gap. One attempt received Gemini `503 UNAVAILABLE`; the other returned a non-exact evidence quote. The old persisted report is `needs_owner` with no findings, correctly not a pass.
- The resulting draft contains unverified references and quantitative claims without a reproducible method or source trail (including a stated 42 ms overhead and 98.4% retrieval-utility claim). It must not be treated as an accepted or research-verified paper.
- The worker log reports sandbox execution disabled. The rootless Docker daemon is running as the separate `kf-sandbox` account, but `kavachflow` cannot access its socket, and the worker has no explicit sandbox image/workspace/artifact configuration. No file artifact can therefore be emitted by the agent runtime today.

### Repairs implemented and deployed

- Exa MCP client now completes the Streamable HTTP initialization handshake, preserves the MCP session, parses SSE JSON-RPC events by matching response IDs, discovers supported tools, passes the current `objective` / `urls` argument shapes, and parses both JSON and formatted text result blocks. Tool-level errors are surfaced instead of being mistaken for empty results.
- GitHub skill discovery now explicitly uses GET for read-only search, and falls back to repository search plus recursive Git trees to find nested `SKILL.md` files. Candidate review still pins exact commits and requires public repository metadata and license/frontmatter checks; no token permissions were broadened.
- Verifier handling now makes up to three attempts with a two-second delay, asks for byte-exact excerpts including Markdown formatting, and records criterion-level `unclear` findings plus bounded uncertainty if verification remains unavailable. The fallback cannot pass a task.
- The parent orchestrator's research-integrity instructions now prohibit unsupported references, fabricated metrics, invented experiments, and claims of originality/plagiarism checks that were not actually performed. It must stop or report a blocker when source providers are unavailable rather than pretending that model recollection is source-backed research.

### Verification and deployment

- Targeted `go test ./internal/webintel ./internal/skills ./internal/worker` — **PASS**.
- Live Exa remote search and page-fetch test — **PASS**.
- Live GitHub code-search plus repository-tree skill discovery using the existing read-only token — **PASS**; candidates were returned with immutable commit pins.
- Full `go test ./...` — **PASS**; `go vet ./...` — **PASS**; `git diff --check` — **PASS**.
- Deployed worker SHA-256: `cdec458398b2eb3b5a82e1be2a5f99f61d33d1ce13115a0f81c622756840970a`. Worker service restarted cleanly and is active. Previous worker binary remains in `/dev/shm/agent-worker.previous` as a temporary rollback copy for this session.
- Playwright loaded `/tasks`; the page rendered the single-owner sign-in form. `/api/session` returned HTTP 200 with an unauthenticated session state. Browser console: zero errors and zero warnings. Owner-only task content could not be inspected through Playwright because this browser had no owner session; no login credentials were changed or bypassed.
- `/healthz` and `/readyz` return healthy/ready. Redis consumer group has zero pending messages. No task is running or in verifier retry. Four tasks remain `awaiting_verification` and one is `completed`.

### Remaining owner/security gates

- Task `416d5e965408b6a1a5c9488b` remains `awaiting_verification`; its existing output was not rewritten, re-run, or approved. It has no registered file artifact. Owner review/retry is required after signing in; retry now reuses the saved output and does not rerun the writer.
- Sandbox execution remains intentionally disabled. The observed Docker socket is owned by `kf-sandbox`, and granting the worker unrestricted access to that Docker API would cross a security boundary. Provision a dedicated least-privilege sandbox socket/API, an explicit digest-pinned image, workspace/artifact storage accessible by both the sandbox and API services, and then run the sandbox integration preflight before enabling it. Do not loosen the socket or user-directory permissions as a shortcut.
- The VPS filesystem is nearly full (about 163 MB free at the last check). Do not perform broad cache or temp cleanup without a separate, itemized review.
- No unrelated uncommitted work was reverted. No commit, push, or PR was created.

## 2026-11-14 — Task workflow and mobile Tasks UI follow-up

- Reproduced the mobile Tasks route in Playwright and confirmed the available browser session is signed out; the owner sign-in gate is working. Authenticated task creation and owner-only actions were not exercised in that browser session.
- Hardened mobile task surfaces to stretch to the available viewport width and made the mobile dock opaque so task output beneath it is not washed through the navigation surface. Added a versioned stylesheet URL to avoid stale Safari CSS caches.
- Playwright viewport checks: 320x740, 390x844, 508x900, 834x1194, and 844x390. Document width matched viewport width in every case; mobile dock was visible only at mobile/short-landscape breakpoints; zero browser console errors/warnings.
- Reviewed task `416d5e965408b6a1a5c9488b`: still `awaiting_verification`; it has no child tasks and its output remains an unverified paper draft. No verification or owner decision was changed.
- Reviewed live workflow smoke task `53759a74ece82d1eabc459a0` and child `b77b9d40742432dc6e1bd895`: one specialist was provisioned and delegated, but the child manifest omitted `open_url`; the root output did not demonstrate parent review of the durable child report. The independent verifier correctly marked those criteria fail/unclear. An owner acceptance event exists for this smoke task; it was not reversed.
- Added a deterministic delegation guard: any specialist delegation that includes `search_web` must also include `open_url`, so research workers can inspect primary sources. Added a regression test.
- Removed ephemeral agent-message tools from the parent runtime tool schema. The parent is instructed to consume durable child reports injected on resume rather than waste calls on ungranted `read_agent_messages`/`send_agent_message`.
- The running worker previously had `KAVACHFLOW_MAX_LLM_CALLS=8` despite the environment file containing 16. Restarted after confirming no queued/running tasks; the new process now loads 16.
- Full Go tests, race tests, `go vet ./...`, and `git diff --check` pass. API and worker were rebuilt and deployed; health and readiness return 200. Rollback binaries are preserved in `/opt/kavachflow/`.
- Remaining owner-dependent gates: the parent-orchestrator profile currently reports `paused` (do not silently override this control); the Playwright session needs owner authentication for a real task-create interaction; sandbox artifact generation remains disabled until its isolated runtime is configured.

## 2026-11-14 — Durable agent request/reply handoff hardening

### Implementation and production deployment

- Added monotonic task `claim_generation` fencing to execution leases. When a task is reclaimed, prior invocations cannot keep using the old lease or overwrite the resumed execution.
- `wait_agent_reply` checks for an early correlated reply or atomically parks the requester as `awaiting_message`. A matching reply is stored once, queues the requester, and writes a durable `task.resume` outbox event.
- A live test exposed a recipient-side race: a specialist could read an empty inbox before a request arrived, then finish without processing the request. Requests now require exactly one running recipient task in the same tree; the transaction queues that recipient task, stores the incoming message ID as resume context, writes a recipient `task.resume` event and invalidates the old lease. The next recipient execution verifies the message signature and receives the request in its prompt as untrusted data.
- The PostgreSQL reply path no longer takes `FOR SHARE` on immutable `agent_messages`: that lock required an `UPDATE` privilege on the append-only message table, which the runtime role deliberately does not have. The unique one-reply-per-request index and immutable-row model provide the required integrity without widening grants.
- Migration `021-durable-agent-message-handoff` is applied in production. The runtime role's required task update privileges were checked; it has `UPDATE` on `tasks` and its new handoff columns, and `SELECT`/`INSERT` on `agent_messages`.
- API binary SHA-256: `ee2682ffee10e80fc478cfd661b1eb0a321afa32a621109e735356effc1479cb`. Worker binary SHA-256: `8e34b95fdbf4829fb724ce9659eb21476f08317b5e761d2fc52bb590e42edf3c`.
- Rollback copies retained at `/opt/kavachflow/kavachflow.pre-agent-message-arrival-20261114` and `/opt/kavachflow/agent-worker.pre-agent-message-arrival-20261114`; the preceding handoff-build backups are also retained.
- `kavachflow.service` and `kavachflow-agent-worker.service` restarted successfully and are active. Worker startup logs confirm signed durable request/reply tools are enabled. Production migration marker `021-durable-agent-message-handoff` is present.

### Verification

- `go test ./...`, focused `go test -race` across platform/controlplane/agenttools/orchestration/worker, `go vet ./...`, `go build ./...`, integration-tag compile, `node --check internal/dashboard/app.js`, and `git diff --check` — **PASS**.
- Deterministic tests cover request delivery to a freshly resumed recipient prompt, sender wait/reply race, one-reply enforcement, stale-lease invalidation and stale invocation fencing.
- Authenticated Playwright: Tasks page loads after deployment; browser console reports zero errors. At 390×844, document width is 390px, horizontal overflow is false, and mobile navigation is visible.
- A disposable PostgreSQL integration attempt reached the new handoff but failed on `SELECT ... FOR SHARE` against append-only `agent_messages`; the unnecessary lock was removed. The complete PostgreSQL integration suite was not rerun after that correction because the host's peer-authenticated disposable test setup could not connect using the generated fixture roles. The failed test database and fixture roles were cleaned up. Do not report this full PostgreSQL suite as passing.

### Live collaboration test — not passed

- Test root task `538271be928b155805f0e996` is `awaiting_children`.
- Requester task `32443b933ba0370050ed084b` is `awaiting_message`; its request message is `77906b802202fa56d375c6b2`.
- Responder task `bf0afad82473cea89c5f8c2a` is `awaiting_verification`. Its saved output said its inbox was empty. There is no stored `reply` message for request `77906b802202fa56d375c6b2`, so the requester has not resumed.
- The parent generated a report claiming the full exchange completed, but PostgreSQL task/message/audit records disproved those claims. Its verifier only marked the missing parent-inspection evidence `unclear`; do not treat the parent narrative as proof or accept this test as a pass.
- The new recipient auto-wake behavior is covered by deterministic unit tests and is deployed, but a fresh end-to-end Gemini run after this second deployment has not been performed. The earlier run recorded Gemini project-quota exhaustion. Do not bypass quota or manually forge a reply to make the test green.
- No commit, push, PR, broad cleanup, or unrelated uncommitted-work reset was performed.

## 2026-11-14 — Parent skill loading, responder inbox waits, and finality safeguards

### Research basis

- Reviewed the official Google ADK SkillToolset guidance and the exact pinned Go SDK implementation (`google.golang.org/adk/v2@v2.7.1`). The Go toolset provides progressive-disclosure tools for listing skills, loading full instructions, and reading a referenced resource. The exact local SDK contracts were checked before integration. Official ADK documentation lists Skills support for Go; its experimental-status note applies to TypeScript and Kotlin, not Go. The implementation therefore uses the pinned Go v2.7.1 API directly rather than extrapolating from Python examples.
- Reviewed the Agent Skills folder/`SKILL.md` model and PostgreSQL row-lock/transaction guidance. The implementation exposes only registered, installed, security-approved skill trees whose on-disk content hash still matches the registry. Skill contents remain untrusted and do not grant platform permissions.
- Reviewed the transactional outbox pattern: task state and its `task.resume` event must commit together; consumers must tolerate duplicate delivery. PostgreSQL tree-scoped synchronization and the existing claim-generation fence are used to avoid lost wakeups and stale writes.

### Repairs implemented in the working tree

- The parent orchestrator now receives an ADK Go `SkillToolset` in its runtime. It can call `list_skills`, `load_skill`, and `load_skill_resource` itself. Its source reads the persistent approved-skill registry on each tool operation, so a skill installed earlier in the same parent task is visible without a worker restart. Each exposed skill is hash-verified before its files are read; unapproved, malformed, or tampered registry entries fail closed. The parent prompt now explicitly directs it to load the full skill instructions before relying on them. The Go toolset exposes reading tools only; no host script-execution tool is attached.
- Added tests for parent tool registration, approved-only filtering, instruction/resource loading, same-task registry refresh, tamper rejection, and mandatory parent workflow clauses.
- Added deterministic parent-output finality protection. Whenever the parent is being requeued for child reports, the saved parent output is prefixed `DRAFT — NOT A FINAL RESULT`, states that the result is not completed/verified, and lists pending child IDs and states. This is applied by the worker after model generation, so an overconfident model narrative cannot remove the status warning. The parent remains `awaiting_children`; after the resumed run persists a final result with no pending children, the draft marker is absent. Regression tests cover both a false “both specialists completed successfully” narrative while a child is queued and the race where a child becomes terminal after the parent prompt was assembled.
- Added a distinct `wait_agent_message` tool for recipients. It checks the inbox and, if empty, atomically parks the recipient as `awaiting_message` in inbox-wait mode. A later request wakes that task with a durable `task.resume` event. If the request already exists, the tool returns it immediately. The specialist instructions now tell recipients to use this wait instead of polling or finishing after an empty inbox read. The parent instructions require the exact `wait_agent_message` grant before delegating it.
- Request delivery now accepts exactly one eligible recipient task in the same tree: queued, running, or durably waiting for an incoming request. Queued recipients retain the request ID for their current `task.created` dispatch; running/inbox-waiting recipients are transitioned and receive a `task.resume` outbox event. The worker refreshes its task snapshot after a successful claim so a request attached between the initial read and claim is included in the prompt.
- Resume-message pointers are retained through claim and consumed atomically with successful output persistence. This fixes a stale-consumer race where clearing the pointer at claim time could deprive the newer invocation of its signed request/reply context.
- PostgreSQL message creation, both wait operations, and child verification/failure transactions now take a transaction-scoped advisory lock keyed by the task-tree root before locking task rows. This gives those operations a consistent lock order without taking the root task row lock and prevents a sibling-send versus child-terminal-transition lock cycle. Request state, message insertion, audit event and `task.resume` outbox insertion remain transactional. The in-memory repository serializes the same state transitions under its store lock.
- Added migration `022-durable-agent-inbox-wait.sql` for the recipient wait-state column/check/index, runtime column-level update grant, parent tool profile and exact permission. `SchemaReady` and the pre-010 upgrade test now require migration 022.

### Verification and deployment

- Fresh `go test -count=1 ./...` passed. Focused `go test -race -count=1 ./internal/platform ./internal/agenttools ./internal/worker ./internal/agentruntime ./cmd/agent-worker` passed. `go vet ./...`, `go build ./...`, PostgreSQL integration compile-only (`go test -tags integration -run '^$' ./internal/platform`), `node --check internal/dashboard/app.js`, and `git diff --check` passed.
- The PostgreSQL integration suite was not executed against a disposable test database because `KAVACHFLOW_TEST_DATABASE_URL` is not configured. Do not represent compile-only as an integration pass.
- Migration 022 was dry-run in a transaction and rolled back, then applied to production database `kavachflow`. Verified marker `022-durable-agent-inbox-wait`, boolean column/default, parent `wait_agent_message` grant, runtime column-level update grant, and preservation of the earlier requester task's distinct reply-wait mode.
- The read-only optional production smoke test `TestRepositorySkillToolsetAgainstConfiguredRegistry` passed using the configured PostgreSQL runtime connection and `/var/lib/kavachflow/skills`. It verified `SchemaReady`, loaded all registered approved skill instructions after hash verification, and confirmed the parent SkillToolset exposes its three read tools. A separate read-only filesystem hash check matched both registered production skill trees.
- Deployed API binary SHA-256: `b8f2ac59bd47feded0c004ce994be1bd69c511700086d966da7ecc4007bb6609`.
- Deployed worker binary SHA-256: `02e507ec338bf0dd7497a3062a0d5709e7a8d27e96d69d5991f5a0b2b75a6a80`.
- Backups retained at `/opt/kavachflow/kavachflow.pre-parent-skill-inbox-20261114` and `/opt/kavachflow/agent-worker.pre-parent-skill-inbox-20261114`.
- Both systemd services restarted and are active. HTTPS `/healthz` and `/readyz` returned HTTP 200. Worker startup logs show signed delegation and durable request/reply tools enabled.

### Preserved constraints

- The prior live task tree `538271be928b155805f0e996` is still not a successful communication test: requester `32443b933ba0370050ed084b` was waiting on request `77906b802202fa56d375c6b2`; responder `bf0afad82473cea89c5f8c2a` did not store a correlated reply. Do not manually forge a reply or report this test as a pass.
- The dashboard browser is signed out. Do not bypass owner authentication to create tasks or change permissions. The migration and application deployment are not a substitute for a new owner-authorized live test. No new end-to-end LLM conversation was dispatched during this pass; actual agent-to-agent communication remains unconfirmed until an owner-authenticated test records a matching signed reply and resumed requester completion.
- No commit, push, PR, broad cleanup, or reset/reversal of unrelated uncommitted work was performed.

## 2026-11-14 UTC / 2026-11-15 Pakistan local — durable coordination and parent-finality race closure

### Additional hardening in this continuation

- Added platform guards against mutual-wait deadlocks. `wait_agent_reply` now rejects parking while the agent has any unanswered incoming request in the same task tree; incoming requests take priority even when the outbound reply is already available. `wait_agent_message` rejects parking while the agent has an unanswered outbound request, directing it to wait for the exact correlated reply instead.
- Tightened recipient eligibility: specialist requests are only routed to an existing active worker profile with exactly one eligible task in the same tree. A paused specialist cannot receive a request that would be stranded. The reserved root orchestrator remains eligible for its root task.
- Added a fresh transactional `task.resume` outbox event for a request delivered to an already-queued recipient, even when its original `task.created` event was previously marked published. This avoids relying on a potentially lost original dispatch notification.
- Made repository state authoritative for parent finality. Delegation and parent result persistence lock the same parent row in PostgreSQL; result persistence checks for non-terminal children inside the transaction and promotes a requested `awaiting_verification` result to `awaiting_children` whenever a child remains pending. The in-memory store applies the same rule under its store lock.
- Added regression coverage for reciprocal request waits, incoming-request priority, unanswered outbound requests, paused recipients, queued-recipient wake recovery, pending-child status promotion, and eight concurrent PostgreSQL delegation/completion races. Every race resolved to one safe outcome: either the child committed and the parent entered `awaiting_children`, or the parent completed its first pass and the late delegation was rejected.
- Updated parent and specialist instructions and the wait-tool descriptions to require answering incoming requests before parking on an outbound reply, and to prevent inbox waits while an outbound request remains unanswered.

### Verification

- Full `go test -count=1 ./...` — **PASS**.
- Full `go test -race -count=1 ./...` — **PASS**.
- `go vet ./...`, `go build ./...`, `node --check internal/dashboard/app.js`, and `git diff --check` — **PASS**.
- Full PostgreSQL integration suite — **PASS** on a fresh disposable PostgreSQL 16 `pg_virtualenv` cluster, including migration application, message handoff/races, paused-recipient rejection, queued-recipient fresh wake, parent/child completion and eight concurrent delegation/completion races. The disposable cluster was dropped automatically. No production data was used as a test fixture.
- Production schema marker remains `022-durable-agent-inbox-wait`; no new production migration was required for these code-level guards.

### Production rollout

- Rebuilt and deployed API and worker binaries. API SHA-256: `1da6b43637214e87d46ba76e69c85d67c1114c3f30e187c6fd9847b61d3d8cae`. Worker SHA-256: `8874cf83e8d2bdf2e35cd5dab20b15e8be827147d74e1fea74bb28eba8252982`.
- Previous binaries retained at `/opt/kavachflow/kavachflow.pre-20261115-parent-child-gate` and `/opt/kavachflow/agent-worker.pre-20261115-parent-child-gate`.
- `kavachflow.service`, `kavachflow-agent-worker.service`, PostgreSQL and Redis are active. Public `/`, `/healthz`, and `/readyz` returned HTTP 200. Worker startup logs confirm the signed durable delegation/request/reply toolset is enabled.
- Production outbox has no unpublished events at the post-deploy check. Existing task records were not altered during rollout.

### Existing live collaboration smoke test remains incomplete

- Root `538271be928b155805f0e996`: `awaiting_children`.
- Requester `32443b933ba0370050ed084b`: `awaiting_message`, waiting on request `77906b802202fa56d375c6b2`.
- Responder `bf0afad82473cea89c5f8c2a`: `awaiting_verification`; its saved output said the inbox was empty. The message table contains the request but no correlated `reply`.
- The audit trail records Gemini project-quota exhaustion during earlier parent/specialist invocations. The existing parent report's claim that the exchange completed is contradicted by task and message records. This test is **not passed**. No reply was forged, no task was manually requeued, and no owner verification decision was changed. A new owner-authorized live collaboration run is still required to prove the full end-to-end LLM path after this deployment.
- No commit, push, PR, broad cleanup, or reset of unrelated uncommitted work was performed.

## 2026-11-15 Pakistan local — chat-first owner workspace rollout

### Product direction and workflow

- Replaced the dashboard's Overview-first landing experience with a chat-first owner workspace at `/`. The conversation is now the primary place to submit parent-orchestrated tasks and follow execution.
- Added a recent-conversation sidebar, New Conversation action, keyboard shortcut (`Ctrl/Cmd + K`), responsive mobile sidebar drawer, and a single natural-language task composer. New task creation from the dashboard is routed through `POST /api/tasks` with only the objective, so the parent orchestrator remains the intake point; the old separate task form and direct-worker assignment route have been removed from the UI.
- Converted the Tasks management view into a searchable conversation archive. It summarizes each root task and its delegation tree and opens the corresponding full chat. It is no longer a second task-creation surface.
- Preserved the existing Agents, Artifacts, Approvals, Web Research, Memory, Skills, Permissions, Credentials, and Activity/Audit screens under the collapsed Management & settings section. Existing owner approval, result verification, retry, artifact review, and file-claim release controls remain available and are also surfaced inline in a task conversation where applicable.
- Retained the existing KavachFlow palette, theme variables, Inter and Instrument Serif fonts, and overall visual language. Added responsive desktop/tablet/mobile layout and safe-area handling without replacing the design system.

### Full delegation transcript

- Added owner-authenticated `GET /api/tasks/{id}/conversation`. The endpoint requires a root task and returns its full descendant tree, all stored agent messages across both sender and recipient directions, task outputs, relevant audit events, approvals, merge proposals, and file claims.
- Added `Repository.ListAgentMessagesForTaskTree` for both in-memory and PostgreSQL stores. PostgreSQL uses a recursive task-tree query and returns messages in chronological order. The existing worker inbox API remains recipient-scoped; the owner transcript does not widen worker permissions.
- The API deliberately omits message nonce, signing key ID, and signature material. It exposes only the owner-facing message fields and persisted message content. The endpoint is protected by the existing owner session/authentication layer.
- The chat renders the user's task, parent task state, every delegated child task, stored parent-to-agent and agent-to-agent messages, saved outputs, owner approvals, merge proposals, file claims, and task-tree activity in a chronological timeline. It refreshes while the chat is visible and preserves the user's scroll/draft where possible. Model-internal reasoning is not presented as chat content; only persisted messages, task records, outputs, and audit events are shown.
- The full transcript is capped at 5,000 agent messages per task tree; the UI shows a truncation notice when that limit is reached.

### Implementation and regression coverage

- Added `internal/platform/task_conversation_test.go` to verify both directions of communication, chronological ordering, root-only requests, missing roots, empty transcripts, and context cancellation.
- Added API coverage for descendant tasks, agent-to-agent content, task outputs, signature-material omission, and rejection of unauthenticated access.
- Extended PostgreSQL delegation integration coverage to verify the recursive transcript includes both child-to-parent and parent-to-worker communication.
- Updated dashboard asset tests for the chat-first shell and added coverage for conversation history, task archive, chat composer, transcript components, polling, cache-busted assets, and responsive layout. The Tasks screen no longer contains the old task-creation form.
- Full `go test -count=1 ./...` — **PASS**; full `go test -race -count=1 ./...` — **PASS**; `go vet ./...` — **PASS**; `go build ./...` — **PASS**; `node --check internal/dashboard/app.js` — **PASS**; `git diff --check` — **PASS**.
- PostgreSQL integration suite — **PASS** against a fresh disposable PostgreSQL 16 `pg_virtualenv` cluster after creating an isolated `kavachflow_test_ci` database. The disposable cluster was cleaned up automatically. No production data was used as the integration fixture.
- Browser review used a temporary local mock-only server and representative synthetic task/message records. At mobile and desktop sizes, verified the chat transcript renders agent messages, delegated tasks, saved outputs, parent status, and composer; New Conversation opens a blank chat; conversation history restores the selected transcript; the mobile sidebar opens/closes; and the Tasks archive opens the full chat without a duplicate task form. Browser console reported no errors while the mock server was active. The mock server was stopped and its temporary files removed afterwards.

### Production deployment

- Deployed the API binary with embedded chat UI. SHA-256: `9f42a73275a5b29a59b8925684bf12c964da6e1232c4cb1866315617dbd0cceb`.
- Previous API binary retained at `/opt/kavachflow/kavachflow.pre-20261115-chat-workspace-v2` (SHA-256 `50a83e6bf57a06c38d61afe70f1e56df14a8db10ae0b9dfa8315faa9f19d85f5`). Earlier rollout backup also remains at `/opt/kavachflow/kavachflow.pre-20261115-chat-workspace`.
- Updated frontend asset query versions to `20261115-chat-workspace-v2` so clients request the new HTML/JS/CSS bundle.
- `kavachflow.service`, `kavachflow-agent-worker.service`, PostgreSQL, and Redis are all active. Production HTTPS `/`, `/healthz`, and `/readyz` returned HTTP 200. Unauthenticated access to `/api/tasks/{id}/conversation` returned HTTP 401, confirming the owner auth gate is enforced.
- No production database migration was required. The worker binary was not changed or restarted. Existing production tasks and messages were not edited, requeued, or completed by this deployment. No LLM task was submitted during UI verification.

### Remaining verification boundary

- The dashboard browser was signed out of the production owner account during this work. I did not bypass authentication or use owner credentials. Production browser review therefore verified the public sign-in shell and its responsive layout; authenticated chat interactions were tested against the isolated mock-only fixture, not production records.
- UI rendering of persisted collaboration data is implemented and tested, but this rollout does not prove a fresh live Gemini parent → specialist → agent-to-agent → correlated reply → requester resume → parent completion sequence. The earlier real collaboration smoke test documented above remains incomplete; do not call it passed or mutate its records. A new owner-authorized live task is still needed when you choose to run that model workflow.
- No commit, push, PR, broad cleanup, or reset/reversal of unrelated uncommitted work was performed.

## 2026-11-15 Pakistan local — chat transcript completeness and activity visibility

### Conversation data path

- Added bounded repository snapshots for root-task conversations: `TaskTree`, `AuditEventsForTaskTree`, and `TaskOutputsForTaskTree` are implemented for both in-memory and PostgreSQL stores.
- The owner conversation endpoint now loads only the selected root task and descendants. It uses a recursive task-tree query, a latest-message window in chronological order, a bounded tree-only audit window, and one latest active private output per task. This avoids scanning all audit history and issuing one output query per child on every chat refresh.
- The API reports task/message/event truncation explicitly. It returns the latest 5,000 messages and latest 5,000 activity events and the first 1,000 tasks, with visible transcript notes when a cap is reached.
- Conversation snapshots include both agent-message directions, latest specialist outputs, task lifecycle events, approvals, merge proposals and file claims. The owner endpoint omits message signatures, nonces and signing key IDs.

### Owner-visible execution timeline

- Added bounded, lease-checked audit events for successful and failed public web searches and page fetches. Activity summaries are normalized, length-bounded and scrubbed for bearer tokens, authorization headers, API keys, tokens, passwords and secrets; fetched page contents are not copied into the activity event.
- Added `skill.discovery.completed` and `skill.discovery.failed` audit events. Successful discovery records the query, candidate count and a bounded top-five candidate summary containing repository, skill path, immutable commit, license, stars and screening score. It does not copy untrusted `SKILL.md` body text into the audit log.
- Skill installation now records `skill.install.failed` as well as the existing pinned `skill.installed` record, so failures are visible in the conversation.
- Tool authorization events record the authorized tool name. The UI labels these as authorization decisions rather than claiming the tool completed; a successful or failed research result has its own event.
- The parent conversation card shows the parent model, call budget, allowed tools, memory scopes and approved installed skills available to it. The wording explicitly does not imply every available skill was used. Child task cards show the actual model, call budget, tools, memory scopes and only the installed/scan-passing skills assigned to that specialist.
- The timeline renders parent/child lease starts, GitHub skill discovery candidates, pinned skill installation, tool authorization/denial, successful/failed web search and page-open activity, signed agent messages, task outputs, current parent status and owner review controls. Model-internal reasoning is not exposed as transcript content.

### Regression coverage

- In-memory and API tests verify a root plus descendants, a correlated A→B→A request/reply exchange, chronological messages, skill discovery/install activity, latest output selection, rejection of non-root conversation requests, missing-root handling, truncation fields, unrelated-event isolation and omission of message signing material.
- Control-plane and agent-tool tests verify successful/failed research activity, live-lease enforcement, action allowlisting, bounded summaries and credential redaction.
- PostgreSQL integration coverage exercises the same recursive task tree, both message directions, tree-scoped events, unrelated-event exclusion and latest-output query against a disposable PostgreSQL 16 cluster.
- Full unit tests and full race tests passed before the last activity-failure/parent-setup refinements; focused affected-package tests pass after those refinements. A final full-suite/race/vet/build pass is required before release.

### Remaining boundary

- The conversation endpoint is owner-authenticated. The Playwright production browser was signed out during this pass; do not bypass authentication. A successful authenticated production UI run must be reported separately from signed-out shell/responsive checks and database-backed integration tests.
- The UI shows persisted task messages, audit activity and saved outputs, not hidden chain-of-thought or unpersisted model tokens. It can therefore show the complete recorded parent/specialist workflow without exposing private model reasoning.

### Final chat-timeline-v2 verification — 2026-11-15 Pakistan local

- Final small ordering refinement guarantees the owner's prompt renders before the parent runtime setup card when their timestamps are equal.
- Full `go test -count=1 ./...`, full `go test -race -count=1 ./...`, `go vet ./...`, `go build ./...`, `node --check internal/dashboard/app.js`, and `git diff --check` all passed after the final code change.
- The disposable loopback-only Playwright fixture exercised an authenticated synthetic conversation (no production credentials, sessions, tasks or database records). The rendered transcript showed the owner's task first; parent model/call budget/tools/memory scopes/approved-skill availability; parent execution start; GitHub skill discovery candidates; a pinned skill install; two delegated specialists with their model, tools, memory scopes, acceptance criteria and attached skills; research activity; a signed request and correlated reply; specialist output; and parent waiting status.
- The fixture test confirmed two message cards, two child task cards, discovery/install activity cards, the parent setup disclosure, and the multiline composer. Opening/closing parent and child configuration disclosures worked. New Conversation produced a blank conversation with a composer; selecting the history item restored the complete transcript and closed the mobile drawer.
- Playwright tested 320×740, 390×844, 508×900, 768×1024, 844×390 and 1440×900. Document scroll width equaled viewport width at every size; no horizontal overflow. At 390px, transcript/composer fit within the viewport. The mobile drawer opened to 310px with an active backdrop and closed when a conversation was selected. Multiline composer retained its value, expanded to fit text and enabled Send; the fixture was read-only, so no task was submitted.
- The loopback fixture was bound only to `127.0.0.1:8765`, then stopped and its three temporary `/tmp` files removed. No production task or DB state was changed by Playwright.
- Final API binary SHA-256: `8da3de9bbaeba650b9291d1851fcf8a1a78b382ffd234d44c1bb02fcc86355ef`.
- Final API rollback copy: `/opt/kavachflow/kavachflow.pre-chat-timeline-v2-20261115-094820`.
- Worker binary remains SHA-256 `85c704520093b28c3ab19e363d886459dcd341a4ae6feb4dd9923619c189b3d4`; it was not changed by the final UI-only cache-version rebuild. Its prior rollback copy remains `/opt/kavachflow/agent-worker.pre-chat-timeline-20261115-092730`.
- `kavachflow.service`, `kavachflow-agent-worker.service`, PostgreSQL and Redis are all active. Public `/healthz` and `/readyz` returned HTTP 200. Production HTTPS serves `/styles.css?v=20261115-chat-timeline-v2` and `/app.js?v=20261115-chat-timeline-v2`, both HTTP 200; Inter and Instrument Serif font assets also return HTTP 200.
- Production Playwright remains signed out. The live owner-authenticated chat and private task records were not opened or mutated. The owner sign-in gate remains intact; the signed-out production page has zero current console errors and 390px has no horizontal overflow. The rich transcript interaction evidence above is from the isolated synthetic fixture only.
- No new LLM task was submitted. No existing root/child task or acceptance state was changed. No commit, push, PR, broad cleanup, or reset of unrelated uncommitted work was performed.
