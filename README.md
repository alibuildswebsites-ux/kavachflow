# KavachFlow

KavachFlow is an owner-controlled autonomous-agent platform. This repository now contains a runnable control plane, free Web Intelligence service, durable ADK Go runtime and Redis worker boundary. ADK Go v2 requires Go 1.26.10 or later; the local toolchain and worker image use that version.

## Current status

Implemented:

- Modular Go service using explicit constructor wiring.
- Embedded owner dashboard at `/`.
- Unauthenticated `GET /healthz` liveness and `/readyz` dependency readiness; `/api/overview`, `/api/agents`, `/api/tasks`, `/api/approvals`, `/api/memory`, `/api/skills`, `/api/permissions`, `/api/audit` and `/api/quota` require API authentication.
- Owner-token protected mutation routes for tasks, agents, approvals, memory, skills, permissions and the global kill switch.
- `POST /api/web/search`.
- `POST /api/web/fetch`.
- Exa hosted MCP search and fetch adapters.
- Optional Jina Search adapter when `JINA_API_KEY` is supplied.
- Optional Gemini Search grounding adapter, disabled unless explicitly enabled.
- Search-result snippets and fetched page passages are durably written to PostgreSQL with query/provider provenance and a locally computed passage hash. API reads use the shared repository, so evidence from workers is visible without an API restart.
- Evidence APIs: `GET /api/web/evidence?limit=50&offset=0` (maximum 100 rows), owner-only `POST /api/web/evidence` and `DELETE /api/web/evidence/{id}`. Evidence creation/deletion and their audit events commit atomically. Retention is opt-in: an owner-selected maximum age enables bounded, oldest-first deletion with one audit event per source in the same PostgreSQL transaction. Agent Browser is reported unavailable until a dedicated isolated browser worker is configured; merely installing its CLI does not enable page interaction.
- Jina Reader known-URL adapter.
- Agent Reach `doctor --json` capability adapter.
- Agent Browser health detection; interactive browser execution remains disabled until sandbox policy is configured.
- Default-deny permissions, exact expiring approvals, scoped memory with secret rejection, project quota ledger, audit events, worker dependency graph and conflict detection.
- URL validation including reserved IP ranges and DNS answers, blocked provider redirects, content-size limits and SHA-256 content hashes.
- Provider `Retry-After` delta-seconds/HTTP-date propagation through fallback, worker retry scheduling and API responses.
- Provider fallback behavior, API tests, race tests and security-focused unit tests.
- PostgreSQL repository adapter with default-deny row security, Redis Streams queue with consumer recovery, Docker Compose backing services, `SECURITY.md` and `RESEARCH_REVIEW.md`.
- Production PostgreSQL runtime-role validation; RLS policies use database role membership and do not trust a user-settable session variable.
- Redis-backed `agent-worker` process with consumer acknowledgement/recovery and an execution-gateway boundary.
- Global kill-switch and agent-revocation values now commit in PostgreSQL in the same transaction as their audit events. Redis restart/failover cannot clear those controls; missing policy rows deny execution. Redis remains the shared queue and quota service.
- PostgreSQL transactional task outbox with a retrying Redis Streams publisher, Redis task recovery, and a Docker argv-based sandbox runner that requires rootless Docker with cgroup v2/systemd, digest-pinned allowlisted images and workspaces confined below a configured root. It requests no-network, read-only-root, built-in seccomp and finite resource controls; actual controller delegation and enforcement still require staging proof, and the worker is not yet wired to execute tasks in it.
- PostgreSQL-backed shared kill/revocation state, Redis-backed quota counters, and bounded worker retries with a dead-letter stream.
- OIDC/JWKS verification and encrypted local credential-vault primitive.
- Dashboard login uses OIDC authorization code with PKCE, state/nonce checks, and Redis-backed opaque sessions. Browser mutations require a CSRF header; cookies are HttpOnly/SameSite Strict and Secure in production. Legacy localStorage bearer values are removed, and static CSS/JavaScript are served under a CSP that disallows inline code.

Production validation still remaining:

- Real PostgreSQL/Redis staging validation, migrations and restore drills. Task creation and its outbox intent commit together; Redis publication is retried and deduplicated by outbox ID, while worker task claims remain conditional.
- PostgreSQL migration/RLS/retention rollback and Redis queue/session/policy relay cases are covered by tagged integration tests and have passed against disposable local PostgreSQL 16 and Redis 7 instances. Redis AOF/HA durability and loss window must be selected and tested for the production RPO; the local Compose service enables AOF with Redis defaults.
- CI integration coverage for PostgreSQL migrations (including canonical emergency policy state), RLS role isolation, atomic task-result and task/outbox/audit transactions (including policy, evidence, permission, approval, agent, memory and skill rollback cases), and Redis consumer/idempotent-publish behavior is configured; the workflow still needs to run on the repository's GitHub remote. Actions are pinned to verified full commit SHAs, Dependabot updates workflow and Go dependencies, and CI runs the pinned Go vulnerability scanner.
- The connected VPS is not a designated staging host. Docker/Podman are unavailable; PostgreSQL 16 and Redis 7 were provisioned only as disposable loopback test services for local integration runs. This does not validate staging topology, high availability or production recovery. The root filesystem was 68% used (16 GB free) at the initial check.
- Real identity-provider configuration and MFA claim verification in staging; managed KMS/Secret Manager integration.
- The production OIDC flow is locally implemented but still needs staging validation of the chosen provider, MFA claim, TLS proxy, session expiry/revocation and Redis failover.
- Evidence claim checks are exact case-insensitive substring checks, not semantic entailment verification; bulk project/agent deletion and a representative search-quality/citation benchmark remain open. Retention is disabled unless an explicit maximum age is configured; bounded deletion and audit-failure rollback passed against disposable PostgreSQL 16. Evidence-list requests are limited to 100 rows per page.
- Rootless container worker execution and real browser worker isolation.
- Autonomous file or terminal tools remain disabled until their gateway-backed handlers and verification paths are implemented.
- The worker runs bounded ADK tasks with durable sessions, gateway-bound search and known-URL extraction; task results remain `awaiting_verification` until an independent verifier confirms them. The worker process exits if its database, Gemini credentials or shared control state are unavailable.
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

