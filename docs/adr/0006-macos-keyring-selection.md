# ADR-0006: Select the Antigravity Keychain account on macOS

- **Status:** Superseded by [ADR-0008](0008-slotted-credential-storage.md)
- **Date:** 2026-12-16
- **Related:** [PR #6](https://github.com/fikrilal/agy-auth/pull/6)

## Context

Recent `agy` versions on macOS can store the active credential in `gemini` / `antigravity-unified`. Both Keychain items can coexist. Updating only `gemini` / `antigravity` reports success but can leave a new `agy` process using its previous account.

## Decision

Detect the unified Keychain item on macOS and use one slot for every keyring operation in a command. Fall back to the legacy slot only on a confirmed miss, not on access errors. Keep the legacy default on other platforms. Support explicit `AGY_AUTH_UNIFIED=1` and `0` overrides without a probe, including before sign-in or after logout. Do not probe in file-only mode.

## Alternatives

- Explicit opt-in only ([PR #6](https://github.com/fikrilal/agy-auth/pull/6)) preserves the old default but won't fix a switch for users who do not know which slot `agy` reads.
- Writing to both Keychain items could replace unrelated credentials and is not needed for compatible installations.

## Consequences

No migration or snapshot format change is needed. A legacy installation with a leftover unified item can force the legacy slot. Auto mode probes lazily once on first keyring access (commands like `--help` and `version` do not probe). Regression tests use a stub for the probe, without touching the real Keychain.
