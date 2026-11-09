# KavachFlow feature research and implementation review

Research reviewed: 2026-11-09. Sources are official documentation where available.

## Web intelligence

- Exa's hosted MCP is the primary anonymous general-search candidate; it is rate-limited
  and must be health-checked rather than assumed available.
- Jina Reader is a known-URL extractor. Jina Search requires an explicitly configured key,
  so it is not required by the base installation.
- Agent Reach is a capability router and its individual channels must be checked.
- Agent Browser is browser automation, not a search index; the adapter is intentionally
  disabled until its isolated worker policy is configured.
- Gemini Search grounding is optional and model/tier dependent; no free entitlement is
  assumed for the primary model.

## Control plane and security

PostgreSQL row-level security is default-deny when enabled without applicable policies.
Redis Streams provide replay, consumer groups, acknowledgement and abandoned-message
recovery. Docker rootless mode and seccomp are required for the execution plane. OWASP's
agent guidance supports treating retrieved content as untrusted and enforcing tool policy
outside the model.

## Implemented review checklist

| Feature | Local implementation | Review result |
|---|---|---|
| Owner/API access | OIDC/JWKS verifier, authorization-code flow with PKCE/state/nonce, allowlisted subjects, Redis-backed opaque sessions, HttpOnly/SameSite cookies, session-bound CSRF checks and configurable MFA claim enforcement; localhost/TLS gates and strict external-asset CSP | Local mock-provider and CSRF tests pass. Sessions are rejected after owner allowlist or MFA-claim policy changes. Successful session creation is not exposed until its audit write succeeds; logout revokes the session and records the result. Configure the actual IdP's callback and MFA claim; validate key rotation, TLS termination, Redis outage/failover and logout against staging. API bearer-token access remains available for non-browser clients and receives the same subject/MFA checks. |
| Default-deny permissions | Policy engine plus central execution gateway | Permission mutation and its audit event now commit atomically in PostgreSQL and the local store. Lease creation and allowed tool authorization fail closed when audit persistence is unavailable; the runtime integration suite includes rollback when audit insertion is denied. All production tools must still use the gateway. |
| Approvals | Exact fingerprint, policy version, expiry; create, decision, expiry and one-time consumption pair with audit records in repository transactions | Local policy tests pass; PostgreSQL concurrent-consumption and audit-failure rollback cases are included but live database execution remains |
| Memory | Validated scopes, provenance fields, secret-pattern rejection, deletion | API scope boundary implemented; worker actor-context and derived-index deletion remain |
| Quota | Redis atomic shared counters for web providers and Gemini model requests; SDK retries disabled so queue retries remain visible | Pre-dispatch estimated reservations are shared; authoritative reconciliation, staging limits and live 429 behavior remain |
| Worker graph | Dependencies, ready queue, conflict detection, manifests | Pass for deterministic local coordination |
| Web search | Exa/Jina adapters plus gateway-bound ADK `search_web` and `open_url` tools; reserved IP/DNS filtering and no-follow provider HTTP clients | Local URL boundary tested; external-provider DNS rebinding/egress controls, live availability and quality benchmark remain staging work |
| Audit | Append-only PostgreSQL records; emergency policy state and audit changes share one PostgreSQL transaction | Task creation, worker result memory/status, evidence mutations (including retention), permissions, approvals, owner agent/memory/skill writes, global kill-switch changes and agent revocations pair state with audit transactionally. Missing policy rows or repository errors deny execution. Remaining worker/gateway activity events need durable treatment; verify policy rollback and database recovery in staging. |
| Dashboard | Embedded owner view with OIDC authorization-code login, PKCE, Redis-backed opaque sessions, `HttpOnly` cookies and session-bound CSRF checks; no browser bearer-token field | Local mock-provider/session coverage passes. Full authenticated CRUD, routing and SSE remain |
| Persistence | pgx PostgreSQL repository selected by `DATABASE_URL`; separate migration credential supported; task result/state and task creation/outbox/audit commit atomically; production startup rejects superuser/BYPASSRLS runtime logins | Local outbox rollback/pending/published coverage added; CI and staging must exercise role bootstrap, migration ownership, RLS and restore drills |
| Worker queue | ADK Go v2 durable-session handler, PostgreSQL transactional outbox, outbox-ID Redis publication deduplication, Streams consume/ack/recovery, atomic task claims, exponential idle backoff, Gemini `RetryInfo` and HTTP `Retry-After` delays, bounded dead-letter handoff | Redis integration/failover tests, signed manifests and independent verification remain |
| Authentication | OIDC issuer/audience, HTTPS JWKS with bounded responses, RS256 ID-token validation, authorization-code PKCE, one-time state and nonce, owner-subject allowlist, Redis sessions and CSRF-protected cookies | Mock-provider coverage passes; production still requires provider-specific MFA claim, callback, key rotation, HTTPS proxy and Redis failover validation |
| Evidence | Search snippets and fetched passages persist to PostgreSQL with query/provider/retrieval provenance and a locally computed passage SHA-256; API reads query the shared repository so worker writes are visible cross-process; list API is bounded to 100 records per page; owner create/delete and opt-in bounded retention pair mutations with audit events transactionally | Local repository/scheduler tests pass; a tagged PostgreSQL test covers bounded retention and rollback on audit failure and passed against disposable PostgreSQL 16; claim check is substring matching only; bulk deletion and benchmark-based citation evaluation remain |
| Skills | Content hashing and dangerous-script pattern scan | Dependency/SAST scanning and isolated execution remain |
| Sandbox | Validated no-network/read-only/no-new-privileges/drop-capabilities/non-root policy and argv-based Docker runner | Production worker execution is not yet wired to the runner; rootless Docker, seccomp profile, egress proxy and live escape tests remain |

