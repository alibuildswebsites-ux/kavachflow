# KavachFlow

## Revised Research & Architecture Plan

**Status:** Production-hardening implementation in progress; local validation is green, but live staging and operational integrations remain mandatory before production deployment

**Research date:** November 9, 2026

**Implementation status:** Local control-plane and worker hardening is implemented and under verification: fail-closed API authentication, single-owner username/password login with scrypt password hashing, Redis-backed owner sessions, Secure HttpOnly cookies, CSRF checks and per-client login throttling, TLS startup gates, one-time lease-bound approvals, exact-action approval details and change requests in the dashboard, visible global kill-switch state and confirmed activation/resumption, PostgreSQL-authoritative kill/revocation state used by both API and worker with transactional audit, Redis quota state, atomic task claims and audited result persistence, a PostgreSQL transactional task outbox with idempotent Redis publication, durable PostgreSQL repositories and ADK sessions, bounded Redis worker recovery, pre-dispatch Gemini quota reservations, gateway-bound search and extraction, redirect-blocking/reserved-address URL checks, a rootless-only digest-pinned sandbox runner, encrypted credential storage, evidence checks, skill scanning and HTTP `Retry-After` propagation. Migrations `007-canonical-policy-state` and `008-evidence-retention` and their local rollback coverage are implemented; staging proof remains. Live staging, password rotation and rate-limit validation, remaining dashboard CRUD, worker-to-sandbox/browser wiring, signed manifests and disaster recovery remain open.

## 1. Executive decision

KavachFlow will be an open-source, owner-controlled autonomous-agent platform.

The central principle is:

> The AI may propose decisions, but the platform retains control of permissions, execution, memory, approvals, communication, and resource consumption.

Recommended baseline:

- Go backend and orchestration runtime.
- Google ADK Go for agent workflows.
- Official Google Gen AI Go SDK for Gemini access.
- Next.js and TypeScript dashboard.
- PostgreSQL for durable application state, audit history and canonical memory.
- Redis for queues, leases, caching and coordination.
- Dashboard-only approvals for the first release.
- Optional Gemini Google Search grounding when it is genuinely available within the free tier.
- Agent Reach as the free internet-routing and webpage-reading fallback.
- Agent Browser as an optional interactive-browser fallback.
- No mandatory paid search API, WhatsApp API, paid provider, automatic billing or quota circumvention.

“KavachFlow” is a provisional project name. Before public release, check GitHub, package registries, domains and trademarks. No name search can guarantee that a name has never been used.

### Implementation review status

| Phase | Local MVP status | Review note |
|---|---|---|
| 0 Technical validation | Local Go runtime, policy and provider adapters implemented | Live free-provider entitlement and VPS capability checks remain environment-dependent |
| 1 Control plane/database | PostgreSQL repository adapter, explicit migrations, current-role RLS, production runtime-role validation, atomic task-plus-outbox creation, and integration cases for outbox rollback/publishing added | Must be exercised by CI and against staging, including non-superuser migration and restore paths |
| 2 Permissions/approvals | single-owner scrypt password login, Redis sessions, CSRF-protected HttpOnly cookies, per-client login throttling, execution gateway and one-time approval consumption added | Password rotation, failed-login throttling and live Redis-backed session/recovery tests remain |
| 3 Parent/worker runtime | ADK Go v2 durable-session handler, transactional PostgreSQL outbox, outbox-ID-deduplicated Redis publication, task recovery, atomic task claims, lease gateway, structured Gemini and HTTP retry delays, bounded backoff/dead-letter stream added | Live retry/failover behavior, signed manifests and sandbox lifecycle integration remain |
| 4 Free Web Intelligence | Provider adapters, gateway-bound ADK search/fetch tools, PostgreSQL-backed search/fetch evidence, cross-process reads, local passage hashes, bounded evidence pagination, atomically audited owner create/delete, and opt-in bounded retention implemented locally | PostgreSQL retention rollback test still needs a live database; Agent Browser sandbox and 50-query benchmark remain |
| 5 Skills | Registry, content hashing and dangerous-script scan implemented | ADK SkillToolset loading and sandbox evaluation remain |
| 6 Persistent memory | Scoped service and PostgreSQL repository added | Derived-index deletion, retrieval benchmark and production isolation tests remain |
| 7 Credentials/quota | Project-aware Redis quota reservations guard web and Gemini requests; encrypted local vault primitive added | Secret Manager/KMS integration, exact provider reconciliation and staging limit calibration remain |
| 8 Hardening | Security headers, fail-closed startup, owner password authentication, database role checks, CI gates, bounded Compose service resources, and a rootless-only sandbox runner with digest-pinned images and confined workspaces added | Worker/browser lifecycle wiring, verified cgroup enforcement, backup/restore and independent penetration testing remain |

## 2. Research validation and corrections

### Confirmed or well-supported findings

- Google officially supports the Google Gen AI SDK for Go, Python, JavaScript/TypeScript and Java.
- ADK Go supports graph-based workflows, parallel execution, loop workflows, skills and human-in-the-loop confirmation primitives.
- Gemini rate limits are generally applied per Google Cloud project, not per API key.
- Google Search grounding returns structured grounding metadata and source links when available.
- Gemini API models and free-tier capabilities vary by model. Search grounding must be detected and configured rather than assumed.
- Agent Reach is a routing layer for internet capabilities; it is not itself one universal search index.
- Agent Browser is browser automation, not a search engine. It is useful for interactive and JavaScript-heavy pages but should not be the default search mechanism.

