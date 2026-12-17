# Location eligibility and plan labels

| Field | Value |
|---|---|
| Status | completed |
| Date | 2026-12-17 |
| Related | [ADR 0007](../../adr/0007-location.md) |

## Objective

Show explicit location denials even when paid quota remains. Show full plan names.

## Context

A paid tier can coexist with a location denial. The old eight-character cap hides plan names.

## Scope

### In scope

- Usage responses, account tables, live switching and rotation.

### Out of scope

- Credential changes, new endpoints and changes to manual switching.

## Expected paths

- `internal/usage`, `internal/cli`, docs and tests.

## Risks

- Treating a generic permission error as a region denial could switch accounts unexpectedly.

## Acceptance criteria

- [x] Recognize explicit location restrictions and ignore generic permission errors.
- [x] Skip blocked candidates even with quota.
- [x] Fit common plan names at normal terminal widths.

## Verification plan

Run `make verify` and `make verify-full`. Check table width with synthetic rows.

## Rollback

Revert this change and rebuild. No data migration is required.

## Decision log

| Date | Decision | Rationale |
|---|---|---|
| 2026-12-17 | Use explicit server signals | Avoid inferring region from quota or IP. |

## Completion

Both verification profiles passed. A local read-only check showed the full Google AI Ultra label and LOCATION on the affected row. Unrecognized denial messages may still surface as generic errors.