## Production gate verdict

The code is locally testable and the control-plane boundaries are substantially stronger,
but the repository is **not yet production-ready**. Production deployment must remain blocked
until the following are exercised in a real staging environment: PostgreSQL migrations and
restore/PITR, Redis failover and retry/dead-letter behavior, an OIDC provider with MFA and
subject allowlisting, rootless Docker plus seccomp and egress controls, the bounded ADK worker
and its gateway tools, and independent SSRF/sandbox/approval/memory security tests. The current
worker only performs bounded model-assisted research and stores output for independent
verification; it does not execute file, terminal or deployment side effects. Redis quota counts
are estimates and do not supersede the provider's rate-limit responses.

## November 9 production-readiness review addendum

The Approvals dashboard now displays the agent and task, requested tool and operation, risk,
preview, target resources, expiration, policy version, action fingerprint and exact JSON arguments before an owner acts. Approval
requires an explicit confirmation, and “Request changes” submits a note while preserving the
unapproved state. Server-side fingerprint and one-time-consumption checks remain authoritative;
the browser confirmation is a review aid, not an authorization boundary. `node --check` and the
dashboard, API and control-plane race tests pass locally.

The Overview now reflects the persisted global kill-switch state and offers the corresponding
activate or resume action with a confirmation appropriate to that transition. Backend policy
state remains authoritative and fails closed if its repository cannot be read.

The repository review identified an emergency policy durability issue and changed the local
implementation before staging:

- **Emergency policy state is now PostgreSQL-authoritative in the local implementation.**
  Migration `007-canonical-policy-state` adds PostgreSQL rows for the global kill switch and
  agent revocations; state changes and audit writes share a PostgreSQL transaction. A review
  found that the API used this repository while the worker still instantiated the legacy Redis
  policy store. Worker startup now also constructs `RepositoryPolicyState` from its PostgreSQL
  store, so both processes consult the same authority. Missing policy rows and repository errors
  deny execution. Unit and tagged PostgreSQL rollback cases are present; run the migration with
  the restricted staging role and execute the cases against real PostgreSQL before calling this
  production-verified. Redis is no longer authoritative for these controls.
- **Redis still needs an explicit recovery objective.** The queue and quota service use Redis.
  Redis documentation says replication is asynchronous by default; `WAIT` reduces loss
  probability but does not guarantee failover safety. Compose's `appendonly yes` leaves fsync
  behavior at its default and is a development setting, not a production RPO declaration. Select
  a managed Redis durability/HA policy and test pending-queue recovery; keep task intent and
  emergency policy state in PostgreSQL.