### Claims that must not be treated as established facts

- Generic HTTP benchmark results do not prove that Go agents will complete Gemini-powered work faster than Rust or Python agents.
- Exact Gemini model quotas, free-tier limits and pricing are not permanent architecture constants.
- Exact WhatsApp prices are market- and category-dependent and must not be hard-coded into the architecture.
- A citation demonstrates source retrieval, not source correctness or correct interpretation.
- Sophisticated memory systems are not automatically better than file search; retrieval quality must be tested on project-specific questions.

### Model policy

The model ID must be configurable. The platform will test the configured model during Phase 0 and record:

- Model availability.
- Function-calling support.
- Structured-output support.
- Free-tier status.
- Search-grounding support.
- RPM, TPM and RPD limits.
- Last successful request and last quota error.

Gemini 2.5 Flash-Lite is a possible free-tier search candidate according to current pricing documentation, but the platform must revalidate this during setup. Gemini 3 and newer search-grounding availability must not be assumed to be free.

## 3. Architecture

### 3.1 Control plane

The control plane owns:

- Owner authentication and sessions.
- Agent and task registry.
- RBAC and ABAC policy evaluation.
- Tool authorization.
- Approval requests and decisions.
- Resource leases and revocation.
- Gemini and web-search quota scheduling.
- Memory access and mutation.
- Audit events.
- Agent-to-agent communication permissions.
- Individual and global kill switches.

Agents may propose actions. They may not grant permissions, approve actions, change quotas, modify policy, or rewrite their own execution manifests.

### 3.2 Execution plane

Workers run in isolated rootless containers with:

- Separate workspaces or Git worktrees.
- CPU, memory, process and runtime limits.
- Default-deny network access.
- No unrestricted host mounts.
- No host Docker socket.
- No host credentials.
- Short-lived credentials obtained through a credential broker.
- Central cancellation and lease checks before every side effect.

Initially, this can be one modular Go application plus separate worker processes. The design must not require dozens of microservices at the beginning.

### 3.3 Main components

```text
Owner Dashboard
  Next.js + TypeScript
  Overview · Agents · Tasks · Approvals · Memory · Skills
  Tools & Permissions · API Keys · Activity · Settings

Platform API
  Go HTTP API · authentication · task lifecycle · SSE streaming

Control Plane
  policy engine · approval broker · quota scheduler
  memory service · audit service · communication broker

Parent Orchestrator
  Go + ADK Go
  task planning · delegation · coordination · verification

Worker Agents
  bounded parallelism · scoped tools · scoped memory

Web Intelligence Service
  Gemini Search grounding · Agent Reach · optional Agent Browser

Execution Workers
  rootless containers · isolated workspaces · restricted egress

PostgreSQL + Redis
```

## 4. Owner control and permissions

Use RBAC for platform administration and ABAC for resource-level authorization.

Permission hierarchy:

1. Platform.
2. Agent.
3. Workspace.
4. Resource.
5. Operation.
6. Exact action and arguments.

Default policy:

- Deny by default.
- Grant minimum necessary scope.
- Separate read from write.
- Use network domain allowlists.
- Require explicit grants for destructive operations.
- Make grants revocable during execution.
- Prevent agents from changing their own policies.
- Check policy and execution lease immediately before each side effect.

Every tool operation passes through:

1. Identity: actor, agent and task.
2. Authorization: tool, resource and operation scope.
3. Approval: whether owner confirmation is required.
4. Execution: sandbox and credential checks.
5. Audit: decision, result and usage.

### Kill switches

Individual agent kill switch:

- Cancels the task.
- Revokes the execution lease.
- Stops the worker and sandbox process.
- Blocks further tool operations.

Global kill switch:

- Stops new dispatch.
- Cancels active execution.
- Disables tool operations.
- Stops new model requests.
- Requires authenticated owner intervention before recovery.

## 5. Approval system

The first release will use dashboard approvals only. WhatsApp is deferred because it introduces business-account setup, template, policy and per-message cost requirements.

Approval flow:

```text
Worker proposes action
  -> policy engine
  -> allow, deny, or approval-required
  -> dashboard approval request
  -> approve, reject, or request changes
  -> exact action revalidated
  -> execution or cancellation
```

Approvals must be bound to:

- Agent identity.
- Task identity.
- Tool name.
- Normalized arguments.
- Target resources.
- Action fingerprint.
- Permission-policy version.
- Expiration time.
- One-time replay-prevention state.

An approval for one operation must never authorize a modified operation. Unanswered requests remain paused and never become approved by inactivity.

## 6. Multi-agent collaboration and conflict prevention

When a parent agent assigns two or more agents to one task, they may collaborate through platform-controlled channels.

### Worker isolation

- Each worker receives a signed execution manifest.
- Each worker uses a separate workspace, branch or worktree.
- Shared files require an explicit ownership claim.
- Workers cannot directly modify another worker’s workspace.
- No worker may merge directly into a protected integration branch.

