# Changelog

All notable changes to Kudeta are recorded here. The project starts its own
history at 1.0.0.

## [1.0.0] - 2026-11-06

### Added

- Autonomous engagement engine: planner, named workers, independent retester and reporter over a persistent exploration graph.
- Program-verified scope guard on every network-reaching call, with per-IP resolution checks and a fail-closed executor.
- Evidence-bound findings: SHA-256 request/response snapshots, version CAS, retest lifecycle and a report that refuses stale proof.
- Isolated executor namespaces, durable agent mailboxes with acknowledgements, delegation depth limits and operator ownership.
- Detection export (Sigma, Suricata, ATT&CK layer, MISP) and a 64-binary offensive arsenal.

### Security

- Authorized-scope edits now reach the pinned policy instead of being ignored.
- Loopback transport is admitted, unexpanded shell variables no longer count as hosts, and an explicit `--proxy` no longer costs a denial.
- Workers keep their own write-back tools; requested `Grep`/`Glob` survive tool filtering.
- The relay accepts origin-form requests and falls back once to approved direct egress when the configured proxy is unreachable.
- Direct deployments no longer log a false pool-refresh failure.

### Changed

- Project renamed to Kudeta with its own module path, binaries, environment prefix, image and licence (AGPL-3.0-or-later).
