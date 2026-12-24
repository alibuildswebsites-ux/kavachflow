# KavachFlow's place in the agent ecosystem

## The problem it targets

Agent SDKs and model APIs provide reasoning and tool-calling primitives. Applications that operate agents over time still need to decide how to represent tasks, persist state, scope tools, coordinate workers, request human approval, recover interrupted work, and record which decisions were made.

KavachFlow focuses on that application-level layer. It is designed to sit around an agent runtime rather than replace the runtime or the model provider.

## Integration points

| Ecosystem component | KavachFlow's role |
| --- | --- |
| Google ADK for Go | Runs bounded model-driven agent sessions in the worker runtime. |
| Google Gen AI Go SDK | Connects the current worker runtime to Gemini. |
| PostgreSQL | Stores durable task, policy, audit, evidence, and session state. |
| Redis Streams | Delivers worker events and supports bounded recovery. |
| Agent Skills (`SKILL.md`) | Discovers, reviews, installs, and exposes approved skill instructions through a registry. |
| HTTP APIs | Exposes the owner-facing control plane and operational endpoints. |
| Rootless Docker | Optional isolation boundary for a constrained command-execution tool. |

These are integration points implemented in this repository, not endorsements or formal partnerships with the upstream projects.

## Example problem domains

KavachFlow is intended to be useful for workflows where a single owner needs model-assisted work but does not want the model itself to own permissions or completion state:

- source-backed research with stored retrieval provenance and owner review;
- multi-step engineering tasks delegated to constrained specialist workers;
- internal knowledge or repository workflows that need durable task state;
- controlled automation where an operation must wait for a human approval; and
- local agent experimentation where the operator wants inspectable policy and execution boundaries.

These are target use cases. This repository does not currently publish independent customer deployments, monthly active users, download counts, benchmark results, or production case studies.

## Why the project may matter

The project explores a practical systems problem at the boundary between agent frameworks and real applications: making authorization, task durability, worker recovery, owner review, and auditability explicit rather than leaving each application to reimplement them.

Its intended contribution to the ecosystem is a Go implementation that can be studied, tested, forked, and adapted by developers building owner-operated agent systems. The design is deliberately based on existing components and protocols instead of claiming to replace them.

## Reproducible project entry point

The repository includes [`examples/local-smoke-test.sh`](examples/local-smoke-test.sh), which builds and starts the API on loopback HTTPS, checks the dashboard and health endpoint, creates an owner-authorized task, and confirms that the task appears in the API list. The script uses temporary credentials and in-memory state; it does not start a model worker or claim an end-to-end Gemini deployment. The same source tree is exercised by the GitHub Actions test, race, database/queue integration, static-analysis, vulnerability-scan, and build jobs. These artifacts let an evaluator inspect a concrete control-plane path and reproduce part of the project's behavior without relying on adoption claims.

## Current evidence and limitations

The repository contains implementation code and automated tests for task orchestration, tool scoping, approval handling, persistence, queue recovery, and selected sandbox behaviors. Those tests demonstrate local code paths; they are not evidence of external adoption, production suitability, independent security validation, or performance superiority.

The strongest way to validate the project's ecosystem value is through external users, reproducible deployments, integration contributions, issue reports, and independently reviewable operational evidence. The maintainers intend to record that evidence as it becomes available rather than estimate or invent it.

## Standards and ecosystem context

The need for this application-level control layer is reflected in current ecosystem guidance:

- NIST's October 27, 2026 design-tenets discussion for agent identity systems covers distinct agent identity, linked delegation with attenuated scopes, least and zero standing privilege, short-lived and revocable authorization, human-in-the-loop triggers, and signed task mandates. See [NIST: Design Tenets for Agent Identity Management Systems](https://www.nist.gov/blogs/cybersecurity-insights/design-tenets-agent-identity-management-systems).
- OWASP's 2026 *Excessive Agency* guidance identifies excessive functionality, permissions, and autonomy as causes of agent risk. Its mitigations include minimizing tools and privileges, preserving user authorization across delegated agents, requiring approval for high-impact actions, enforcing authorization outside model reasoning, and monitoring tool use. See [OWASP: LLM03:2026 Excessive Agency](https://genai.owasp.org/llm2026/llm032026-excessive-agency/).
- OWASP's [Agent Control Standard](https://genai.owasp.org/resource/agent-control-standard-acs/) describes an open approach to runtime policy and control across agent frameworks.
- Google's [Agents CLI documentation](https://google.github.io/agents-cli/guide/getting-started/) lists ADK Go as a supported agent template and describes scaffolding, evaluation, deployment, and observability workflows. KavachFlow uses ADK Go as its runtime and focuses on the surrounding owner-operated application control plane.

These sources establish that agent identity, authorization, delegation, human oversight, and runtime control are active ecosystem concerns. They do not establish KavachFlow's adoption, impact, compliance, or endorsement. KavachFlow currently implements selected mechanisms that map to some of these concerns: per-task manifests and leases, attenuated tool grants, owner approvals, durable revocation state, task verification, and audit records. The implementation is partial and has not been assessed against NIST or OWASP standards, nor independently certified. The project is an engineering contribution in this problem area—not a claim that it solves the entire agent governance problem.

## Why this is not another agent framework

KavachFlow builds on the existing Google ADK Go runtime rather than replacing it. The intended separation is:

- The agent framework provides model execution, sessions, and agent/tool primitives.
- KavachFlow provides the application-owned task record, policy authority, owner approval path, bounded delegation context, durable queue handoff, and final human acceptance decision.

That distinction matters for developers who need an agent to work over multiple steps while keeping permissions and completion state outside the model. The project should be evaluated as an early implementation of that layer, alongside other approaches in the ecosystem—not as a universal replacement for ADK, Agents CLI, or other orchestration tools.