### Communication broker

The broker supports typed messages:

- Task assignment.
- Finding.
- Question.
- Artifact reference.
- Conflict notice.
- Review request.
- Completion report.

Control messages require stronger authentication and authorization than ordinary findings. Messages include sender, recipient, task, timestamp, nonce, message type and integrity metadata.

### Artifact and conflict management

- Artifacts are immutable references with content hashes.
- File ownership claims expire and can be revoked.
- Overlapping edits are detected before merge.
- The parent or reviewer resolves conflicting changes.
- Shared-memory updates are proposals, not automatic global writes.
- Conflicting memory updates use versioning and optimistic concurrency.
- Failed or partial workers are reported honestly; the parent cannot declare success without verification.

## 7. Free web intelligence architecture

Search discovery, known-URL extraction and browser rendering are separate capabilities. Agent Reach is a capability router, not a universal search index. Agent Browser is browser automation, not a search provider.

KavachFlow will not require paid search APIs, billing setup or provider keys for its base installation. Optional keyed providers may be added later but must never be required for startup.

The platform will detect free capabilities at runtime and degrade honestly.

### 7.1 Search routing order

1. Exa hosted MCP for normal general-web discovery, when its anonymous rate-limited endpoint is healthy.
2. Jina Search only when an approved free API key is configured.
3. Agent Reach and specialized public sources such as GitHub, RSS and official APIs.
4. Gemini 2.5 Flash-Lite grounding only when explicitly enabled and verified free.
5. Agent Browser only for interactive or JavaScript-heavy pages.
6. If no approved route succeeds, report that live web search is unavailable.

The platform must never silently hallucinate current information or automatically activate paid billing.

### 7.2 Gemini Search adapter

Use the official Google Gen AI Go SDK and the built-in Google Search tool when supported.

The adapter must:

- Preserve grounding metadata and source links.
- Track grounded searches separately from model requests.
- Enforce project-level free limits.
- Stop when the free quota is exhausted.
- Never enable billing automatically.
- Never rotate accounts to evade limits.
- Fall back to Agent Reach.

Google Search grounding is model- and tier-dependent. Gemini 3.5 Flash-Lite must not be treated as having free API grounding. Gemini 2.5 Flash-Lite is an optional search-specialist model and must be revalidated during Phase 0. AI Studio testing is not proof of API Free Tier entitlement.

### 7.3 Agent Reach adapter

Agent Reach is a capability and routing layer, not the general search provider.

It should provide:

- Public URL reading.
- RSS and Atom retrieval.
- Available public platform searches.
- Backend capability detection.
- Source URL and retrieval timestamp preservation.
- Graceful failure when a backend is unavailable.

The platform must distinguish Agent Reach installation from the health of each individual backend. The current VPS has Agent Reach 1.5.0, Jina Reader and RSS available, Exa inactive and Agent Browser absent.

### 7.4 Provider roles

| Capability | Provider | Role |
|---|---|---|
| General discovery | Exa hosted MCP | Primary candidate; anonymous, rate-limited hosted search/fetch |
| Secondary discovery | Jina Search | Optional; requires an explicitly supplied free API key |
| Known URL extraction | Jina Reader | Default no-key extractor at lower limits |
| Alternative extraction | Exa `web_fetch_exa` | Optional alternative to Jina Reader |
| Specialized sources | GitHub CLI/API, RSS and official APIs | Prefer for authoritative source types |
| Dynamic pages | Agent Browser | Optional isolated browser worker |
| Main reasoning | Gemini 3.5 Flash-Lite | Does not depend on Search grounding |

### 7.5 Search, content and browser interfaces

```text
SearchProvider
  Search(ctx, request) -> response
  Health(ctx) -> provider health

ContentProvider
  Fetch(ctx, request) -> response
  Health(ctx) -> provider health

BrowserProvider
  Open(ctx, request) -> response
  Health(ctx) -> provider health
```

Do not turn Agent Browser into an automatic search-engine scraper merely because a search provider fails. Use it for rendering or controlled navigation after discovery.

### 7.6 Agent Browser adapter

Agent Browser is browser automation, not a search index. It is optional and should be used only for:

- Public search-engine navigation.
- JavaScript-rendered pages.
- Pagination and interactive public pages.
- Pages inaccessible to normal HTTP readers.

Browser workers must have:

- No platform credentials.
- Default-deny egress.
- Domain allowlists.
- Download restrictions.
- Runtime and process limits.
- No automatic login, form submission, posting, purchasing or other side effects.

### 7.7 Search tools exposed to agents

- `search_web`
- `search_news`
- `search_docs`
- `search_rss`
- `open_url`
- `extract_page`
- `verify_claim`
- `deep_research`

All providers return a normalized `SearchResult`:

```text
query
provider
title
url
domain
snippet
extracted_text
published_at
retrieved_at
citation_id
content_hash
quota_source
status
```

### 7.8 Search workflow