- **PostgreSQL RLS needs live-role proof.** PostgreSQL confirms that superusers and `BYPASSRLS`
  roles always bypass RLS and that owners normally bypass it unless `FORCE ROW LEVEL SECURITY`
  is set. The schema sets `FORCE`; staging must still prove runtime and migrator role attributes,
  grants, policies, and transaction behavior using the actual non-owner login.
- **Rootless sandbox limits need host proof.** Docker documents that rootless cgroup limits
  require cgroup v2 and systemd. CLI flags in the runner do not prove those limits were enforced.
  Staging must inspect the running container's effective memory, CPU, PID and filesystem limits,
  as well as the active seccomp profile and network denial.
- **URL validation needs connection-boundary proof.** OWASP warns that domain allowlisting and a
  separate DNS lookup do not prevent DNS rebinding; a validated public IP must be the address
  the client actually connects to. KavachFlow’s provider fetch services perform external
  retrieval, so URL validation in KavachFlow alone cannot establish the upstream provider's
  egress policy. Direct fetches and the isolated browser need network-level enforcement and
  adversarial staging cases.

These findings update the execution sequence: the code change is in place locally; next run the
full PostgreSQL/Redis integration suite in CI and staging, exercise the restricted-role migration,
and test Redis loss/recovery. Do not describe the local implementation as production verified
until those runs pass.

