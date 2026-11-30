# KavachFlow

KavachFlow is an owner-controlled autonomous-agent platform. This repository now contains a runnable control plane, free Web Intelligence service, durable ADK Go runtime and Redis worker boundary. ADK Go v2 requires Go 1.26.10 or later; the local toolchain and worker image use that version.

## Current status

Implemented:

- Modular Go service using explicit constructor wiring.
- Embedded owner dashboard at `/`.
- Unauthenticated `GET /healthz` liveness and `/readyz` dependency readiness; `/api/overview`, `/api/agents`, `/api/tasks`, `/api/approvals`, `/api/memory`, `/api/skills`, `/api/permissions`, `/api/audit` and `/api/quota` require API authentication.
- Owner-only task verification at `POST /api/tasks/{id}/verification`. Tasks remain `awaiting_verification` until the owner accepts or rejects the result; dependencies are claim-gated and unblock only when every prerequisite is `completed`.
- Owner-token protected mutation routes for tasks, agents, approvals, memory, skills, permissions and the global kill switch.
- `POST /api/web/search`.
- `POST /api/web/fetch`.
- Exa hosted MCP search and fetch adapters.
- Optional Jina Search adapter when `JINA_API_KEY` is supplied.
- Optional Gemini Search grounding adapter, disabled unless explicitly enabled.
- Search-result snippets and fetched page passages are durably written to PostgreSQL with query/provider provenance and a locally computed passage hash. API reads use the shared repository, so evidence from workers is visible without an API restart.
- Evidence APIs: `GET /api/web/evidence?limit=50&offset=0` (maximum 100 rows), owner-only `POST /api/web/evidence` and `DELETE /api/web/evidence/{id}`. Evidence creation/deletion and their audit events commit atomically. Retention is opt-in: an owner-selected maximum age enables bounded, oldest-first deletion with one audit event per source in the same PostgreSQL transaction. Agent Browser is reported unavailable until a dedicated isolated browser worker is configured; merely installing its CLI does not enable page interaction.
- Jina Reader known-URL adapter.
- Default Web Intelligence provider egress pins resolved public IPs at dial time, disables ambient proxies/redirects, and permits only HTTPS on port 443; deployment firewall policy and upstream reader URL-fetch enforcement remain separate production checks.
- Agent Reach `doctor --json` capability adapter.
- Agent Browser health detection; interactive browser execution remains disabled until sandbox policy is configured.
- Default-deny permissions, exact expiring approvals, scoped memory with secret rejection, project quota ledger, audit events, dependency-aware task claims and owner-audited result verification. Signed, owner-bounded child-task delegation, durable child reports, parent resumption, bounded parallel worker execution, signed recipient-scoped parent/child messages, expiring shared-file claims and owner-reviewed artifact merges are implemented and locally integration-tested. An advisory independent verifier is implemented; owner-triggered verifier-only retries reuse saved output through the durable task outbox, are capped at three requests per task, and never rerun worker tools. Live Gemini validation and calibrated model evaluation remain open.
- URL validation including reserved IP ranges and DNS answers, blocked provider redirects, content-size limits and SHA-256 content hashes.
- Provider `Retry-After` delta-seconds/HTTP-date propagation through fallback, worker retry scheduling and API responses.
- Provider fallback behavior, API tests, race tests and security-focused unit tests.
- PostgreSQL repository adapter with default-deny row security, Redis Streams queue with consumer recovery, Docker Compose backing services, `SECURITY.md` and `RESEARCH_REVIEW.md`.
- Production PostgreSQL runtime-role validation; RLS policies use database role membership and do not trust a user-settable session variable.
- Redis-backed `agent-worker` process with consumer acknowledgement/recovery and an execution-gateway boundary.
- Global kill-switch and agent-revocation values now commit in PostgreSQL in the same transaction as their audit events. Redis restart/failover cannot clear those controls; missing policy rows deny execution. Redis remains the shared queue and quota service.
- PostgreSQL transactional task outbox with a retrying Redis Streams publisher, Redis task recovery, and an optional worker-integrated `sandbox_exec` ADK tool. It uses a dedicated rootless Docker daemon, digest-pinned allowlisted images, per-run bounded tmpfs workspaces, streaming input/output archives and immutable SHA-256 artifact objects. Containers have no network, a read-only root, built-in seccomp, no-new-privileges, zero capabilities, non-root execution and enforced cgroup limits. The tool is disabled by default and requires an explicit owner permission for the exact task resource. Local rootless-Docker integration and race tests pass; staging proof remains outstanding.
- PostgreSQL-backed shared kill/revocation state, Redis-backed quota counters, and bounded worker retries with a dead-letter stream.
- Owner username/password authentication with scrypt password hashes, Redis-backed opaque sessions, secure HttpOnly cookies, CSRF protection, cross-origin login rejection and per-client login throttling; plus encrypted local credential-vault primitive.
- Dashboard login uses the configured single-owner username/password and Redis-backed opaque sessions. Password hashes are scrypt-derived and are never sent to the browser. Browser mutations require a session-bound CSRF header; cookies are HttpOnly, SameSite Strict and Secure behind the configured HTTPS proxy. Login attempts are throttled per client address. Static CSS/JavaScript are served under a CSP that disallows inline code.

