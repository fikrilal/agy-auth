# Architecture decision records

ADRs capture decisions that outlive a single change: architecture, security, public behavior, or a durable process. They explain **why**, not just what.

## When to add one

- The decision changes a baseline architecture or dependency direction.
- The decision changes credential handling, storage, public CLI behavior, CI, or release.
- A future maintainer would otherwise ask "why is it done this way?"
- An execution plan reveals a decision worth preserving.

Do not rewrite accepted ADRs. Add a new ADR and mark the old one superseded.

## Naming

```text
NNNN-short-title.md
```

Use the next number. Statuses: `Proposed`, `Accepted`, `Superseded`, `Deprecated`.

## Index

| ADR | Status | Decision |
|---|---|---|
| [0001](0001-repository-harness.md) | Accepted | Adopt a repository harness with mechanical guardrails, without loop engineering |
| [0002](0002-antigravity-desktop-support.md) | Accepted | Support Antigravity Desktop profiles alongside CLI with default dual-target switching and --relaunch |
| [0003](0003-per-account-installation-id.md) | Accepted | Keep a CLI installation id per account and restore it on switch |
| [0004](0004-per-account-desktop-updater-id.md) | Accepted | Keep a Desktop updater id per account and restore it on desktop switch |
| [0005](0005-gcp-paygo-accounts.md) | Accepted | Support Google Cloud Project (Pay As You Go) accounts alongside consumer accounts |
| [0006](0006-macos-keyring-selection.md) | Superseded | Detect the unified macOS Keychain item with an explicit override (superseded by [0008](0008-slotted-credential-storage.md)) |
| [0007](0007-location.md) | Accepted | Respect explicit Antigravity location denials in quota display and failover |
| [0008](0008-slotted-credential-storage.md) | Accepted | Adopt cross-platform slotted credential storage and session markers for `agy 1.6+` |

## Template

Use [_template.md](_template.md).

## Related

- [Engineering guides](../engineering/README.md)
- [Execution plans](../exec-plans/README.md)
- [Harness](../harness.md)
