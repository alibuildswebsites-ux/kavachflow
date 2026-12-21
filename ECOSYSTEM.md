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

## Current evidence and limitations

The repository contains implementation code and automated tests for task orchestration, tool scoping, approval handling, persistence, queue recovery, and selected sandbox behaviors. Those tests demonstrate local code paths; they are not evidence of external adoption, production suitability, independent security validation, or performance superiority.

The strongest way to validate the project's ecosystem value is through external users, reproducible deployments, integration contributions, issue reports, and independently reviewable operational evidence. The maintainers intend to record that evidence as it becomes available rather than estimate or invent it.
