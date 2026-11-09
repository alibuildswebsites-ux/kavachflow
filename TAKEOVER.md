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
| 1 | Execution isolation | **Tested locally** | Bounded task workspaces, immutable artifact export, optional default-deny `sandbox_exec` worker integration and live rootless-Docker isolation tests pass. Staging validation and user-facing artifact retrieval remain outstanding. |
| 2 | Parent orchestrator and subagents | **In progress** | Dependency-aware claims and owner-audited task verification are implemented/tested locally. Signed delegation manifests, child-task dispatch/aggregation, controlled communication, parallel scheduling and conflict/independent-verifier workflows remain. |
| 3 | Owner dashboard | Not started | Embedded owner view and some approval/control improvements exist. Exit: complete owner management workflows and real-time task/approval/system updates. |
| 4 | Web intelligence | Not started | Exa/Jina/Gemini adapters and health integrations exist. Exit: real Agent Reach adapter, isolated browser, 50-query benchmark, quality-aware fallback and network-boundary SSRF/DNS-rebinding validation. |
| 5 | Skills and memory | Not started | Basic registry/scanner and scoped persistent memory exist. Exit: discovery, immutable pinning, deep scanning/sandbox evaluation, memory proposal/validation/versioning, poisoning and deletion tests. |
| 6 | Credentials and quota | Not started | Encrypted local vault and shared estimated quota reservations exist. Exit: managed key protection, owner key-management workflows, provider reconciliation and tested 429/retry behavior. |
| 7 | Production infrastructure | Not started | Compose, migrations, CI configuration and security headers exist. Exit: CI/staging execution, RLS proof, HA/recovery/backup drills, observability, independent security tests and signed release/deployment pipeline. |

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
9. Artifact storage and hashes are implemented, but an owner-facing artifact download endpoint/dashboard workflow and project repository/worktree integration are not part of this priority slice. The tool returns immutable references only. Host filesystem and host terminal tools remain disabled.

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
- **Not validated:** designated staging topology, external egress controls outside the container network namespace, daemon restart during active execution, artifact retention/retrieval UX, or production durability/backup policy.

## Priority 2 — Parent orchestration and subagents (foundation)

**Status:** In progress. The dependency/verification foundation is implemented and tested locally; full subagent delegation is not yet implemented.

### Implemented foundation

1. A task claim is now refused until all declared prerequisite tasks exist and have status `completed`. The gate is checked before execution and atomically in the repository claim operation, including PostgreSQL's `UPDATE ... WHERE NOT EXISTS` predicate. `awaiting_verification` and `rejected` prerequisites do not unblock downstream work.
2. The owner can accept or reject a task result through `POST /api/tasks/{id}/verification` with `decision` (`accept` or `reject`) and an optional note of at most 1000 bytes. Only an owner-authenticated request can invoke this route.
3. Verification is one-time and state-bound: only `awaiting_verification` tasks may transition to `completed` or `rejected`. The status change and `task.verified` audit event commit atomically. Audit failure leaves the task pending verification; repeated or out-of-state decisions return a conflict.
4. Workers classify unfinished dependencies as a recoverable queue condition (`ErrDependenciesPending`) and leave the Redis event pending; they do not consume the task's retry budget or dead-letter it just because a prerequisite has not yet been accepted.
5. Nil Go dependency slices are persisted as JSON `[]`, not JSON `null`. Migration `009-task-dependency-arrays.sql` repairs existing non-array values and adds a check constraint; worker schema readiness requires this migration before it accepts work.

### Still required for full Priority 2

- Persisted parent-child task linkage and a durable child completion/resume workflow for parent tasks.
- Ed25519-signed, expiring execution manifests bound to agent/task/tool/memory/model/budget fields; manifest verification before a child run and tool filtering at each gateway-bound handler.
- Delegation through a parent-only, default-deny ADK tool. Child agents must be owner-created/activated and may receive only owner-granted permissions; parent permissions must never be inherited.
- Controlled, durable agent messages with sender/recipient/task/nonce/integrity metadata and strict role authorization.
- Bounded parallel scheduling, distinct workspaces, expiring file ownership claims, overlapping-edit detection and reviewer-controlled merge flow.
- Independent verification and parent aggregation of accepted child outputs; model-written claims alone are not proof.

### Current verification (2026-11-09)

