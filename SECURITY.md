# KavachFlow security boundary

The local MVP is safe for development demonstrations, not production deployment.

Implemented in the binary:

- server-side default-deny tool policy;
- single-owner username/password login with a bounded scrypt password-hash verifier;
- fail-closed authentication on all API routes outside development;
- unauthenticated health probes expose only liveness/readiness state, not dependency error details;
- opaque Redis-backed owner sessions with `HttpOnly`, `Secure`, `SameSite=Strict` cookies;
- session-bound CSRF checks, same-origin login checks and per-client login throttling;
- loopback binding and TLS startup gates;
- exact, expiring, one-time approval records;
- secret-pattern rejection before memory persistence;
- public URL SSRF checks for loopback, private, link-local, reserved, mapped and metadata addresses, plus no-follow provider HTTP clients;
- provider health visibility and no paid fallback;
- PostgreSQL-backed audit records; the supported runtime role is granted read/insert access rather than update/delete access. This is an application/database permission boundary, not tamper-proof or immutable storage against privileged database administrators;
- browser provider disabled until isolated browser policy is configured.
- agent sandbox policy validation requiring rootless Docker, an allowlisted digest-pinned image,
  a workspace confined beneath an explicit root, no network, read-only root, built-in seccomp,
  no-new-privileges, dropped capabilities, non-root execution and finite resource/runtime limits;
  runner startup also rejects Docker without cgroup v2 and the systemd cgroup driver. Staging must
  verify that CPU, memory and PID controllers are delegated and effective for actual containers;
- the bounded ADK worker requires PostgreSQL, Redis and a Gemini credential in production;
  task events are acknowledged only after durable output/status writes.
- PostgreSQL transactionally stores global kill and agent revocation state with audit events;
  missing state and database errors deny protected execution. Redis is used for queues and quota
  counters, not as the authority for emergency execution controls.
- task claims prevent concurrent duplicate model runs, with bounded recovery for stale claims.
- active and dead-letter streams are never approximate-trimmed during task publication.

Production requirements before external exposure:

- run the PostgreSQL adapter against staging with migrations, transactions and row-level security;
- use an API/worker login without superuser, `BYPASSRLS`, `CREATEROLE`, `CREATEDB`, replication, schema creation, application-table ownership, or migrator-role membership; grant `kavachflow_runtime` and validate it at startup; do not treat a custom session setting as database identity;
- run Redis Streams workers with consumer recovery and durable leases;
- validate password rotation, login throttling, TLS proxy trust, session expiry/revocation and Redis failover against staging;
- run workers in rootless containers with seccomp, read-only mounts and explicit egress;
- add independent security testing for SSRF redirects, prompt injection, memory poisoning,
  approval replay, cross-agent leakage and sandbox escape;
- configure TLS, backups, key references and an OpenTelemetry collector.
- verify migration `007-canonical-policy-state` and PostgreSQL recovery; emergency state must
  remain denied when the row is absent or PostgreSQL is unavailable.
- bind approval use to the exact agent/task lease and verify one-time consumption in staging;
- independently test the ADK worker handler and require acknowledgement only after durable, gateway-authorized success;
- test quota retry timing against provider 429 `Retry-After` details and verify model/project limits in staging;
- keep the development-only bearer-token path disabled on exposed deployments; rotate the owner password and test recovery controls.


## Reporting a vulnerability

Do not disclose an unpatched vulnerability in a public issue, discussion, pull request, or commit. Use GitHub's **Security** tab and **Report a vulnerability** private advisory flow for this repository. Include the affected commit or release, impact, preconditions, and a minimal reproduction where safe. Do not include live credentials, personal data, or unrelated production information.

Maintainers will coordinate acknowledgement, reproduction, remediation, and a disclosure timeline according to severity and maintainer capacity. There is currently no guaranteed response-time SLA and no formally supported stable release line. Please include a safe contact path in the private report so maintainers can coordinate follow-up.

Security fixes should be documented in a release or security advisory after a fix is available. Do not imply that a local test suite or this policy is a substitute for independent security testing.