Production validation still remaining:

- Real PostgreSQL/Redis staging validation, migrations and restore drills. Task creation and its outbox intent commit together; Redis publication is retried and deduplicated by outbox ID, while worker task claims remain conditional.
- PostgreSQL migration/RLS/retention rollback and Redis queue/session/policy relay cases are covered by tagged integration tests and have passed against disposable local PostgreSQL 16 and Redis 7 instances. Redis AOF/HA durability and loss window must be selected and tested for the production RPO; the local Compose service enables AOF with Redis defaults.
- CI integration coverage for PostgreSQL migrations (including canonical emergency policy state), RLS role isolation, atomic task-result and task/outbox/audit transactions (including policy, evidence, permission, approval, agent, memory and skill rollback cases), and Redis consumer/idempotent-publish behavior is configured; the workflow still needs to run on the repository's GitHub remote. Actions are pinned to verified full commit SHAs, Dependabot updates workflow and Go dependencies, and CI runs the pinned Go vulnerability scanner.
- The connected VPS is not a designated staging host. Docker/Podman are unavailable; PostgreSQL 16 and Redis 7 were provisioned only as disposable loopback test services for local integration runs. This does not validate staging topology, high availability or production recovery. The root filesystem was 68% used (16 GB free) at the initial check.
- Password rotation, managed KMS/Secret Manager integration and external penetration testing.
- The password-session flow needs staging validation of rate limits, session expiry/revocation, Redis failover and password rotation.
- Evidence claim checks are exact case-insensitive substring checks, not semantic entailment verification; bulk project/agent deletion and a representative search-quality/citation benchmark remain open. Retention is disabled unless an explicit maximum age is configured; bounded deletion and audit-failure rollback passed against disposable PostgreSQL 16. Evidence-list requests are limited to 100 rows per page.
- Designated staging validation of rootless worker execution, delegated cgroup controllers, cleanup under daemon restart, artifact storage durability and network isolation. Interactive browser isolation remains disabled.
- Host file editing and host-terminal tools remain disabled. An optional `read_project_file` capability reads an exact owner-granted path from the configured project root, rejects symlinks and never mounts the project into the container. `sandbox_exec` remains a separate network-disabled disposable-container command tool; its output is returned as immutable artifact references. The authenticated owner has a cursor-paginated inventory of raw sandbox outputs and merge-proposal artifacts, with task/agent ownership persisted transactionally, hash-verified downloads, audited deletion and UTF-8 text previews from the Artifacts dashboard. Migration 018 adds bounded, audited reconciliation of old unregistered immutable objects, preserving referenced content and retrying interrupted deletion. Migration 019 adds durable, audited task/worktree ownership for detached Git worktrees. PostgreSQL ordinary/race integration passes locally. Worker edit handoff, owner diff/result API integration and staging validation remain pending.
- The parent orchestrator now receives its own ADK Go `SkillToolset` backed by the live approved-skill registry. It can list skills, load full `SKILL.md` instructions and read referenced resources; the registry is re-read on tool calls so a skill installed earlier in the same task becomes available without restarting. Only hash-verified, security-approved installed skills are exposed. The Go toolset does not execute skill scripts on the host. Parent-side skill loading and specialist-side loading are both covered by tests.
- Parent outputs saved while any child is non-terminal, or while a newly completed child report arrived after the current parent prompt was assembled, are deterministically prefixed `DRAFT — NOT A FINAL RESULT`. Pending child IDs/statuses are listed where applicable. The task remains `awaiting_children`; the marker is removed when a resumed run persists a result using the latest child reports.
- The worker runs bounded ADK tasks with durable sessions, gateway-bound tools and owner-configured per-worker capability limits. A distinct tool-free verifier runtime reviews task results against acceptance criteria and persists an advisory structured report with exact worker-output excerpts. Verifier errors or malformed responses result in `needs_owner`, and tasks remain awaiting owner accept/reject. The owner task view exposes criterion findings and evidence excerpts; an owner may queue up to three durable verifier-only retries, each operating on saved output with a bounded two-attempt model call and no worker tools. Retries and results are audited. Live Gemini verifier behavior and calibrated evaluation remain unverified. Signed child tasks are restricted by expiring Ed25519 manifests; parent/child result transitions and resume events are durable and audited. Parent/child messages are signed, bound to the active execution lease, restricted to participants in the same task tree, append-only in PostgreSQL, and readable only through the recipient's inbox tool. Message kinds (`coordination`, `result`, `blocker`, `review_request`, `request`, `reply`) are validated and signed; migration `021` adds reply correlation, one-reply-per-request enforcement and durable task handoff. A requester atomically checks for an early reply or transitions its task to `awaiting_message`; a matching reply atomically requeues it and inserts a `task.resume` outbox event. A request requires exactly one eligible recipient task in the same tree (`queued`, `running`, or durably waiting for an incoming request). Specialists can use `wait_agent_message` to atomically check for an unanswered request and park instead of polling or finishing with an empty inbox. A later request atomically queues that recipient, attaches the request ID as resume context, and inserts a recipient `task.resume` event. If a request arrives just before a queued task is claimed, the handler refreshes its task snapshot after claiming so the message is not lost. The next recipient execution verifies and receives the signed request as untrusted data. The stale recipient lease is invalidated by the queued state and claim-generation fence. The PostgreSQL backend serializes message creation, both wait modes, and child verification/failure transitions with a transaction-scoped advisory lock per task tree, then uses task-row locks for the state transition; the in-memory store lock provides equivalent serialization. Migration `022-durable-agent-inbox-wait` adds the recipient wait mode and least-privilege grant. Resume loads the exact correlated reply and verifies its signature before injecting it into the next agent prompt. A request is accepted only when its recipient has exactly one eligible queued, running, or inbox-waiting task in the same tree. Coordination can route to task-tree participants; result/blocker/review requests remain child-to-ancestor only. Messages remain untrusted even after signature verification. Result artifacts and review-criterion references are resolved against task-tree state. Message contents remain untrusted even after validation and signature verification. Failed/rejected dependencies become terminal and are surfaced in parent reports. Expiring shared-file claims and owner-reviewed artifact merges are implemented and locally tested; the authenticated owner can inspect and download registered raw sandbox outputs and proposed artifacts, and text-preview merge artifacts from the task view. Audited deletion, retryable tombstones and opt-in bounded artifact retention are implemented; legacy-object reconciliation and repository/worktree integration remain open. The worker process exits if its database, Gemini credentials or shared control state are unavailable.
- Gemini requests are checked against a shared Redis project ledger before dispatch. This is a local estimate/reservation, not Google's authoritative remaining-quota meter; configure limits from AI Studio and expect provider 429s to remain possible.
- Emergency policy state is read and changed through the shared PostgreSQL repository by both API and worker processes. Database errors deny execution; Redis is not authoritative for kill/revocation state.
- OpenTelemetry exporter/collector wiring.
- Paid providers or automatic billing; these remain prohibited by policy.

