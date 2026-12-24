# KavachFlow

**An owner-controlled, multi-agent execution platform built in Go.**

KavachFlow provides the runtime and control-plane foundations around model-driven work: task orchestration, specialist-agent delegation, scoped tools and memory, durable execution state, human approvals, result verification, and audit records.

The central design rule is simple:

> Agents can plan and propose work. The platform and its owner retain authority over what agents may access, which tools they may use, what requires approval, and when a result is accepted.

KavachFlow currently uses **Google ADK for Go** and **Google Gemini** for its agent runtime. It is not a Codex integration and does not require OpenAI models.

> [!WARNING]
> **Experimental / local-MVP status. KavachFlow is not production-ready.** The code contains substantial control-plane and worker functionality, but staging, recovery, security, and operational validation remain incomplete. Read [SECURITY.md](SECURITY.md) and [RESEARCH_REVIEW.md](RESEARCH_REVIEW.md) before deploying it.

## Why KavachFlow exists

A useful agent system needs more than a model call and a prompt. It needs a reliable way to:

- turn an objective into bounded tasks and coordinate specialist agents;
- preserve task state and context across retries and worker restarts;
- constrain each agent to explicitly granted tools, resources, and memory scopes;
- pause for owner approval before protected actions;
- verify outputs instead of treating a model response as proof of completion; and
- record decisions and state changes so that work can be reviewed.

KavachFlow is an attempt to make those responsibilities explicit in an application-owned platform. The model supplies reasoning; the platform supplies task lifecycle, permissions, persistence, execution boundaries, and human control.

## What it does

### Orchestration and agent execution

- A parent orchestrator decomposes non-trivial objectives into task-specific specialist work.
- Child tasks can be delegated with explicit acceptance criteria, tool grants, memory scopes, model constraints, and bounded call budgets.
- Dependency-aware task claiming prevents a task from running before its prerequisites are completed.
- Signed, expiring execution manifests bind an agent to its task and allowed capabilities.
- Parent/child reports and recipient-scoped messages support coordination and durable task resumption.
- Worker execution uses Google ADK Go with database-backed sessions and a separate worker process.
- A tool-free verifier produces an advisory review of saved worker output. The owner still decides whether to accept or reject the result.

### Owner control and policy

- Default-deny tool permissions and owner-controlled capability grants.
- Expiring, one-time approvals for protected operations.
- Task- and agent-scoped revocation, plus a global kill switch.
- PostgreSQL-backed canonical emergency policy state; a missing policy record or database error fails closed.
- Audited task, approval, permission, evidence, and policy changes.
- Owner authentication with scrypt password hashes, opaque sessions, CSRF checks, same-origin login validation, and per-client login throttling.

### Durable execution

- PostgreSQL repositories for durable application state, tasks, audit events, and ADK sessions.
- A transactional task outbox for reliable publication of work.
- Redis Streams for worker delivery, acknowledgement, recovery, and bounded retry/dead-letter handling.
- Bounded worker concurrency and per-task model-call limits.
- Shared quota reservations that act as local guardrails, not as Google's authoritative quota meter.

### Tools and integrations

- Web search and known-URL retrieval through configured Exa and Jina adapters.
- Optional Gemini Search grounding, enabled only when the operator confirms that the configured project and model are eligible.
- Search and fetched-page evidence can be stored with provider/query provenance and a locally computed content hash.
- Agent Reach capability detection.
- Agent Browser health detection; interactive browser execution remains disabled until a dedicated isolation policy is configured.
- A skill registry that checks content hashes and scans for risky patterns before exposing approved skills to agents.
- Scoped project-file reads, task worktree inspection, shared-file claims, and owner-reviewed artifact proposals.
- An optional `sandbox_exec` tool behind explicit configuration and owner permission. It requires a dedicated rootless Docker daemon and is not a production-validated execution path.

## How a task moves through the platform

1. **The owner submits an objective.** The dashboard and API are the product-facing entry points.
2. **The orchestrator plans bounded work.** It identifies acceptance criteria and may delegate specialist tasks.
3. **The control plane grants capabilities.** Each task receives only its permitted tools, memory scopes, execution lease, and resource budget.
4. **Workers execute.** The worker process consumes durable task events and runs bounded ADK/Gemini work through the execution gateway.
5. **The platform records results.** Task state, reports, evidence, and audit records are persisted.
6. **A verifier reviews the saved output.** Verification is advisory; it does not replace owner review.
7. **The owner accepts or rejects the result.** A task is not considered complete merely because an agent returned text.

## Architecture

The architecture separates the **control plane** (authority and policy) from the **execution plane** (model-driven work).