1. Classify whether live web access is needed.
2. Rewrite the request into focused queries.
3. Apply domain, date, language and geography constraints.
4. Route to the first available free backend.
5. Deduplicate and canonicalize URLs.
6. Open relevant sources.
7. Extract relevant passages.
8. Compare sources and search for contradictions.
9. Synthesize only supported claims.
10. Return inline citations and retrieval times.
11. Persist the search trace and evidence set.

### 7.9 Web security

Retrieved pages are untrusted data. The platform must:

- Prevent page text from changing permissions or invoking tools.
- Block localhost, private networks and cloud metadata endpoints.
- Validate redirects.
- Limit downloads, page size and crawl depth.
- Scan downloaded files.
- Log queries, URLs, citations and failures.
- Preserve source provenance and content hashes.
- Require owner approval for browser side effects.

## 8. Persistent memory

PostgreSQL is the canonical memory store. Markdown export is supported, but Markdown is not the authoritative database.

Memory scopes:

- Owner-global.
- Workspace.
- Project.
- Parent orchestrator.
- Agent-private.
- Task-private.

Memory categories:

- User preferences.
- Workspace knowledge.
- Project decisions.
- Episodic task outcomes.
- Procedural lessons.

Workers may propose shared memories. The parent or owner validates them before publication.

Memory records require:

- Creator.
- Source task.
- Scope.
- Confidence.
- Provenance.
- Version.
- Created and updated timestamps.
- Sensitivity scan result.

Never persist API keys, passwords, access tokens, recovery codes or secret environment variables. Deletion must remove canonical records, vectors, indexes and caches.

Start with PostgreSQL full-text search. Add local embeddings and pgvector only after a project-specific retrieval benchmark demonstrates value.

## 9. Skills

Skills use the Agent Skills format:

```text
skills/
  frontend-design/
    SKILL.md
    references/
    scripts/
```

Skill workflow:

1. Discover candidate skills.
2. Inspect source, metadata and dependencies.
3. Scan content and scripts.
4. Record repository, commit SHA, version and content hash.
5. Review compatibility and required permissions.
6. Pin the approved version.
7. Load through ADK SkillToolset.
8. Keep skill instructions separate from actual tool authorization.

External skill content remains untrusted and cannot grant itself access.

## 10. Gemini credentials and quota

Use an encrypted backend credential vault. The database stores secret references, not plaintext credentials.

Support multiple projects only for legitimate separation, such as development, staging and production. Keys in one project share that project’s quota.

Quota scheduler responsibilities:

- Track RPM, TPM and RPD.
- Prioritize interactive, normal and background tasks.
- Estimate usage before dispatch.
- Record actual response usage.
- Respect retry delays.
- Apply exponential backoff with jitter.
- Prevent retry storms.
- Pause resumably when quota is exhausted.

No automatic paid-model fallback, billing activation, account rotation or quota circumvention.

## 11. Public interfaces

Initial stable contracts:

- `Task`: objective, acceptance criteria, dependencies, status and workspace.
- `AgentManifest`: identity, role, tools, permissions, memory scopes, model, budget and expiry.
- `ToolRequest`: agent, task, tool, normalized arguments, resources and risk class.
- `AuthorizationDecision`: allow, deny or approval-required with policy version.
- `ApprovalRequest`: exact action fingerprint, preview, resources and expiry.
- `WorkerResult`: status, summary, artifacts, verification, usage, blockers and memory proposals.
- `ArtifactRef`: artifact ID, workspace, commit or content hash and provenance.
- `MemoryProposal`: scope, source task, content, confidence and sensitivity result.
- `QuotaLease`: project, model, estimated usage, priority and expiry.
- `SearchResult`: query, provider, URL, extracted evidence, timestamps and citation ID.
- `AuditEvent`: actor, task, tool, resource, policy decision, approval, result and usage.

## 12. Dashboard

Navigation:

- Overview.
- Agents.
- Tasks.
- Approvals.
- Memory.
- Skills.
- Tools & Permissions.
- API Keys.
- Web Research.
- Activity & Audit.
- Settings.

The Web Research view displays:

- Current backend availability.
- Gemini grounding status and free quota.
- Agent Reach availability.
- Agent Browser availability.
- Queries and providers used.
- Sources opened and rejected.
- Citations and evidence.
- Cached versus live results.
- Prompt-injection warnings.

## 13. Implementation roadmap

### Phase 0 — Technical validation

- Verify Go and ADK Go.
- Verify official Gen AI Go SDK.
- Test Gemini authentication and model availability.
- Test free Gemini Search grounding where available.
- Detect Agent Reach capabilities.
- Detect Agent Browser availability.
- Test public URL, RSS and documentation retrieval.
- Establish baseline quotas and failure behavior.
- Complete KavachFlow repository, package, domain and trademark checks.

**Deliverable:** validated runtime, free-search capability report and architecture decision record.

### Phase 1 — Control plane and database

- Go API.
- PostgreSQL.
- Redis.
- Owner authentication.
- Agent and task registry.
- Initial permissions model.
- Quota ledger.
- Append-only audit events.
- Initial dashboard.

**Deliverable:** centralized administrative backend.

### Phase 2 — Permissions, approvals and emergency controls

- RBAC and ABAC.
- Tool registry.
- Resource permissions.
- Dashboard approval broker.
- Pause/resume execution.
- Agent and global kill switches.
- Revocation and audit logging.