## Run locally

```bash
go test ./...
go test -race ./...
DATABASE_URL='postgres://...' go run ./cmd/migrate
go build -buildvcs=false -o bin/kavachflow ./cmd/kavachflow
KAVACHFLOW_PORT=8080 ./bin/kavachflow
```

For the containerized local stack, use `docker compose up --build`. It brings up
PostgreSQL, Redis, runs the schema/migrations, and serves the API only on loopback.
To enable the model worker, set `GEMINI_API_KEY` in the shell and use
`docker compose --profile agent up --build`; the worker exits instead of consuming
tasks if its required database or model credentials are missing. Compose credentials
are development-only. Do not expose this stack as a production deployment.

The service defaults to the anonymous Exa hosted MCP endpoint and Jina Reader. External calls occur only when a corresponding API endpoint is used. Provider health is exposed through `/api/capabilities`. The dashboard always uses username/password login and a Redis-backed opaque session when Redis is available. Non-browser development tests may use an explicitly configured development bearer token; the live dashboard does not use bearer tokens. HTTPS is terminated by the trusted Nginx proxy, and the API backend stays loopback-only.


## Optional isolated command execution

The `sandbox_exec` tool is **disabled by default**. It is registered by `agent-worker` only when all required settings are present and startup successfully verifies a dedicated rootless Docker daemon. Configure it with:

- `KAVACHFLOW_SANDBOX_IMAGE`: an already-pulled OCI image pinned by `@sha256:<64-hex-digest>`. The image must include `/bin/sh`, `tar` and `sleep`; the default integration image was Alpine. The runner uses `--pull=never` and never downloads images at execution time.
- `KAVACHFLOW_SANDBOX_DOCKER_HOST`: a `unix:///absolute/path` socket for a **dedicated rootless** Docker daemon using cgroup v2 with the systemd driver and Docker's built-in seccomp profile. The socket must be mounted and accessible to the worker when the worker runs in a container. Do not point this at a rootful Docker socket or expose a TCP daemon.
- `KAVACHFLOW_SANDBOX_ARTIFACT_ROOT`: an owner-managed persistent directory for immutable content-addressed artifact objects. Keep this storage separate from the workspace root and back it up according to the required retention policy.
- `KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_MAX_AGE`: optional explicit age after which unreferenced sandbox artifact objects may be deleted; for production with configured artifact storage, this policy is required. No retention is performed when unset outside production.
- `KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_INTERVAL`: optional cleanup interval; default `1h`, maximum `30d`, requires an explicit maximum age.
- `KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_BATCH`: optional bounded cleanup batch; default `250`, maximum `5000`, requires an explicit maximum age.
- `KAVACHFLOW_SANDBOX_WORKSPACE_ROOT`: optional host-side workspace staging directory; default `/tmp/kavachflow/workspaces`.
- `KAVACHFLOW_SANDBOX_WORKSPACE_BYTES`: optional tmpfs/workspace cap; default `67108864` (64 MiB), maximum `536870912` (512 MiB). It cannot exceed the container memory limit.
- `KAVACHFLOW_SANDBOX_ARTIFACT_BYTES`: optional aggregate exported-artifact cap; default `33554432` (32 MiB), maximum `1073741824` (1 GiB).
- `KAVACHFLOW_SANDBOX_ARTIFACT_FILES`: optional maximum exported files; default `50`, maximum `1000`.
- `KAVACHFLOW_SANDBOX_TIMEOUT`: optional command timeout; default `5m`, maximum `30m`.
- `KAVACHFLOW_SANDBOX_DOCKER_BINARY`: optional Docker CLI path; default `docker`.
- `KAVACHFLOW_PROJECT_ROOT`: optional owner-selected project directory, required together with `KAVACHFLOW_SANDBOX_ARTIFACT_ROOT` to expose the read-only `read_project_file` worker tool. The tool requires an explicit owner permission for each exact `project:<relative-path>` resource. Reads are UTF-8, regular-file-only, reject symlinks and common credential-file names, reject detected credential assignments, default to 256 KiB and have a hard 1 MiB cap. The worker reads through a rooted filesystem API; project files are never mounted in the sandbox container.
- The constrained Git worktree manager validates the configured repository, creates detached per-task worktrees under a separate private root, persists task/worktree ownership through migration 019, and reports bounded tracked/untracked diffs. It does not expose arbitrary Git commands or branch pushes. Agent editing and owner-reviewed diff/result handoff remain under development.
- Configure `KAVACHFLOW_GIT_WORKTREE_ROOT` together with `KAVACHFLOW_PROJECT_ROOT` to enable the owner-gated `create_task_worktree` and `inspect_task_worktree_diff` worker tools. `KAVACHFLOW_GIT_MAX_DIFF_BYTES` defaults to 4 MiB and is capped at 64 MiB. Worktrees are detached and task-scoped; no branch creation, push, remote access or arbitrary Git command is available. Worktree records are durable and audited; only lifecycle status/timestamps are mutable by the runtime role.

