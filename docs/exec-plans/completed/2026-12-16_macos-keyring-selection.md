# Detect the unified Antigravity Keychain item

| Field | Value |
|---|---|
| Status | completed |
| Date | 2026-12-16 |
| Related | [ADR 0006](../../adr/0006-macos-keyring-selection.md) |

## Objective

Make `agy-auth switch` affect the next `agy` process on macOS installations where the newer and legacy Keychain items coexist.

## Scope

Select one Keychain account lazily per invocation for reads, writes, and deletes (avoiding probing in commands that do not touch the keyring and reusing the probed value on first read). Read unified OAuth quota groups through the official CLI in an isolated temporary home (with isolated D-Bus/XDG/color/project env, bounded timeouts, and cancellation cleanup for `--live`). Add isolated tests and document how to inspect or override the selection. No OAuth login flow, snapshot format, or other platform default changes.

## Acceptance criteria

- Auto mode selects the unified macOS Keychain slot lazily when present and selects legacy on a confirmed miss.
- Access errors do not cause an unintended write to the legacy item.
- Explicit overrides and file-only mode do not probe; Linux and Windows defaults are unchanged.
- A fresh `agy login --status` agrees with `agy-auth current` after switching between saved accounts on macOS.
- Unified quota lookups isolate D-Bus/environment state, clean up temporary credential files on completion or cancellation, and preserve stale `FullCache` fallback on refresh error.

## Verification and rollback

Run `make verify-full`. Verify a native macOS round trip without writing or exposing credential documents outside their normal stores. Use `AGY_AUTH_UNIFIED=0` to force legacy behavior; reverting the change needs no data migration.

## Completion

Verified the lazy slot decision, one-shot probe cache, and nil/concurrency behavior with unit tests, plus grouped quota parsing, environment isolation, identity matching, stale `FullCache` preservation, and cleanup with a simulated CLI (`make verify-full`). On macOS with `agy` 1.5.32, a native check verified that each saved credential selects the expected identity and returns the official quota groups. The explicit override handles machines where both entries exist but agy still uses the legacy item. Native quota behavior on Linux and Windows was not checked with a live `agy` binary.
