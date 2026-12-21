# Changelog

Notable changes to KavachFlow are recorded here. This project is pre-release; versions and compatibility guarantees have not yet been established.

## Unreleased

- Reworked project documentation around the agent execution platform, architecture, development workflow, and current operational limitations.
- Added open-source project governance, contribution, support, and security-reporting guidance.
- Added an explicit Apache-2.0 license for the project source.
- Corrected the Go module path to match the GitHub repository.
- Fixed the CI contract so PostgreSQL/Redis integration requirements do not incorrectly require a host-level rootless Docker daemon.
- Upgraded `golang.org/x/net` to `v0.64.0` after `govulncheck` reported reachable issues in `v0.62.0`; the follow-up scan reported no vulnerabilities.
- Added a local API smoke-test example.
- Removed the committed build executable from source control; binaries should be produced from source or published as versioned release assets.
