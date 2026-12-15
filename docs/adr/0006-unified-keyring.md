# ADR-0006: Select the unified CLI keyring account explicitly

- **Status:** Proposed
- **Date:** 2026-12-15

## Context

On macOS with agy 1.5.30, a signed-in CLI used the gemini service with account antigravity-unified. The legacy account was absent.

## Decision

Allow AGY_AUTH_UNIFIED=1 to select antigravity-unified for all storage operations. Keep antigravity as the default. Avoid guessing from the presence of an entry because both may exist, or neither after logout.

## Consequences

Callers must set the option consistently. There is no migration, cross-slot fallback or change to the credential format.