The service defaults to the anonymous Exa hosted MCP endpoint and Jina Reader. External calls occur only when a corresponding API endpoint is used. Provider health is exposed through `/api/capabilities`. In development, direct API calls use `Authorization: Bearer dev-owner-token`; the dashboard creates a local-only cookie session. In production, the dashboard uses OIDC authorization code with PKCE and a Redis-backed session, while non-browser API clients use OIDC bearer-token validation. Production requires HTTPS and a configured identity provider.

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
```

## Configuration

- `KAVACHFLOW_PORT`: HTTP port, default `8080`.
- `KAVACHFLOW_EXA_MCP_URL`: Exa MCP endpoint, default `https://mcp.exa.ai/mcp`.
- `KAVACHFLOW_JINA_READER_URL`: Jina Reader base URL, default `https://r.jina.ai/`.
- `JINA_API_KEY`: optional; improves Jina Reader limits but is not required.
- `KAVACHFLOW_GEMINI_SEARCH_ENABLED`: set to `true` only after verifying free entitlement for the configured model.
- `GEMINI_API_KEY`: optional Gemini key for the explicitly enabled grounding adapter.
- `KAVACHFLOW_GEMINI_SEARCH_MODEL`: optional, default `gemini-2.5-flash-lite`.
- `KAVACHFLOW_OWNER_TOKEN`: development-only bearer token for direct API calls; defaults to a local development value.
- `KAVACHFLOW_DEV_DASHBOARD_SESSION`: explicitly enables local dashboard sessions when the service binds beyond loopback; Compose enables it because the published port is host-loopback-only. Do not enable it on an exposed host.
- `KAVACHFLOW_OIDC_ISSUER`: required in production; HTTPS OIDC issuer used for discovery and JWKS validation.
- `KAVACHFLOW_OIDC_AUDIENCE`: required in production; OIDC client ID and expected ID-token/API-token audience.
- `KAVACHFLOW_OIDC_CLIENT_SECRET`: required in production; confidential-client secret. Supply it through the deployment secret manager; integration with managed KMS/Secret Manager remains planned.
- `KAVACHFLOW_OIDC_MFA_CLAIM` and `KAVACHFLOW_OIDC_MFA_VALUE`: required in production; provider-specific ID-token claim and required value used to enforce the configured MFA assurance.
- `KAVACHFLOW_PUBLIC_ORIGIN`: required in production; exact HTTPS origin with no path, for example `https://agents.example.com`. Register `https://agents.example.com/api/session/callback` with the identity provider.
- `KAVACHFLOW_OIDC_SUBJECTS`: required in production; comma-separated allowlist of owner subject IDs. A valid audience token is not sufficient by itself.
- `DATABASE_URL`: optional locally; when set, the service uses the PostgreSQL repository adapter. In production, the login must have no superuser, `BYPASSRLS`, `CREATEROLE`, `CREATEDB`, or replication attribute; it must inherit `kavachflow_runtime`, must not inherit `kavachflow_migrator`, and cannot create schemas or own app tables. Startup enforces these checks.
- `MIGRATOR_DATABASE_URL`: optional separate migration-only connection for `cmd/migrate`. Before first production migration, a database administrator runs `infrastructure/database/roles.sql`, grants `kavachflow_runtime` to API/worker logins, and grants `kavachflow_migrator` to the migration login. The migration login owns schema objects; keep this credential only in the migration job.
- `KAVACHFLOW_DATABASE_DIR`: migration root for `cmd/migrate`, default `infrastructure/database`.
- `KAVACHFLOW_REDIS_ADDR`: required in production for the worker stream, for example `redis:6379`.
- `KAVACHFLOW_ENV`: `development` by default; `production` requires OIDC and TLS.
- `KAVACHFLOW_BIND_ADDR`: `127.0.0.1` by default.
- `KAVACHFLOW_ALLOW_INSECURE_EXTERNAL_BIND`: development-only escape hatch for an explicitly isolated test; never use it on an exposed host.
- `KAVACHFLOW_TLS_CERT_FILE` / `KAVACHFLOW_TLS_KEY_FILE`: required in production.
- `KAVACHFLOW_GEMINI_PROJECT`: quota ledger name, default `development`.
- `KAVACHFLOW_GEMINI_RPM`, `KAVACHFLOW_GEMINI_TPM`, `KAVACHFLOW_GEMINI_RPD`: local project-ledger limits; defaults are deliberately conservative (10 RPM, 100000 estimated input tokens/minute, 100 requests/day) and should be set to the current model/project allowance.
- `KAVACHFLOW_AGENT_REACH_BINARY`: Agent Reach executable, default `agent-reach`.
- `KAVACHFLOW_AGENT_BROWSER_BINARY`: Agent Browser executable, default `agent-browser`.
- `KAVACHFLOW_AGENT_MODEL`: ADK worker model, default `gemini-3.5-flash-lite`.
- `KAVACHFLOW_MAX_LLM_CALLS`: bounded ADK model calls per task, default `8`.
- `KAVACHFLOW_ADK_APP_NAME`: durable ADK session application name, default `kavachflow`.
- `GEMINI_API_KEY` or `GOOGLE_API_KEY`: required for a production ADK worker.
- `KAVACHFLOW_WORKER_MAX_ATTEMPTS`: Redis delivery attempts before dead-lettering, default `5`.
- `KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE`: explicitly selected maximum age for retained web evidence (for example `720h`). Required in production; when unset in development, retention stays disabled. There is no default deletion age.
- `KAVACHFLOW_EVIDENCE_RETENTION_INTERVAL`: optional cleanup interval, default `1h`, maximum `720h`.
- `KAVACHFLOW_EVIDENCE_RETENTION_BATCH`: optional maximum records per cleanup batch, default `250`, allowed range `1..5000`.

Retrieved web content is untrusted and cannot authorize tools. Review `SECURITY.md` and `RESEARCH_REVIEW.md` before deploying outside localhost.

For PostgreSQL and Redis integration checks, set `KAVACHFLOW_TEST_DATABASE_URL` to a disposable
database whose name contains `test` or `ci`, and set `KAVACHFLOW_REDIS_ADDR`; then run
`make test-integration`. The PostgreSQL test creates role fixtures and schema data. Integration tests skip missing
services for local development; CI sets `KAVACHFLOW_REQUIRE_INTEGRATION=1` so missing services
fail the job. Run `make vulncheck` for the pinned Go vulnerability scan used in CI.
