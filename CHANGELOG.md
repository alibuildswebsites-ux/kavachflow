# Changelog

Notable changes to KavachFlow are recorded here. This project is pre-release; versions and compatibility guarantees have not yet been established.

## v0.1.0-alpha.1 — 2026-12-21 (UTC)

- Published the first public alpha release under Apache-2.0.
- Added Linux amd64, Linux arm64, and macOS arm64 archives containing the API, agent worker, migration binary, schema migrations, and core project documentation.
- Published SHA-256 checksums for the release archives.
- Verified the tagged source with unit tests, race tests, PostgreSQL/Redis integration tests, static analysis, reachable Go vulnerability scanning, and binary builds in GitHub Actions.
- This release remains experimental; production validation gates in `SECURITY.md` remain open.

## Unreleased

- Reworked project documentation around the agent execution platform, architecture, development workflow, and current operational limitations.
- Added open-source project governance, contribution, support, and security-reporting guidance.
- Added an explicit Apache-2.0 license for the project source.
- Corrected the Go module path to match the GitHub repository.
- Fixed the CI contract so PostgreSQL/Redis integration requirements do not incorrectly require a host-level rootless Docker daemon.
- Upgraded `golang.org/x/net` to `v0.64.0` after `govulncheck` reported reachable issues in `v0.62.0`; the follow-up scan reported no vulnerabilities.
- Added a local API smoke-test example.
- Added a dated, evidence-linked maintainer activity record and clarified the reproducible ecosystem entry point.
- Corrected contribution/security documentation and aligned the release workflow with the current pinned Go setup action.
- Removed the committed build executable from source control; binaries should be produced from source or published as versioned release assets.
