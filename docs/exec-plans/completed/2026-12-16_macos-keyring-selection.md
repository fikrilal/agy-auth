# Detect the unified Antigravity Keychain item

| Field | Value |
|---|---|
| Status | completed |
| Date | 2026-12-16 |
| Related | [ADR 0006](../../adr/0006-macos-keyring-selection.md) |

## Objective

Make `agy-auth switch` affect the next `agy` process on macOS installations where the newer and legacy Keychain items coexist.

## Scope

Select one Keychain account for reads, writes, and deletes. Read unified OAuth quota groups through the official CLI in an isolated temporary home. Add isolated tests and document how to inspect or override the selection. No OAuth login flow, snapshot format, or other platform default changes.

## Acceptance criteria

- Auto mode selects the unified macOS Keychain slot when present and selects legacy on a confirmed miss.
- Access errors do not cause an unintended write to the legacy item.
- Explicit overrides and file-only mode do not probe; Linux and Windows defaults are unchanged.
- A fresh `agy login --status` agrees with `agy-auth current` after switching between saved accounts on macOS.

## Verification and rollback

Run `make verify-full`. Verify a native macOS round trip without writing or exposing credential documents outside their normal stores. Use `AGY_AUTH_UNIFIED=0` to force legacy behavior; reverting the change needs no data migration.

## Completion

Verified the slot decision with a stub and grouped quota parsing and cleanup with a simulated CLI. On macOS with `agy` 1.5.32, a native check verified that each saved credential selects the expected identity and returns the official quota groups. The explicit override handles machines where both entries exist but agy still uses the legacy item. Native quota behavior on Linux and Windows was not checked.
