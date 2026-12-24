# Contributing to KavachFlow

Thank you for considering a contribution. KavachFlow is an early-stage project focused on the control-plane and execution foundations needed to run bounded, owner-controlled agent workflows.

Before contributing, read:

- [README.md](README.md) for the project scope and current limitations.
- [SECURITY.md](SECURITY.md) for security boundaries and vulnerability reporting.
- [GOVERNANCE.md](GOVERNANCE.md) for decision-making and maintainer responsibilities.

## Start with an issue

For bugs, include the affected commit, Go version, operating system, reproduction steps, expected behavior, actual behavior, and relevant sanitized logs. For proposed features or architectural changes, open an issue first so the scope, compatibility, security impact, and maintenance cost can be discussed.

Do not publish credentials, private data, production logs, or details of an unpatched vulnerability in a public issue.

## Development setup

- Go 1.26.12 or later.
- PostgreSQL and Redis for integration tests.
- A disposable test database whose name contains `test` or `ci`.

Clone the repository and run:

```bash
go test ./...
go test -race ./...
go vet ./...
go build -buildvcs=false ./...
```

For database and queue integration coverage, configure `KAVACHFLOW_TEST_DATABASE_URL` and `KAVACHFLOW_REDIS_ADDR`, then run `make test-integration`. Never point integration tests at a production or personal database. The three rootless-Docker integration tests are separate: configure both `KAVACHFLOW_SANDBOX_DOCKER_HOST` and `KAVACHFLOW_SANDBOX_TEST_IMAGE`; set `KAVACHFLOW_REQUIRE_ROOTLESS_SANDBOX=1` when the host must fail if that sandbox environment is unavailable.

## Pull-request expectations

Keep changes focused and explain:

1. The problem being addressed and why the change belongs in KavachFlow.
2. The design and behavior change, including API and migration compatibility.
3. Tests added or updated and the exact commands run.
4. Security, privacy, quota, operational, and deployment implications.
5. Any known limitation or follow-up work.

Include tests for behavior changes. Update documentation when configuration, APIs, migrations, permissions, task lifecycle, or operational behavior changes. Do not claim a check passed unless it was actually run.

## Security-sensitive changes

Changes to tool authorization, approvals, execution leases, agent delegation, memory scope, URL retrieval, credentials, sandboxing, artifact storage, or audit persistence require particular scrutiny.

- Preserve default-deny behavior.
- Never let model output, retrieved pages, skills, or agent messages grant capabilities.
- Keep credentials out of code, test fixtures, logs, and examples.
- Prefer explicit, narrowly scoped configuration.
- Add negative tests for denied, expired, replayed, malformed, and cross-agent cases where applicable.
- Do not silently weaken production startup checks or turn on sandbox/browser execution by default.

## Database migrations

Treat applied migrations as immutable. Add a new migration for schema changes and document rollout, rollback limitations, and runtime-role grants. Tests should cover migration order and transaction behavior where practical.

## Commit and review process

Use a concise imperative commit subject. A pull request should be reviewable as a coherent unit and should not combine unrelated formatting or dependency changes with behavior changes. Maintainers may request revisions, split a change, or decline work that is outside the project's scope or cannot be maintained safely.

All contributions are subject to the project's [Apache-2.0 license](LICENSE) and [Code of Conduct](CODE_OF_CONDUCT.md).