```mermaid
flowchart TD
    Owner[Owner] --> UI[Embedded dashboard / HTTP API]
    UI --> CP[Control plane]
    CP --> PG[(PostgreSQL)]
    CP --> R[(Redis Streams / sessions / quota)]
    PG --> Outbox[Transactional outbox]
    Outbox --> R
    R --> Worker[Agent worker]
    Worker --> ADK[Google ADK Go runtime]
    ADK --> Gemini[Google Gemini]
    ADK --> Gateway[Execution gateway]
    Gateway --> Tools[Scoped tools, web intelligence, skills]
    Gateway --> Sandbox[Optional isolated sandbox]
    Worker --> PG
    PG --> Verify[Owner-facing verification state]
    Verify --> UI
```

| Component | Responsibility |
| --- | --- |
| `cmd/kavachflow` | HTTP API, embedded dashboard, policy wiring, persistence, and service lifecycle |
| `cmd/agent-worker` | Separate worker process for queued agent tasks |
| `cmd/migrate` | Versioned PostgreSQL schema migrations |
| `internal/controlplane` | Permissions, approvals, execution gateway, quota, skills, and policy state |
| `internal/agentruntime` | Google ADK Go runtime and durable sessions |
| `internal/orchestration` | Task graph and execution-manifest primitives |
| `internal/agenttools` | Delegation, messaging, web, skills, worktree, and sandbox tools |
| `internal/platform` | Domain model, repositories, PostgreSQL persistence, and task lifecycle |
| `internal/queue` | Redis Streams queue and transactional outbox publishing |
| `internal/dashboard` | Embedded owner dashboard assets |

## Security model and operating boundaries

KavachFlow is designed around explicit authority boundaries:

- **Default deny:** an agent cannot grant itself additional tools or permissions.
- **Scoped execution:** tool access and memory access are bound to an agent, task, and execution lease.
- **Human approval:** protected operations require a matching, expiring approval; approval is not inferred from an agent's request.
- **Fail-closed policy:** canonical kill-switch and agent-revocation state is stored in PostgreSQL. Missing policy state or repository errors deny protected execution.
- **Untrusted inputs:** retrieved web pages, installed skill instructions, child reports, and agent messages remain untrusted content, including when a message has a valid signature.
- **Restricted sandboxing:** the optional command runner is designed for a dedicated rootless Docker daemon, digest-pinned images, no network, a read-only root filesystem, non-root execution, dropped capabilities, and bounded resources.

These controls are implementation boundaries, not a claim that the system has passed independent security certification. Operators must review the deployment configuration and complete the staging checks in [SECURITY.md](SECURITY.md).

## Current maturity and known limitations

The repository is a development-stage implementation, not a production service. In particular:

- PostgreSQL migrations, runtime-role isolation, backup/restore, and recovery need designated staging validation.
- Redis durability, high availability, failover, and pending-task recovery need an explicit operational recovery objective and staging tests.
- Owner password rotation, session lifecycle, reverse-proxy trust, and login throttling need production validation.
- Rootless Docker resource enforcement, seccomp, artifact durability, cleanup after daemon failure, and network isolation need host-level verification and independent testing.
- Interactive browser automation is not enabled.
- The worker is currently focused on bounded model-assisted research and tool-mediated workflows. Host shell access and unrestricted host file editing are not exposed.
- The optional sandbox runner is not a general-purpose host shell and must not be enabled against a rootful or shared Docker daemon.
- Evidence hashes and source provenance help with traceability; they do not prove that a source is correct or that a model's claim follows from it.
- Quota reservations are local estimates. Provider rate limits and usage remain authoritative.
- Live Gemini behavior, verifier calibration, representative search/citation quality, and external penetration testing remain open validation work.

The detailed implementation and production gate review is maintained in [RESEARCH_REVIEW.md](RESEARCH_REVIEW.md). The broader architecture plan and implementation history are in [plan.md](plan.md). The project's intended ecosystem role and current evidence are discussed in [ECOSYSTEM.md](ECOSYSTEM.md).

## Technology

- **Language:** Go 1.26.12 or later
- **Agent framework:** Google ADK Go v2
- **Model integration:** Google Gen AI Go SDK / Gemini
- **Primary persistence:** PostgreSQL
- **Queue and shared runtime services:** Redis Streams
- **Dashboard:** embedded HTML, CSS, and JavaScript
- **Optional execution isolation:** dedicated rootless Docker

The model provider and the orchestration/control-plane implementation are separate concerns. The current agent runtime is Gemini-based; other model providers are not advertised as supported.

## Latest pre-release

