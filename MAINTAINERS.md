# Maintainers and activity history

## Current maintainer

As of 2026-12-24, the repository owner, [@alibuildswebsites-ux](https://github.com/alibuildswebsites-ux), is the project's sole listed maintainer and holds repository administration and write permissions. No additional co-maintainers are appointed in this repository at this time.

For project decisions, use GitHub issues and pull requests. For security reports, use the private reporting process in [SECURITY.md](SECURITY.md), not a public issue. Maintainer availability is limited; this project has no response-time guarantee or support SLA.

## Public maintenance history

This log records verifiable repository activity. It is not a claim of a long-standing team, a guaranteed maintenance cadence, or external adoption.

| Date (UTC) | Maintainer activity | Evidence |
| --- | --- | --- |
| 2026-12-21 | Prepared the repository for public collaboration: added the Apache-2.0 license, contributor and governance policies, security/support guidance, issue templates, ecosystem documentation, and the public contribution workflow. Corrected the Go module path, separated rootless-Docker test prerequisites from database/queue CI, upgraded vulnerable dependencies/toolchain, and added a local API smoke test. | [PR #7](https://github.com/alibuildswebsites-ux/kavachflow/pull/7) |
| 2026-12-21 | Reviewed and merged automated maintenance updates for the Go Actions setup, Google Gen AI SDK, and PostgreSQL driver after the repository CI checks passed. The PRs were authored by Dependabot; they are recorded here as maintainer-reviewed dependency maintenance, not human-authored contributions. | [PR #1](https://github.com/alibuildswebsites-ux/kavachflow/pull/1), [PR #4](https://github.com/alibuildswebsites-ux/kavachflow/pull/4), [PR #5](https://github.com/alibuildswebsites-ux/kavachflow/pull/5) |
| 2026-12-21 | Updated the Redis Go client to v9.24.1 in a clean maintenance PR after unit, race, PostgreSQL/Redis integration, static-analysis, vulnerability-scan, and build checks passed. | [PR #13](https://github.com/alibuildswebsites-ux/kavachflow/pull/13) |
| 2026-12-21 | Published `v0.1.0-alpha.1` from the verified main-branch commit, with Linux amd64, Linux arm64, and macOS arm64 archives plus SHA-256 checksums. | [Release `v0.1.0-alpha.1`](https://github.com/alibuildswebsites-ux/kavachflow/releases/tag/v0.1.0-alpha.1) |

## How this history is maintained

Merged maintenance work, releases, and material governance changes should be recorded in [CHANGELOG.md](CHANGELOG.md) and, where they materially change project stewardship, in this file. Automated dependency updates should be identified as automated and should not be counted as independent community adoption.
