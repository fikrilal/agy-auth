# ADR-0007 Use the Antigravity CLI for quota lookups

- **Status** Accepted
- **Date** 2026-12-21
- **Related** [Usage and quota](../internals.md#usage-and-quota)

## Context

Unified accounts already use the installed CLI. Legacy consumer and GCP accounts previously relied on direct requests to internal services and independent OAuth refresh. Google documents [a CLI quota command](https://antigravity.google/docs/cli/commands/usage/) and restricts direct credential use outside the runtime in [section 6 of its terms](https://antigravity.google/terms/).

## Decision drivers

Preserve account selection and group display, keep credential refresh inside the CLI during quota checks, and avoid switching the live account to inspect a different one.

## Considered options

Maintaining an HTTP fallback would keep an independent authentication path. Running the CLI only against the current home would prevent comparing saved accounts. The existing isolated CLI lookup works with the account snapshots already stored by the application.

## Decision

Use the same temporary home and email verification procedure for every credential type. Read one `agy usage --json` result per lookup and derive all displayed windows from its groups. Fail the lookup when the identity or result cannot be verified. Leave login and persistent credential storage unchanged.

## Consequences

Quota requires a trusted Antigravity CLI v1.5.22 or later and a verifiable account email. Each lookup creates a short-lived plaintext credential copy. Plan information can be absent. Per-model API detail and the direct API project override are retired. A failed active-account check stops automatic rotation unless explicitly forced.

## Confirmation

Fake CLI tests cover legacy, unified, expired and GCP credentials, matching identity, private homes, cleanup and stale cache behavior. The architecture lint prohibits importing the OAuth package from the quota provider.
