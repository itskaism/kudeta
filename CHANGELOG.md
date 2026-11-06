# Changelog

All notable changes to Kudeta are recorded here. The project starts its own
history at 1.0.0.

## Unreleased

- Use Kudeta identity in the console, CLI banner, assets, and deployment configuration.
- Ship one English interface; remove language selection, translation catalogs, and translated documentation.
- Replace README images with captures from the running English console.
- Keep mobile navigation usable: close the sidebar on navigation and omit the secondary version label on narrow screens.
- Retain required third-party attribution and Unicode input coverage.
- Install bubblewrap with a per-executable AppArmor namespace policy in CI and verify network isolation without disabling global restrictions.
- Verify the downloaded gitleaks archive under its original filename.
- Require Go 1.26.10 and update compression and network dependencies to address vulnerability-scan findings.
- Scan the compiled backend as well as source in CI; update Brotli and x/crypto to clear artifact findings.
- Make skill and MCP controls keyboard-accessible, focus terms for keyboard reading, and show resource-load failures.
- Stack skill navigation above the editor on narrow screens.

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