Primary references: [Redis Streams](https://redis.io/docs/latest/develop/use-cases/streaming/),
[Redis persistence](https://redis.io/docs/latest/management/persistence/),
[PostgreSQL row security](https://www.postgresql.org/docs/current/ddl-rowsecurity.html),
[Docker rootless mode](https://docs.docker.com/engine/security/rootless/),
[Docker rootless troubleshooting and cgroup requirements](https://docs.docker.com/engine/security/rootless/troubleshoot/),
and [OWASP SSRF Prevention](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html).

### CI supply-chain and vulnerability checks

The CI workflow pins the verified official `actions/checkout` v7.0.1 and `actions/setup-go`
v7.0.0 releases by full commit SHA. GitHub recommends full-length SHA pins when a workflow
dependency lockfile is not in use; Dependabot is configured to propose updates to action pins
and Go modules. CI also runs the official Go `govulncheck` v1.9.0 tool. Its first scan identified
two fixed `x/net/html` advisories and an OpenPGP advisory in the transitive `x/crypto` module.
The graph was upgraded to `golang.org/x/net` v0.62.0 and the official `golang.org/x/crypto`
pseudo-version listed by the Go vulnerability database. A fresh scan then reported no
vulnerabilities. This dependency scan does not replace SAST, container-image scanning, or
penetration testing. Sources: [GO-2026-6866](https://pkg.go.dev/vuln/GO-2026-6866),
[GO-2026-6860](https://pkg.go.dev/vuln/GO-2026-6860),
[GO-2026-5932](https://pkg.go.dev/vuln/GO-2026-5932),
[GitHub secure-use guidance](https://docs.github.com/en/actions/reference/security/secure-use),
[Go vulnerability management](https://go.dev/doc/security/vuln/), and
[govulncheck releases](https://github.com/golang/vuln/releases).

The dashboard now uses a BFF-style authorization-code flow and does not receive or persist OIDC
tokens. It gets a short-lived opaque HttpOnly cookie session, backed by Redis, and uses a
session-bound CSRF header for mutations. This local implementation does not establish that a
specific identity provider actually enforces MFA; production startup requires an explicit MFA
claim/value and the claim must be configured and tested against the real IdP. The IETF
browser-applications guidance describes the BFF pattern and advises against persistent browser
token storage ([OAuth for Browser-Based Applications](https://www.rfc-editor.org/rfc/rfc10017.html));
the authorization-code exchange follows OAuth security guidance for PKCE and exact redirect URI
matching ([RFC 9700](https://www.rfc-editor.org/rfc/rfc9700.html)). OWASP recommends server-side
session state, `HttpOnly; Secure; SameSite` cookies, and a CSRF token in addition to SameSite
protection ([Session Management](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html),
[CSRF Prevention](https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html)).
External CSS/JavaScript allows the response CSP to remove `unsafe-inline`. The dashboard now
starts login by redirecting to the configured identity provider; the real provider and its MFA
claim still need staging validation.

Task creation now persists the task, its `task.created` outbox event and its audit event in
one PostgreSQL transaction. A retrying relay publishes the outbox ID through Redis Streams
and records the stream ID; repeating a publish returns the original stream ID. This follows
the transactional-outbox relay model, where publication can repeat and consumers must be
idempotent ([transactional outbox](https://microservices.io/patterns/data/transactional-outbox.html));
Redis documents Lua script execution as atomic ([Redis scripting](https://redis.io/docs/latest/develop/programmability/eval-intro/)).
The integration suite checks rollback on invalid task data, persisted outbox/audit rows,
publication marking, and atomic permission/approval audit persistence. Live PostgreSQL and Redis
checks still need services.

Emergency global kill and agent revocation state now live in PostgreSQL and commit together with
their audit events. Missing state or a database error denies execution. The previous Redis stream
relay remains available for other idempotent policy events, but is no longer on the critical path
for these emergency controls. Redis remains operationally important for queue delivery and quota
coordination: the official documentation says replication is asynchronous by default and AOF
`appendfsync everysec` can lose about one second of writes in a crash. Therefore, production still
needs a declared Redis recovery point objective and tested failover policy. Sources: [Redis
Streams and consumer groups](https://redis.io/docs/latest/develop/use-cases/streaming/),
[AOF persistence](https://redis.io/docs/latest/management/persistence/).

## Verification performed

Local Go tests, race tests, vet, build and dependency-vulnerability scans are release gates.
Live provider and socket tests are environment-dependent and must be run on the VPS or CI
network with explicit credentials where applicable.

On 2026-11-09, the complete local verification chain passed: `go test -race -p 1 ./...`,
`go vet -p 1 ./...`, `go test -p 1 -tags=integration ./...`,
`go build -p 1 -buildvcs=false ./...`, `go mod tidy -diff`,
`node --check internal/dashboard/app.js`, and the Go formatting check. The integration-tagged command exits successfully in this workspace,
but its PostgreSQL and Redis cases skip because those services and `KAVACHFLOW_TEST_DATABASE_URL`
are unavailable; it is not evidence of live integration success. The approved
`govulncheck@v1.9.0` run completed with “No vulnerabilities found.”

The connected VPS was rechecked read-only on 2026-11-09. Its 48 GiB root filesystem is at 68%
usage (16 GiB free). Docker, Podman, `psql`, and `redis-cli` are not available, and no
PostgreSQL or Redis listener is present. It is not currently a usable KavachFlow staging host.
No software was installed and no files or services were changed. This is an environment
observation, not evidence that application staging checks passed.

The current workspace also has no Docker CLI/daemon, PostgreSQL CLI, Redis CLI, or listeners on
5432/6379. The Compose YAML parses with the local YAML parser, and runner unit tests use a fake
Docker CLI to verify rootless rejection, workspace confinement, timeout and cleanup behavior;
they do not prove that a real daemon applies cgroups, seccomp, or bind-mount ownership correctly.

Provider retry handling follows RFC 9110 §10.2.3: `Retry-After` can be delay-seconds or an
HTTP-date. Values are bounded to seven days, retained through provider fallback, and consumed
by the worker's existing shared Redis retry-delay mechanism. See
[RFC 9110 §10.2.3](https://datatracker.ietf.org/doc/html/rfc9110#section-10.2.3).

### PostgreSQL RLS correction

Review found that the earlier policies trusted `current_setting('kavachflow.role')`. PostgreSQL
accepts custom two-part configuration settings as placeholders, so a connected SQL role can set
that value itself; it must not be used as an identity proof ([custom options](https://www.postgresql.org/docs/current/runtime-config-custom.html)). PostgreSQL documents that RLS is bypassed by superusers and `BYPASSRLS` roles, and that `pg_has_role(..., 'USAGE')` tests inherited privileges ([RLS](https://www.postgresql.org/docs/current/ddl-rowsecurity.html), [role inquiry](https://www.postgresql.org/docs/current/functions-info.html#FUNCTIONS-INFO-ACCESS)). Migration `003-role-based-rls.sql`
replaces it with membership in database roles `kavachflow_runtime` and `kavachflow_migrator`.
Production API and worker startup now rejects superuser, `BYPASSRLS`, role/database creation,
replication, schema-creation and table-ownership privileges, and migrator-role membership; it
requires effective runtime-role membership. CI integration coverage runs migrations as a restricted non-superuser login, checks the
non-superuser runtime, tests failed/successful atomic task completion, competing approval
consumption, task/outbox/audit transactions, and verifies that an untrusted role cannot reveal rows by setting the old custom
variable. This suite is configured but has not yet run in this workspace because no PostgreSQL
service is available; no Git remote is configured here, so there is no remote CI result either.

### Web evidence persistence review

The web-intelligence service now records every non-empty search snippet/extracted result passage
and every fetched page passage before returning the result to its caller. The platform computes
SHA-256 over the exact passage it stores rather than trusting a digest supplied by a provider.
PostgreSQL uses a stable source ID and `ON CONFLICT DO NOTHING` for idempotent inserts; current
PostgreSQL documentation describes this conflict action as skipping conflicting inserts
([INSERT](https://www.postgresql.org/docs/current/sql-insert.html)). API listing and claim lookup
query the repository on demand, so worker writes are visible to a running API process. Evidence
is paginated with a 100-record maximum and owner creation/deletion atomically commits each
evidence mutation with its audit event. Local API coverage passes; PostgreSQL integration cases
check successful create auditing and rollback of create/delete if audit insertion fails. The full
tagged migration/RLS/evidence retention integration suite and Redis session/policy/queue tests passed
against disposable local PostgreSQL 16 and Redis 7 instances. Retention is now an opt-in, owner-configured policy. The scheduler performs an immediate bounded prune and then runs at a configured interval; the maximum age is never defaulted. PostgreSQL selects oldest eligible rows in a bounded batch with `FOR UPDATE SKIP LOCKED`, deletes them and inserts one audit record per deleted source in the same transaction. The local store applies the same cutoff, batch and per-record audit behavior under its lock. Unit tests pass. A tagged PostgreSQL test exercises batch limits, cutoff preservation and rollback when the runtime role loses audit-insert permission, and passed against a fresh disposable PostgreSQL 16 database. Redis session, policy/audit relay and queue integration tests also ran and passed against Redis 7. Bulk project/agent deletion remains open. The existing claim check is substring matching and cannot establish semantic entailment.

This persistence layer does not replace the retrieval security boundary. Retrieved URLs and page
contents remain untrusted; outbound access must reject private/reserved destinations and prevent
DNS rebinding at the network connection boundary, consistent with the
[OWASP SSRF Prevention Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html).
Local URL-boundary tests do not prove provider-side egress or production network isolation.

### Evidence-retention design references

The retention query uses PostgreSQL's documented `DELETE ... RETURNING` behavior and a bounded candidate subquery with `FOR UPDATE SKIP LOCKED`; PostgreSQL documents `SKIP LOCKED` as appropriate for queue-like multi-consumer work where workers should skip already locked rows. Deletion and audit insertion run in one explicit transaction so an audit insert failure rolls back the evidence deletion. The scheduler passes a cancellable Go context to each database operation and stops its ticker on shutdown.

Primary documentation: [PostgreSQL DELETE](https://www.postgresql.org/docs/current/sql-delete.html), [PostgreSQL SELECT and row-locking clauses](https://www.postgresql.org/docs/current/sql-select.html), [Go database transactions](https://go.dev/doc/database/execute-transactions), [Go context](https://pkg.go.dev/context), and [Go time.Ticker](https://pkg.go.dev/time#Ticker).

### Agent Browser capability and readiness review

The upstream `agent-browser` project describes a CLI that controls Chrome through CDP, uses
separate browser sessions, and supports navigation, page interaction, downloads, storage, and
JavaScript evaluation ([official repository](https://github.com/vercel-labs/agent-browser)).
That is a materially broader capability than a read-only page extractor. KavachFlow therefore
does not equate an installed binary with an available browser tool: capability health now reports
`configured=true`, `available=false` until an isolated browser worker is implemented, and it no
longer executes a configured binary just to check `--version`. `Open` remains disabled. This
prevents the capability dashboard from claiming browser readiness before the planned egress,
profile, download, process, and approval controls exist. Agent Reach remains a separate routing
layer whose individual channel health must be checked; installation alone does not establish
general-web-search availability ([official repository](https://github.com/Panniantong/Agent-Reach)).

### Sandbox runner review

The runner now requires an exact digest-pinned image present in an explicit allowlist, resolves
the workspace and verifies it is a child of a configured workspace root (including symlink
resolution), caps runtime, and verifies the Docker daemon reports the `rootless` security option,
cgroup v2 and the systemd cgroup driver before creating a container. It assigns a generated container name and issues best-effort forced
removal after success, failure or cancellation. It refuses runtime limits above 30 minutes and
uses `--pull=never` so an execution cannot pull a new image at run time. It requests `--network=none`, read-only root, non-root UID, dropped
capabilities, no-new-privileges, memory equal to memory+swap, CPU/PID caps, bounded `/tmp`, and
bounded output. Its container JSON logs are capped at 1 MiB; API and worker Compose logs rotate
at 10 MiB across three files, and those services also have explicit CPU, memory, swap and PID
ceilings. Docker's JSON logging driver supports per-container `max-size`/`max-file` limits
([official logging docs](https://docs.docker.com/engine/logging/drivers/json-file/)).

The runner explicitly selects Docker's built-in seccomp profile. Docker documents its default
profile as an allowlist and recommends keeping it enabled rather than relaxing it
([seccomp profiles](https://docs.docker.com/engine/security/seccomp/)).

This does not prove resource enforcement on a real host. Docker's documentation says rootless
cgroup limits require cgroup v2 with systemd and controller delegation; without those conditions
resource flags may be ignored ([rootless resource limits](https://docs.docker.com/engine/security/rootless/tips/)).
The runner now rejects configurations lacking cgroup v2 or systemd. Staging must additionally
inspect delegated CPU, memory and PID controllers and verify effective values on a running
container. The Compose reference documents the service resource fields used here
([Compose services](https://docs.docker.com/reference/compose-file/services/)). The Docker runner
is still not wired to the ADK worker, and no local Docker engine exists to exercise it. Do not
enable task-controlled file/terminal operations until staging confirms rootless mode, cgroup
limits, the default seccomp profile, egress denial, cancellation and workspace confinement.

The runner's workspace is a writable host bind mount and has no per-execution disk quota yet.
Memory/CPU/PID limits do not constrain host disk consumption. Docker's `--storage-opt size`
limits the container writable layer; it does not limit a host bind mount, and its `overlay2`
implementation also requires an XFS backing filesystem mounted with project quotas. A size-limited
tmpfs is bounded but ephemeral and consumes the container's memory limit (and may be swapped to
disk). A production workspace therefore needs a bounded copy-in / artifact-export design or
host-enforced filesystem quotas; adding a Docker writable-layer size flag alone would give false
assurance. Before running untrusted code, verify the selected mechanism on staging and test quota
exhaustion, export bounds and cleanup. Sources: [Docker container run storage options](https://docs.docker.com/reference/cli/docker/container/run)
and [Docker tmpfs mounts](https://docs.docker.com/engine/storage/tmpfs/).

Sources:

- https://ai.google.dev/gemini-api/docs/rate-limits
- https://github.com/google/adk-go/releases
- https://github.com/docker-library/docs/blob/master/postgres/README.md
- https://redis.io/docs/latest/commands/xpending/
- https://redis.io/docs/latest/commands/xclaim/
- https://docs.docker.com/engine/security/rootless/
- https://github.com/exa-labs/exa-mcp-server
- https://exa.ai/docs/reference/search
- https://docs.jina.ai/
- https://github.com/vercel-labs/agent-browser
- https://github.com/ADK-Go/adk-go
- https://www.postgresql.org/docs/current/ddl-rowsecurity.html
- https://www.postgresql.org/docs/current/runtime-config-custom.html
- https://www.postgresql.org/docs/current/functions-info.html#FUNCTIONS-INFO-ACCESS
- https://www.rfc-editor.org/rfc/rfc10017.html
- https://cheatsheetseries.owasp.org/cheatsheets/HTML5_Security_Cheat_Sheet.html
- https://redis.io/docs/latest/develop/use-cases/streaming/
- https://opentelemetry.io/docs/languages/go/instrumentation/
- https://cheatsheetseries.owasp.org/cheatsheets/AI_Agent_Security_Cheat_Sheet.html
- https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html
- https://openid.net/specs/openid-connect-core-1_0.html
- https://asvs.owasp.org/
- https://www.postgresql.org/docs/current/backup.html