**Deliverable:** no unauthorized or policy-gated execution.

### Phase 3 — Parent and worker runtime

- Parent orchestrator.
- Task decomposition.
- Signed manifests.
- Bounded parallel workers.
- Communication broker.
- Separate workspaces.
- Artifact ownership.
- Conflict detection and merge review.
- Structured worker reports.

**Deliverable:** safe multi-agent collaboration.

### Phase 4 — Free Web Intelligence Service

- Normalized search interfaces.
- Gemini Search adapter.
- Agent Reach adapter.
- Optional Agent Browser adapter.
- URL reading and extraction.
- Durable citation/evidence persistence for search snippets and fetched page passages, including query/provider/time and a locally computed SHA-256 digest.
- Free quota tracking.
- SSRF and content safety controls.

**Deliverable:** useful web research without paid setup.

Current implementation note: the API and worker persist evidence through the PostgreSQL repository. Evidence reads query the shared repository so worker-created sources are visible to the API without restarting it. The list endpoint returns at most 100 records per request. Owner creation/deletion and their audit events now commit in one repository transaction. Retention is enabled only when the owner explicitly sets `KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE`; it deletes deterministic bounded batches and writes one audit event per deleted source in the same PostgreSQL transaction. A tagged integration case verifies bounded deletion, one audit event per deleted source, and rollback when audit insertion is denied; it passed on disposable PostgreSQL 16. Redis integration tests (session store, policy/audit relay and queue) also passed on Redis 7. Live staging validation remains required. Claim checking is currently a case-insensitive substring check against the retained passage; it is a traceability aid, not semantic entailment verification. Production still requires staging execution of the integration suite, bulk project/agent deletion, SSRF and outbound-network staging tests, and the 50-query retrieval/citation benchmark.

Browser note: the upstream CLI supports CDP-driven navigation and interactive actions, downloads, storage and JavaScript. KavachFlow reports it as configured but unavailable, does not execute it for health checks, and keeps `Open` disabled until browser isolation and policy enforcement are implemented and tested.

### Phase 5 — Skills

- Discovery.
- Compatibility analysis.
- Security scanning.
- Pinning and registry.
- ADK SkillToolset loading.

### Phase 6 — Persistent memory

- Scoped memory service.
- Proposals and validation.
- Full-text retrieval.
- Provenance and versioning.
- Dashboard management.
- Export and deletion.

### Phase 7 — Credentials and quota management

- Encrypted key references.
- Project-aware ledgers.
- Priority scheduling.
- Backoff and resumable pause.
- Usage reporting.

### Phase 8 — Reliability and security hardening

- Permission escape testing.
- Approval bypass testing.
- Prompt-injection testing.
- Memory leakage and poisoning tests.
- Inter-agent privilege-escalation tests.
- Quota exhaustion simulations.
- Sandbox tests.
- Backup and recovery.
- Observability and deployment hardening.

## 14. Acceptance criteria

The platform is not production-ready until:

- Unauthorized tools and resources are denied server-side.
- Agents cannot modify permissions, budgets or policies.
- Approval is required for configured high-risk actions.
- Approvals are bound to exact actions and cannot be replayed.
- Revocation stops running work at an enforced lease boundary.
- Multiple workers can collaborate without unrestricted context sharing.
- Overlapping edits are detected before merge.
- Worker claims are independently verified.
- Memory scopes are enforced and deletion removes derived data.
- Free web search works without paid-provider setup.
- Gemini search falls back safely when free quota is unavailable.
- Agent Reach and Agent Browser failures are visible and non-fatal.
- Citations map to retrieved evidence.
- Search content cannot authorize tools or alter policy.
- Private-network and metadata URLs are blocked.
- No credential appears in prompts, memory, logs or frontend responses.
- Quota exhaustion pauses work without retry storms.
- Every sensitive operation has an audit trail.

## 15. Sources