The runner creates a unique workspace for each invocation, streams files into a size-limited container tmpfs (no host workspace bind mount), streams the result archive back through path/type/size checks, stores immutable SHA-256 objects, and removes the container even after cancellation. Stdout and stderr are each capped at 1 MiB. Container network access is disabled. The tool remains default-deny: an owner must explicitly grant `sandbox_exec` / `execute` for the exact `task:<task-id>` resource. An approval-required permission is not silently approved.

The returned artifact references identify the stored objects by hash, name and size. The authenticated owner can browse a cursor-paginated inventory of registered raw sandbox outputs and merge-proposal artifacts, and download content only after hash verification and an audit write. Raw outputs can be deleted through the owner API/dashboard; deletion is blocked while a merge proposal references the object. Deletion first records an audited tombstone, verifies and removes the content-addressed file, and then records completion. Interrupted deletes remain hidden from downloads and visible for owner retry. Worker publication/verification/registration and API deletion/read operations share a filesystem lock under `.kavachflow-locks`; worker and API processes must see the same artifact volume, and that filesystem must provide cross-process `flock` semantics. An optional bounded retention loop uses the same workflow and skips proposal-referenced objects. Merge-proposal artifacts can be text-previewed; previews are limited to valid UTF-8 text below 256 KiB and inserted as DOM text. Reconciliation for older unregistered objects and Git worktree/branch handoff remain open. `read_project_file` can expose only individually granted files from the configured project root; it is read-only and does not mount that directory into the sandbox. This facility is not a host shell and does not permit arbitrary host filesystem access.

## API examples

```bash
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/api/capabilities
curl -X POST http://127.0.0.1:8080/api/web/search \
  -H 'Content-Type: application/json' \
  -d '{"query":"Go agent orchestration frameworks","max_results":5}'
curl -X POST http://127.0.0.1:8080/api/web/fetch \
  -H 'Content-Type: application/json' \
  -d '{"url":"https://go.dev/doc/"}'
curl -X POST http://127.0.0.1:8080/api/tasks \
  -H 'Authorization: Bearer dev-owner-token' -H 'Content-Type: application/json' \
  -d '{"objective":"research Go agent runtimes"}'
curl -X POST http://127.0.0.1:8080/api/tasks/TASK_ID/verification \
  -H 'Authorization: Bearer dev-owner-token' -H 'Content-Type: application/json' \
  -d '{"decision":"accept","note":"Reviewed acceptance criteria and evidence."}'
```


### Dedicated worker service