- TDD red phases were observed for dependency gating, owner verification, and worker pending-dependency classification before implementation.
- Unit tests for missing/canceled dependency checks, blocked claims, owner accept/reject, duplicate verification, and rejection not unblocking children: **PASS**.
- API tests for owner-only verification, invalid decisions, note limits, and unblocking a child only after acceptance: **PASS**.
- Worker tests prove a child is not invoked while a parent is running or awaiting verification; after owner acceptance it proceeds: **PASS**.
- PostgreSQL 16 tagged integration test on a fresh database verifies restricted runtime-role dependency gating, claim prevention until acceptance, audit-write rollback, and child claim after acceptance: **PASS**.
- Full `go build -p 1 -buildvcs=false ./...`, `go vet -p 1 ./...`, `go test -count=1 -p 1 ./...`, `go test -race -count=1 -p 1 ./...`, tagged integration, and race-enabled tagged integration suites: **PASS**. Both tagged suites used separate fresh PostgreSQL 16 databases, Redis 7 and the dedicated rootless Docker daemon; no service-backed integration cases were skipped.
- `go mod tidy -diff`, Go formatting, JavaScript syntax (`node --check internal/dashboard/app.js`) and `git diff --check`: **PASS**.

## Change log

| Date | Priority | Change | Files touched | Verification |
|---|---|---|---|---|
| 2026-11-09 | Step 0 | Created takeover tracker after reading the Codex session and capturing the current repository baseline. | `TAKEOVER.md` | Baseline build, vet and default test suite passed before this file was created. |
| 2026-11-09 | Priority 0 implementation | Implemented bounded owner-configured retention and test-first unit/integration coverage; initial code commit `66e68a1`. | `cmd/kavachflow/main.go`, `cmd/kavachflow/retention_config.go`, `cmd/kavachflow/retention_config_test.go`, `internal/evidence/registry.go`, `internal/evidence/retention.go`, `internal/evidence/retention_test.go`, `internal/platform/evidence_retention.go`, `internal/platform/retention_test.go`, `internal/platform/postgres_integration_test.go`, `internal/platform/postgres_retention_integration_test.go`, `README.md`, `plan.md`, `RESEARCH_REVIEW.md` | Local unit/build/vet/race checks passed. PostgreSQL integration initially unavailable; later provisioned disposable services. |
| 2026-11-09 | Priority 0 live integration fixes | Fixed invalid table-wise RLS DDL in `schema.sql` and `002-hardening.sql`; added narrow row-lock privilege migration `008-evidence-retention.sql`; validated all PostgreSQL and Redis integration cases on real local services. | `infrastructure/database/schema.sql`, `infrastructure/database/migrations/002-hardening.sql`, `infrastructure/database/migrations/008-evidence-retention.sql`, `TAKEOVER.md`, `README.md`, `plan.md`, `RESEARCH_REVIEW.md` | `go test -count=1 -p 1 -tags=integration -v ./...` **PASS** against fresh PostgreSQL 16 database and Redis 7; no integration skips. Full build, vet, default tests, race tests, and tagged integration race suite passed before commit. |
| 2026-11-09 | Priority 1 execution isolation | Added bounded per-run workspaces, validated tar artifact export, content-addressed immutable objects, a no-network rootless Docker runner, owner-authorized `sandbox_exec`, opt-in worker wiring and live integration coverage. Disabled the legacy unbounded bind-mount runner. | `internal/sandbox/workspace.go`, `internal/sandbox/workspace_test.go`, `internal/sandbox/runner.go`, `internal/sandbox/runner_test.go`, `internal/sandbox/runner_integration_test.go`, `internal/agenttools/sandbox_exec.go`, `internal/agenttools/sandbox_exec_test.go`, `internal/agenttools/sandbox_exec_integration_test.go`, `internal/agenttools/lease_context.go`, `internal/agenttools/lease_context_test.go`, `internal/worker/handler.go`, `cmd/agent-worker/main.go`, `cmd/agent-worker/sandbox_config.go`, `cmd/agent-worker/sandbox_config_test.go`, `cmd/agent-worker/sandbox_config_integration_test.go`, `README.md`, `TAKEOVER.md` | Full build, vet, unit, unit-race, tagged integration and tagged integration-race suites **PASS** on fresh PostgreSQL 16 databases, Redis 7 and a dedicated rootless Docker daemon. `go mod tidy -diff`, JS syntax, gofmt and `git diff --check` **PASS**. No staging validation claimed. |
| 2026-11-09 | Priority 2 foundation | Added dependency-aware task claims, owner-only audited accept/reject verification, worker pending-dependency recovery and migration `009-task-dependency-arrays.sql`. Full signed delegation/manifests/communication/parallelism remain open. | `internal/platform/repository.go`, `internal/platform/store.go`, `internal/platform/postgres.go`, `internal/platform/task_orchestration_test.go`, `internal/platform/postgres_integration_test.go`, `internal/worker/handler.go`, `internal/worker/handler_test.go`, `cmd/agent-worker/main.go`, `internal/api/api.go`, `internal/api/api_test.go`, `infrastructure/database/schema.sql`, `infrastructure/database/migrations/009-task-dependency-arrays.sql`, `README.md`, `TAKEOVER.md` | Targeted unit tests and fresh-PostgreSQL tagged integration test **PASS**. Full repository gates still pending. |
