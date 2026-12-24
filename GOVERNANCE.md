# Project governance

## Project scope

KavachFlow is an early-stage, owner-controlled agent execution platform. Its primary scope is the application-level control plane around model-driven work: task lifecycle, capability scoping, approvals, durable execution, verification state, and auditability.

The project is not currently a foundation, standards body, or multi-vendor consortium. It does not claim broad adoption or production certification.

## Maintainers

The GitHub repository owner and people explicitly granted maintainer or write permissions are the project's maintainers. The current maintainer roster, permissions, and dated activity record are documented in [MAINTAINERS.md](MAINTAINERS.md) and can be checked against GitHub. This document does not imply that additional maintainers or reviewers have been appointed.

Maintainers are responsible for:

- reviewing and merging contributions;
- triaging bugs and security reports;
- maintaining CI, dependencies, and release artifacts;
- documenting compatibility and breaking changes;
- communicating known risks and production-readiness limitations; and
- ensuring that repository claims are supported by the code and verification results.

## Decision-making

Small, localized fixes may be approved by a maintainer after review and CI. Changes to security boundaries, authorization semantics, task state transitions, persistence contracts, model-provider policy, or public APIs require an explicit design discussion in an issue or pull request before implementation.

Maintainers may request tests, documentation, a migration plan, or a smaller change. A maintainer may defer or reject work that increases security risk, conflicts with the project's stated scope, or cannot be supported.

## Releases

A release must identify its source commit, version, compatibility notes, and relevant verification evidence. Experimental releases must use prerelease labels. Production readiness must not be inferred from a successful build or unit-test run.

## Security decisions

Security reports are handled according to [SECURITY.md](SECURITY.md). Do not disclose an unpatched vulnerability in a public issue or pull request.

## Changes to governance

Governance changes are proposed through a pull request. Maintainers review and record the change in the repository history.