The API service does not execute tasks by itself. Install the worker binary and the dedicated unit template in `deploy/systemd/kavachflow-agent-worker.service` when the worker prerequisites are ready. The unit reads shared database/Redis configuration from `/etc/kavachflow/kavachflow.env` and worker-only secrets from `/etc/kavachflow/agent-worker.env`. The worker-only file must provide `GEMINI_API_KEY`, `GH_TOKEN`, and a stable `KAVACHFLOW_AGENT_MANIFEST_SIGNING_KEY`. Set `KAVACHFLOW_AGENT_MODEL=gemini-3.5-flash-lite`; this release refuses to start the parent runtime under another model. Set Google Search grounding switches in the shared API environment only after verifying the 2.5 free-tier entitlement. Do not copy root's GitHub CLI credentials into the service; the `kavachflow` user must have its own token. Keep the file readable only by root/systemd (for example, mode `0600`, owner `root:root`).

Build and provision explicitly:

```sh
go build -buildvcs=false -o /opt/kavachflow/agent-worker ./cmd/agent-worker
install -o root -g root -m 0644 deploy/systemd/kavachflow-agent-worker.service /etc/systemd/system/kavachflow-agent-worker.service
systemctl daemon-reload
systemctl enable --now kavachflow-agent-worker.service
```

Do not enable this unit until the worker-only secret file exists, the PostgreSQL migrations have been applied, and GitHub CLI access works as `kavachflow`. Agent Skills are stored beneath `/var/lib/kavachflow/skills`; the unit grants write access only beneath `/var/lib/kavachflow`.


## Configuration