The latest published pre-release is **[`v0.1.0-alpha.1`](https://github.com/alibuildswebsites-ux/kavachflow/releases/tag/v0.1.0-alpha.1)**. It includes source-built archives for:

- Linux x86-64 (`linux-amd64`)
- Linux ARM64 (`linux-arm64`)
- macOS Apple silicon (`darwin-arm64`)

Each archive contains the API, agent-worker, migration binary, database migrations, README, license, and security notes. Download the release assets and verify their checksums with:

```bash
gh release download v0.1.0-alpha.1 --repo alibuildswebsites-ux/kavachflow
sha256sum -c SHA256SUMS
```

This is an **alpha** release for development and evaluation, not a production-ready distribution. Review [SECURITY.md](SECURITY.md) and the known limitations above before deploying.

## Build and test

For maintainers with access to the current repository, install Go 1.26.12 or later, then clone it and enter its directory:

```bash
git clone https://github.com/alibuildswebsites-ux/kavachflow.git
cd kavachflow
```

Run the local HTTP control-plane smoke test. It creates a temporary self-signed certificate and ephemeral development credentials, starts the API on loopback, creates one owner-authorized task, verifies that the task appears in the task list, and cleans up its temporary files:

```bash
./examples/local-smoke-test.sh
```

This is a local API smoke test only. It uses in-memory state and does not start the Gemini worker or validate PostgreSQL, Redis, rootless Docker, or production deployment.

Run the unit and package tests:

```bash
go test ./...
```

Run the additional local checks used by the CI workflow:

```bash
go test -race ./...
go vet ./...
go build -buildvcs=false ./...
```

Build the service binaries:

```bash
mkdir -p bin
go build -buildvcs=false -o bin/kavachflow ./cmd/kavachflow
go build -buildvcs=false -o bin/agent-worker ./cmd/agent-worker
go build -buildvcs=false -o bin/kavachflow-migrate ./cmd/migrate
```

### PostgreSQL and Redis integration tests

The tagged integration suite requires a disposable PostgreSQL database whose name contains `test` or `ci`, plus a reachable Redis instance:

```bash
export KAVACHFLOW_TEST_DATABASE_URL='postgres://user:password@127.0.0.1:5432/kavachflow_test?sslmode=disable'
export KAVACHFLOW_REDIS_ADDR='127.0.0.1:6379'
make test-integration
```

Use a disposable database only. The integration tests create and modify database objects. CI sets `KAVACHFLOW_REQUIRE_INTEGRATION=1` so a missing integration service fails the workflow instead of silently skipping the checks.

### Run the API in local development mode

The API requires an owner username, a valid scrypt password hash, and an HTTPS public origin even for a local development launch. For a local-only smoke test, create a self-signed certificate:

```bash
openssl req -x509 -newkey rsa:2048 -nodes -days 2 \
  -keyout /tmp/kavachflow-key.pem \
  -out /tmp/kavachflow-cert.pem \
  -subj "/CN=localhost" \
  -addext "subjectAltName=DNS:localhost,IP:127.0.0.1"
```

Generate a password hash without putting the plaintext password in an environment variable:

```bash
export KAVACHFLOW_OWNER_PASSWORD_HASH="$(python3 - <<'PY'
import base64
import getpass
import hashlib
import secrets

password = getpass.getpass("Owner password: ")
salt = secrets.token_bytes(16)
derived = hashlib.scrypt(
    password.encode("utf-8"),
    salt=salt,
    n=32768,
    r=8,
    p=1,
    dklen=32,
)
encode = lambda value: base64.urlsafe_b64encode(value).decode("ascii").rstrip("=")
print(f"scrypt$32768$8$1${encode(salt)}${encode(derived)}")
PY
)"
```

Configure the local HTTPS endpoint and start the API:

```bash
export KAVACHFLOW_OWNER_USERNAME='owner'
export KAVACHFLOW_PUBLIC_ORIGIN='https://localhost:8080'
export KAVACHFLOW_TLS_CERT_FILE='/tmp/kavachflow-cert.pem'
export KAVACHFLOW_TLS_KEY_FILE='/tmp/kavachflow-key.pem'
export KAVACHFLOW_BIND_ADDR='127.0.0.1'
go run ./cmd/kavachflow
```

Open [https://localhost:8080](https://localhost:8080) and accept the browser warning for the temporary self-signed certificate. This local smoke-test mode uses in-memory application state when PostgreSQL and Redis are not configured. It does **not** start the agent worker and is not a persistent or production deployment.

### Full worker-backed mode

A worker-backed deployment also requires:

- PostgreSQL with the versioned migrations applied;
- Redis configured through `KAVACHFLOW_REDIS_ADDR`;
- a valid Gemini API key for the configured model;
- a dedicated GitHub token (`GH_TOKEN`) for the skill-discovery workflow; and
- a stable owner-managed Ed25519 signing key when signed delegation and agent messaging are enabled.

Production additionally requires a restricted PostgreSQL runtime role, a separate migration identity, trusted HTTPS termination, password/session operations, backups, and the staging controls described in [SECURITY.md](SECURITY.md). Do not expose the development configuration to the public internet.

## Configuration

The following variables are the main bootstrap settings. Optional provider, quota, worker, retention, skill, and sandbox settings are documented alongside their parsing and validation code.

| Variable | Purpose |
| --- | --- |
| `KAVACHFLOW_ENV` | Runtime mode; defaults to `development`. |
| `KAVACHFLOW_BIND_ADDR` | API bind address; defaults to loopback (`127.0.0.1`). |
| `KAVACHFLOW_PORT` | HTTP(S) port; defaults to `8080`. |
| `KAVACHFLOW_OWNER_USERNAME` | Required single-owner login username. |
| `KAVACHFLOW_OWNER_PASSWORD_HASH` | Required bounded scrypt password hash; never use a plaintext password here. |
| `KAVACHFLOW_PUBLIC_ORIGIN` | Required exact HTTPS origin used for same-origin login validation. |
| `KAVACHFLOW_TLS_CERT_FILE` / `KAVACHFLOW_TLS_KEY_FILE` | Certificate and key when KavachFlow terminates TLS itself. |
| `KAVACHFLOW_TLS_TERMINATED` | Set to `true` only behind a trusted HTTPS proxy, with the service bound to loopback. |
| `DATABASE_URL` | PostgreSQL connection; required for production and worker-backed operation. |
| `MIGRATOR_DATABASE_URL` | Optional separate migration-only connection. |
| `KAVACHFLOW_REDIS_ADDR` | Redis address; required for production and worker-backed operation. |
| `GEMINI_API_KEY` | Gemini credential for the agent worker and optional Gemini search grounding. |
| `GH_TOKEN` | Least-privilege GitHub token used by the worker's skill discovery. |
| `KAVACHFLOW_AGENT_MANIFEST_SIGNING_KEY` | Stable Ed25519 key for signed delegation and agent messaging. |

Never commit API keys, passwords, signing keys, database credentials, session secrets, or production environment files.

## Repository map

```text
.
├── cmd/
│   ├── kavachflow/       # API and dashboard server
│   ├── agent-worker/     # queued agent worker
│   └── migrate/          # PostgreSQL migrations
├── internal/
│   ├── agentruntime/
│   ├── agenttools/
│   ├── api/
│   ├── auth/
│   ├── controlplane/
│   ├── dashboard/
│   ├── evidence/
│   ├── orchestration/
│   ├── platform/
│   ├── queue/
│   ├── sandbox/
│   ├── skills/
│   ├── webintel/
│   └── worker/
├── infrastructure/
│   ├── database/
│   ├── docker/
│   └── redis/
├── deploy/
├── examples/
└── .github/workflows/
```

## Engineering priorities

The next engineering milestones are intentionally focused on evidence and operational correctness:

1. Complete the PostgreSQL/Redis integration path in CI and validate migrations, role isolation, backup/restore, and recovery in a designated staging environment.
2. Prove worker execution boundaries on a real rootless-Docker host, including cgroup limits, network denial, artifact lifecycle, and cleanup.
3. Complete independent testing of authentication, approvals, SSRF handling, memory isolation, prompt-injection boundaries, and sandbox behavior.
4. Add representative evaluation suites for orchestration reliability, verifier calibration, and source/citation quality.
5. Grow an external contributor and maintainer community through reviewed issues, integrations, releases, and reproducible deployments.

## Contributing

Contributions are welcome under the project's [Apache-2.0 license](LICENSE). Please read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request and follow the [Code of Conduct](CODE_OF_CONDUCT.md). Report defects and propose changes through the repository's issue templates. Security-sensitive reports must follow [SECURITY.md](SECURITY.md), not a public issue.

## Documentation

- [Contributing guide](CONTRIBUTING.md)
- [Project governance](GOVERNANCE.md)
- [Maintainers and verified activity history](MAINTAINERS.md)
- [Support policy](SUPPORT.md)
- [Security boundary and vulnerability reporting](SECURITY.md)
- [Implementation review and production-readiness gates](RESEARCH_REVIEW.md)
- [Ecosystem role and evidence](ECOSYSTEM.md)
- [Research, architecture, and implementation plan](plan.md)
- [Changelog](CHANGELOG.md)
- [CI workflow](.github/workflows/ci.yml)
- [Release workflow](.github/workflows/release.yml)

## License and project status

KavachFlow's original project source is licensed under the [Apache License, Version 2.0](LICENSE). Third-party dependencies retain their respective licenses; see their upstream projects and package metadata for details.

The repository is open to public inspection and collaboration under this license. It remains an early-stage project with no published independent adoption or production case studies. A public repository and an open license do not imply production readiness, external security certification, or broad adoption.
