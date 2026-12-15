# Support the unified agy keyring account

| Field | Value |
|---|---|
| Status | completed |
| Date | 2026-12-15 |
| Related | [ADR 0006](../../adr/0006-unified-keyring.md) |

## Objective and scope

Allow installations that use the unified account to select it consistently in internal/agy. Keep the default, file storage and snapshot format unchanged.

## Risks and acceptance criteria

A stale legacy account can coexist with the current one. Select one slot explicitly and keep it across logout. Verify both modes without touching real secrets.

## Verification and rollback

Run make verify-full and check the selected account with synthetic data. Unset the option to restore the old behavior. No data migration.

## Decision log

On 2026-12-15 we chose explicit selection to avoid guessing when both accounts exist or the active entry has been removed.

## Completion

The full harness passed on macOS. A local integration build read the expected live identity. Switching was checked with synthetic file-backed sessions. Real Keychain writes and other operating systems still need validation.