- `KAVACHFLOW_PORT`: HTTP port, default `8080`.
- `KAVACHFLOW_EXA_MCP_URL`: Exa MCP endpoint, default `https://mcp.exa.ai/mcp`.
- `KAVACHFLOW_JINA_READER_URL`: Jina Reader base URL, default `https://r.jina.ai/`.
- `JINA_API_KEY`: optional; improves Jina Reader limits but is not required.
- `KAVACHFLOW_GEMINI_SEARCH_ENABLED`: set to `true` only after testing Google Search grounding against the actual Gemini API project.
- `KAVACHFLOW_GEMINI_SEARCH_FREE_TIER_CONFIRMED`: set to `true` only after confirming in AI Studio that this project has the 2.5 Standard free-tier Search entitlement. The adapter refuses to use other model families for a claimed-free configuration.
- `GEMINI_API_KEY`: optional Gemini key for the explicitly enabled grounding adapter.
- `KAVACHFLOW_GEMINI_SEARCH_MODELS`: optional comma-separated fallback order, default `gemini-2.5-flash-lite,gemini-2.5-flash`. Both 2.5 models share the Google Search free-tier allowance (500 RPD). `KAVACHFLOW_GEMINI_SEARCH_MODEL` remains a single-model override. Google currently limits 2.5 model access for new projects, so this route may be unavailable on projects that have not previously used 2.5; when that happens, search falls back to Jina/Exa. Gemini 3.5 Flash-Lite supports Search grounding, but Google marks it unavailable on the 3.x free tier; it must not be used for a free-only Search route.
- `KAVACHFLOW_GEMINI_SEARCH_RPM` and `KAVACHFLOW_GEMINI_SEARCH_RPD`: local guardrails; default 10 RPM and 50 provider attempts/day, hard-capped at 10 RPM and 100 attempts/day to leave margin for Google Search's one-or-more underlying queries per grounded prompt. This local limit is conservative, not Google's billing meter.
- `GH_TOKEN`: worker-only GitHub CLI credential used to search public `SKILL.md` code and read repository metadata. Provide a dedicated, least-privilege token to the worker service account; the worker does not reuse `/root/.config/gh` and the installer strips GitHub tokens/credential helpers from its public `git clone` subprocess environment.
- `KAVACHFLOW_SKILLS_ROOT`: persistent Agent Skills install root, default `/var/lib/kavachflow/skills`.
- `KAVACHFLOW_OWNER_USERNAME`: required single-owner login username.
- `KAVACHFLOW_OWNER_PASSWORD_HASH`: required scrypt password hash (`scrypt$N$r$p$salt$derived-key`); never store a plaintext password in the environment file. Use a new unique password with a strong entropy and rotate it regularly.
- `KAVACHFLOW_SECURE_COOKIES`: set to `true` when HTTPS is terminated by a trusted reverse proxy and the backend runs in development mode; production mode enables secure cookies automatically.
- `KAVACHFLOW_OWNER_TOKEN`: optional development-only bearer token for automated local tests; never configure it on an exposed deployment.
- The owner dashboard includes an API Keys tab with add/list/delete controls. Keys are masked in responses and held encrypted in the running process; this development vault is cleared on restart and is not yet the production KMS/Secret Manager integration. The worker still requires `GEMINI_API_KEY` or `GOOGLE_API_KEY` at startup.
- `KAVACHFLOW_PUBLIC_ORIGIN`: required; exact HTTPS origin with no path, used to reject cross-origin password-login requests.
- `DATABASE_URL`: optional locally; when set, the service uses the PostgreSQL repository adapter. In production, the login must have no superuser, `BYPASSRLS`, `CREATEROLE`, `CREATEDB`, or replication attribute; it must inherit `kavachflow_runtime`, must not inherit `kavachflow_migrator`, and cannot create schemas or own app tables. Startup enforces these checks.
- `MIGRATOR_DATABASE_URL`: optional separate migration-only connection for `cmd/migrate`. Before first production migration, a database administrator runs `infrastructure/database/roles.sql`, grants `kavachflow_runtime` to API/worker logins, and grants `kavachflow_migrator` to the migration login. The migration login owns schema objects; keep this credential only in the migration job.
- `KAVACHFLOW_DATABASE_DIR`: migration root for `cmd/migrate`, default `infrastructure/database`.
- Migration `015-adk-durable-sessions.sql` provisions the four PostgreSQL tables used by the pinned ADK Go durable session service and grants the runtime role data access. Application startup no longer invokes GORM `AutoMigrate` with restricted runtime credentials. Review and add any ADK session schema changes to a versioned migration before upgrading the pinned ADK release.
- `KAVACHFLOW_REDIS_ADDR`: required in production for the worker stream, for example `redis:6379`.
- `KAVACHFLOW_ENV`: `development` by default; production requires owner password authentication, PostgreSQL, Redis and TLS (local or explicitly terminated by a trusted loopback-only reverse proxy).
- `KAVACHFLOW_BIND_ADDR`: `127.0.0.1` by default.
- `KAVACHFLOW_ALLOW_INSECURE_EXTERNAL_BIND`: development-only escape hatch for an explicitly isolated test; never use it on an exposed host.
- `KAVACHFLOW_TLS_CERT_FILE` / `KAVACHFLOW_TLS_KEY_FILE`: configure together when the KavachFlow process terminates TLS itself. For a trusted reverse proxy that terminates HTTPS, set `KAVACHFLOW_TLS_TERMINATED=true` and keep `KAVACHFLOW_BIND_ADDR` loopback-only; the service refuses this mode on a public bind or when local TLS files are also configured.
- `KAVACHFLOW_GEMINI_PROJECT`: quota ledger name, default `development`.
- `KAVACHFLOW_GEMINI_RPM`, `KAVACHFLOW_GEMINI_TPM`, `KAVACHFLOW_GEMINI_RPD`: local project-ledger limits; defaults are deliberately conservative (10 RPM, 100000 estimated input tokens/minute, 100 requests/day) and should be set to the current model/project allowance.
- `KAVACHFLOW_AGENT_REACH_BINARY`: Agent Reach executable, default `agent-reach`.
- `KAVACHFLOW_AGENT_BROWSER_BINARY`: Agent Browser executable, default `agent-browser`.
- `KAVACHFLOW_AGENT_MODEL`: parent orchestrator and default worker model, default `gemini-3.5-flash-lite`.
- `KAVACHFLOW_ALLOWED_WORKER_MODELS`: comma-separated deployment allowlist for owner-created worker profiles. The primary `KAVACHFLOW_AGENT_MODEL` is always included. An owner profile outside this allowlist cannot execute or receive a delegated task. All worker models share the configured Google project quota ledger; no cross-project quota rotation is performed.
- Owner-created workers can set `model`, `instructions` (up to 4000 bytes) and `max_llm_calls` (default 8, maximum 20). Runtime instructions are added beneath the platform safety prompt; tools remain bounded by the worker profile, signed manifest, execution lease and gateway. The manifest model and call budget must fit the owner profile.
- `KAVACHFLOW_VERIFIER_MODEL`: model for the separate, tool-free verification runtime; defaults to `KAVACHFLOW_AGENT_MODEL`. Live Gemini verifier behavior has not yet been validated.
- `KAVACHFLOW_AGENT_MANIFEST_SIGNING_KEY`: required for autonomous task delegation; base64-encoded Ed25519 seed (32 bytes) or private key (64 bytes). Delegation and signed agent messaging are not registered without a stable owner-managed key. `delegate_task`, `send_agent_message`, `read_agent_messages`, `wait_agent_reply` and `wait_agent_message` still require explicit owner permissions scoped to the task or recipient. Treat the key as a deployment secret; do not generate an ephemeral key on each restart. Message signatures prove sender attribution and integrity, not that message content is true.
- `KAVACHFLOW_MAX_LLM_CALLS`: ADK model calls per task, default `8`, hard range `1`–`20`.
- `KAVACHFLOW_SANDBOX_IMAGE`, `KAVACHFLOW_SANDBOX_DOCKER_HOST` and `KAVACHFLOW_SANDBOX_ARTIFACT_ROOT`: all three are required to opt the worker into sandbox execution; see [Optional isolated command execution](#optional-isolated-command-execution).
- `KAVACHFLOW_SANDBOX_DOCKER_BINARY`, `KAVACHFLOW_SANDBOX_WORKSPACE_ROOT`, `KAVACHFLOW_SANDBOX_WORKSPACE_BYTES`, `KAVACHFLOW_SANDBOX_ARTIFACT_BYTES`, `KAVACHFLOW_SANDBOX_ARTIFACT_FILES` and `KAVACHFLOW_SANDBOX_TIMEOUT`: optional sandbox configuration and bounded resource limits.
- `KAVACHFLOW_ADK_APP_NAME`: durable ADK session application name, default `kavachflow`.
- `GEMINI_API_KEY` or `GOOGLE_API_KEY`: required for a production ADK worker.
- `KAVACHFLOW_WORKER_CONCURRENCY`: worker event concurrency, default `4`, allowed range `1..8`; consumed and recovered batches use the same bounded pool.
- Migration `012-signed-agent-messages.sql` creates the append-only message store; `014-typed-agent-messages.sql` adds signed message kinds. The runtime database role can `SELECT` and `INSERT` messages, but cannot update or delete them. Only messages addressed to the current agent and within its current task tree are returned by the messaging tool.
- `KAVACHFLOW_WORKER_MAX_ATTEMPTS`: Redis delivery attempts before a task is marked `failed` and the event is dead-lettered, default `5`, hard range `1`–`20`. If dead-letter handoff fails after the database transition, the pending event retries the handoff.
- `KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE`: explicitly selected maximum age for retained web evidence (for example `720h`). Required in production; when unset in development, retention stays disabled. There is no default deletion age.
- `KAVACHFLOW_EVIDENCE_RETENTION_INTERVAL`: optional cleanup interval, default `1h`, maximum `720h`.
- `KAVACHFLOW_EVIDENCE_RETENTION_BATCH`: optional maximum records per cleanup batch, default `250`, allowed range `1..5000`.

Retrieved web content is untrusted and cannot authorize tools. Review `SECURITY.md` and `RESEARCH_REVIEW.md` before deploying outside localhost.

For PostgreSQL and Redis integration checks, set `KAVACHFLOW_TEST_DATABASE_URL` to a disposable
database whose name contains `test` or `ci`, and set `KAVACHFLOW_REDIS_ADDR`; then run
`make test-integration`. The PostgreSQL test creates role fixtures and schema data. Integration tests skip missing
services for local development; CI sets `KAVACHFLOW_REQUIRE_INTEGRATION=1` so missing services
fail the job. Run `make vulncheck` for the pinned Go vulnerability scan used in CI.