- [Google Gen AI SDKs](https://ai.google.dev/gemini-api/docs/libraries)
- [ADK Go quickstart](https://github.com/google/adk-docs/blob/main/docs/get-started/go.md)
- [ADK Skills documentation](https://github.com/google/adk-docs/blob/main/docs/skills/index.md)
- [Gemini API rate limits](https://ai.google.dev/gemini-api/docs/rate-limits)
- [Gemini API pricing and free-tier tool limits](https://ai.google.dev/gemini-api/docs/pricing)
- [Gemini Google Search grounding](https://ai.google.dev/gemini-api/docs/generate-content/google-search)
- [Gemini API tools](https://ai.google.dev/gemini-api/docs/tools)
- [Gemini API URL context](https://ai.google.dev/gemini-api/docs/url-context)
- [OWASP Prompt Injection Prevention](https://cheatsheetseries.owasp.org/cheatsheets/LLM_Prompt_Injection_Prevention_Cheat_Sheet.html)
- [OWASP AI Agent Security](https://cheatsheetseries.owasp.org/cheatsheets/AI_Agent_Security_Cheat_Sheet.html)
- [WhatsApp Business Platform pricing](https://whatsappbusiness.com/products/platform-pricing/)
- [Exa hosted MCP server](https://github.com/exa-labs/exa-mcp-server)
- [Exa Search API](https://exa.ai/docs/reference/search)
- [Jina AI Reader and Search](https://docs.jina.ai/)
- [Agent Browser](https://github.com/vercel-labs/agent-browser)
- [PostgreSQL row-level security](https://www.postgresql.org/docs/current/ddl-rowsecurity.html)
- [Redis Streams](https://redis.io/docs/latest/develop/use-cases/streaming/)
- [Docker rootless mode](https://docs.docker.com/engine/security/rootless/)
- [Docker rootless resource-limit requirements](https://docs.docker.com/engine/security/rootless/tips/)
- [Docker seccomp profiles](https://docs.docker.com/engine/security/seccomp/)
- [Docker Compose service resource controls](https://docs.docker.com/reference/compose-file/services/)
- [Docker JSON log rotation](https://docs.docker.com/engine/logging/drivers/json-file/)
- [PostgreSQL official image and PGDATA volume paths](https://github.com/docker-library/docs/blob/master/postgres/README.md)
- [OpenTelemetry Go instrumentation](https://opentelemetry.io/docs/languages/go/instrumentation/)

## 16. Execution snapshot and next implementation order

The local implementation now has a bounded ADK worker, durable PostgreSQL sessions,
atomic task claims, PostgreSQL-authoritative kill/revocation state and shared Redis quota controls, a loopback-only local
Compose stack with a migration job, unauthenticated liveness/readiness probes, and
gateway-authorized search and URL extraction. Task rows, dispatch outbox records and
creation audit events now commit in one PostgreSQL transaction; a retrying Redis relay
records publication and reuses the outbox ID to avoid duplicate stream entries.
The worker stores results as `awaiting_verification`; it does not execute filesystem,
terminal, browser interaction or deployment side effects. The Redis token ledger is an
estimate and reserves input usage before dispatch. Google states that Gemini limits vary
by model, are project-scoped, and that RPD resets at midnight Pacific; provider responses
remain authoritative.

The repository is **not production-ready**. The next work should be executed in this order:

1. **Canonical emergency policy state:** implemented locally in migration `007` and repository
   transactions that pair global kill-switch/per-agent revocation changes with their audit event.
   Both API and worker now use the PostgreSQL-backed state. A code review caught and corrected
   the worker's legacy Redis policy wiring.
   Missing rows and repository errors deny execution. Unit tests pass; run the new restricted-role
   PostgreSQL migration and rollback cases in CI/staging, and test database recovery before
   connecting the browser or worker to side-effecting tools.
2. **Database/queue staging:** run the base schema and migrations 002–008 on real PostgreSQL and Redis; use a restricted
   runtime database role (the migration binary accepts separate `MIGRATOR_DATABASE_URL`),
   verify RLS and transaction behavior, test task claim/replay, Redis failover,
   pending-message recovery and dead-letter replay, and complete backup/PITR restoration. A
   GitHub Actions job now provisions ephemeral PostgreSQL 18 and Redis 8 services and runs the
   tagged integration suite, including restricted-role migration and outbox transaction cases;
   the remote GitHub Actions run remains outstanding.
3. **Execution isolation:** the runner now rejects rootful Docker, Docker without cgroup v2 and
   systemd, mutable/unallowlisted images,
   runtime image pulls, host workspaces outside its configured root, and runtime limits above 30 minutes; it applies no-network,
   read-only-root, non-root, built-in seccomp, memory/swap, CPU, PID and tmpfs limits. The worker remains unconnected
   to it, and the writable host workspace has no per-run disk quota yet. Next implement and test
   bounded workspace storage and explicit artifact export (Docker's writable-layer size flag
   does not quota a bind mount; bounded tmpfs is ephemeral and memory-charged), verify rootless
   Docker's delegated cgroup controllers and seccomp behavior
   in staging, integrate only the authorized browser-read path, and test private-network egress, browser
   session isolation and downloads. Keep file/terminal/browser side-effect tools disabled until
   the independent verifier and approval broker are in the execution path.
4. **Retry and quota control:** SDK-level model retries are disabled so each upstream request
   passes the shared quota gate. Gemini structured `RetryInfo` delays are persisted
   beside pending Redis entries and combined with capped exponential backoff and event-specific
   jitter. Upstream HTTP `Retry-After` delta-seconds and HTTP-date values are now bounded,
   propagated through search-provider fallback, exposed on the HTTP API, and persisted for
   worker retries. Verify this against live Redis/Gemini/provider 429s, prevent task restart
   storms, and reconcile estimates against actual model usage and AI Studio limits.
5. **Identity and secrets:** single-owner username/password login with scrypt password-hash validation,
   Redis-backed opaque sessions, CSRF-protected HttpOnly/Secure cookies, same-origin login checks
   and bounded per-client login attempts are implemented. Next test password rotation, rate-limit
   behavior, session expiry/revocation and recovery in staging. Successful session creation is
   audited before its cookie is issued; logout revokes the session and audits the decision.
   Integrate managed KMS/Secret Manager for credentials.
6. **Owner interface and audited mutations:** permission changes, approval lifecycle (request,
   decision, expiration and one-time consumption), and owner agent/memory/skill writes now pair
   state and audit in repository transactions. Worker result memory, the task transition to
   `awaiting_verification`, and its output audit now commit together; worker failure audit writes
   fail closed, and failed task requeue persistence is surfaced. Lease creation and tool
authorization also fail closed when audit persistence is unavailable. Global kill-switch and
agent-revocation state now commit with audit events in PostgreSQL. Run the tagged policy-state
rollback cases in CI/staging; complete dashboard CRUD and real-time task/approval status, add
   revocation and quota health views, and surface all durable-write errors.
7. **Web research acceptance:** search/fetch evidence persistence, shared cross-process reads,
   local passage hashes, bounded API pagination and transactionally audited owner evidence create/delete are implemented.
   Owner-configured bounded retention is implemented locally with per-source transactional audit writes; run its rollback integration case against PostgreSQL. Benchmark Exa/Jina against the 50-query set, validate redirects/DNS rebinding/SSRF at the network boundary, and test Agent Browser only in its isolated worker.
8. **Memory and skills:** verify scoped memory in PostgreSQL, provenance, poisoning defenses,
   and deletion of all derived data; complete skill dependency/SAST scanning and pinned-manifest
   execution in the sandbox.
9. **Operations and release:** add OpenTelemetry export, structured redacted logs, alerting,
   backup monitoring, restore and incident runbooks, CI security scans, independent penetration
   tests, and a signed release/deployment pipeline.

   CI hardening now pins official checkout/setup-go actions to their verified full commit SHAs,
   configures weekly Dependabot updates for GitHub Actions and Go modules, and runs govulncheck
   v1.9.0. The scan identified two fixed `x/net/html` advisories and an OpenPGP advisory in the
   transitive `x/crypto` module. The dependencies were updated to the versions listed by the Go
   vulnerability database, and a fresh scan reported no vulnerabilities. SAST, image scanning,
   signing and independent testing remain open.

### Local verification status

- `go test -p 1 ./...`: passed after evidence persistence, pagination and browser-readiness changes.
- `go test -race -p 1 ./...`: passed.
- `go vet -p 1 ./...`: passed.
- `go build -p 1 -buildvcs=false ./...`: passed.
- Owner evidence create/delete APIs use repository transactions for record and audit writes; API regression coverage passes locally. PostgreSQL rollback cases are compiled but not live-run without a test database.
- Owner permission changes use one repository operation for the permission row and audit event; local API/store tests pass, and a PostgreSQL rollback case is included but awaits a live test database.
- Approval requests, decisions, expirations and one-time consumption pair their state changes with audit writes; local behavior is covered, and PostgreSQL audit-failure rollback coverage awaits a live test database.
- Owner agent creation, memory create/delete and skill registration now pair the row mutation and audit event in one repository transaction; API coverage passes locally and tagged PostgreSQL rollback tests await a live test database.
- Worker result memory, task status transition and output audit now commit atomically; worker failure audit writes fail closed. Local behavior passes, while PostgreSQL audit-failure rollback coverage awaits a live database.
- Dashboard authentication now uses the configured single-owner username/password and a scrypt password hash, with Redis-backed opaque sessions. Browser API writes require a session-bound CSRF header; session cookies are HttpOnly, SameSite Strict and Secure behind the trusted HTTPS proxy. Password rotation, throttling, Redis outage/failover and production TLS validation remain staging requirements.
- Final local verification after the policy-state changes: race tests and vet passed; tagged integration suite passed with external-service cases skipped; full build, module consistency, whitespace checks and JavaScript syntax passed. Running with `KAVACHFLOW_REQUIRE_INTEGRATION=1` correctly failed because PostgreSQL and Redis are unavailable locally.
- PostgreSQL now stores emergency kill/revocation state and its audit event transactionally. The unit path passes; new tagged integration cases cover restricted-role reads, state changes and audit-failure rollback but require the CI/staging database to execute.
- Sandbox startup now rejects rootless Docker when it reports anything other than cgroup v2 plus the systemd driver; tests cover both rejected configurations. This is a precondition check only: delegated controllers and effective runtime limits still require inspection on a staging host.
- Tagged PostgreSQL/Redis integration packages compiled and ran; live PostgreSQL and Redis service cases skipped because neither service is available locally.
- CI YAML parsed successfully. No Git remote is configured, so the GitHub Actions workflow has not run remotely.
- `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...`: passed after updating `x/net` to
  v0.62.0 and `x/crypto` to the Go vulnerability database's listed pseudo-version; no vulnerabilities found.
- CI now uses full-SHA pins for checkout/setup-go, Dependabot updates those pins and Go modules,
  and runs the same pinned govulncheck command. Workflow execution on the project repository
  remains unverified because no Git remote is configured.
- Read-only VPS diagnostic: reachable host has public listeners on ports 80/443 and no Docker,
  Podman, `psql`, or `redis-cli`; root filesystem was 68% used (16 GB free). No deployment or
  mutation was performed. Provision or
  designate a staging host with the required services, then repeat the staging gates above.
- Live PostgreSQL/Redis/provider checks remain unrun because required services and credentials
  are unavailable. Production approval remains blocked pending staging evidence.
- `go test -tags=integration ./...` compiled and passed with the integration cases skipped because
  PostgreSQL and Redis are not available locally. This is not evidence of live integration success.
- A PostgreSQL/Redis CI workflow is present, but this worktree has no configured Git remote, so
  there is no remote workflow result yet.

### Live task-flow validation — 2026-11-13

- Fixed the PostgreSQL task-list scanner and added a real PostgreSQL regression fixture; the upgrade integration fixture now applies migration 020. Full platform PostgreSQL integration tests pass on an isolated PostgreSQL 16 cluster.
- The verifier now uses the ADK `OutputSchema` path and a simplified Gemini-compatible schema, while application-level evidence/schema checks remain strict. The live smoke retry reached Gemini but received a transient 503 high-demand response; it remained `needs_owner` and was not auto-approved.
- Deployed API and worker binaries; both services are active and enabled at boot. The worker consumed four pre-existing queued test tasks; all remain awaiting owner review. Playwright confirmed all four are visible and the smoke output was persisted.
- Full unit, race, vet, JavaScript syntax, formatting and diff checks pass. Remaining worker prerequisites: dedicated `GH_TOKEN` for GitHub skill operations and explicit rootless-Docker sandbox provisioning for isolated code execution.

### Dashboard structural and responsive hardening — 2026-11-13

- Applied the installed UI/UX skill set; preserved KavachFlow's established editorial type, warm paper surfaces and green identity instead of replacing them with a generic template.
- Reworked dashboard orientation around owner attention, execution stages, verification and latest task activity; all counts use the existing overview response.
- Added skip navigation, focus management, semantic navigation links, scrollable accessible table regions, busy state, refresh and unsaved-form protection.
- Fixed phone, 320px, tablet, desktop and short-landscape layout behavior; increased primary action/input targets and retained reduced-motion handling.
- Playwright validated 320×720, 390×844, 768×1024, 1024×768 and 844×390; no viewport overflow found. Mobile link routing, More menu, history, keyboard skip link, theme switching and focus behavior verified. Browser console had zero errors/warnings. Owner-protected workflows were not exercised because the Playwright session was anonymous.
- Full Go tests, vet, JavaScript syntax, diff check and production build passed. API/dashboard binary deployed; health and readiness checks passed. Rollback backup: `/opt/kavachflow/kavachflow.pre-ui-final-20261113`.

## Follow-up — 2026-11-14

- Mobile Tasks surfaces now explicitly fill the available viewport, the dock is opaque, and the stylesheet URL is versioned to prevent stale mobile browser CSS.
- Parent specialist delegation now rejects source-backed research manifests that grant `search_web` without `open_url`.
- Parent runtime no longer exposes ephemeral agent-message tools; it should use the durable child-report resume path.
- Worker model-call budget is now loaded as 16 by the running service (previous process still had 8).
- Verified: full Go suite, race suite, vet, diff checks, and Playwright responsive viewport checks (320, 390, 508, 834 portrait, 844x390 landscape).
- Not yet verified live: authenticated owner task creation and a new end-to-end Gemini parent→specialist→parent-review run. Current Playwright browser is signed out. The existing paper task remains awaiting owner verification; the accepted smoke-test root task is preserved as recorded.

### Chat-first orchestration workspace — 2026-11-15

- The root dashboard route is the primary parent-orchestrator chat. Owner task submission remains a single natural-language composer; task/agent management screens remain available as secondary management surfaces rather than separate work-submission flows.
- The transcript includes the owner prompt, parent status, parent runtime configuration, delegated child tasks and their actual profiles/skills, signed agent-to-agent requests/replies, saved results, skill discovery/install evidence, web research activity, approvals and merge/file-claim activity.
- Added task-tree-scoped bulk queries for descendant tasks, agent messages, audit events and latest outputs. The API is bounded and reports truncated views.
- The transcript deliberately distinguishes tool authorization from tool completion, successful operations from failed operations, and approved skills available to an agent from skills it actually used. It does not expose internal model reasoning.
- Research and skill-install failures are now persisted as bounded, redacted audit activity and rendered in the chat.
- Visual changes preserve the existing KavachFlow theme and Instrument Serif/Inter typography. Final deployment remains gated on a full test pass, backup-first API/worker replacement, and Playwright validation at desktop and mobile widths. Authenticated production transcript testing still requires an owner-authenticated browser session.

- Final chat-timeline-v2 deployment: API SHA-256 `8da3de9bbaeba650b9291d1851fcf8a1a78b382ffd234d44c1bb02fcc86355ef`; API rollback copy `/opt/kavachflow/kavachflow.pre-chat-timeline-v2-20261115-094820`. Worker remains SHA-256 `85c704520093b28c3ab19e363d886459dcd341a4ae6feb4dd9923619c189b3d4` and active.
- Full Go tests, race tests, vet, build, JavaScript syntax and diff checks pass. Playwright mock-fixture transcript test exercises parent setup, skill discovery/install, two specialists, agent request/reply, outputs, history, new conversation, multiline composer and six responsive viewports. Fixture was loopback-only and removed.
- Production public shell/asset/health checks pass; production owner browser remains signed out, so authenticated live conversation interaction and a new LLM end-to-end workflow are intentionally not claimed as verified. No production task was created or changed.
