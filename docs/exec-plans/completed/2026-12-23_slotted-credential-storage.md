# Cross-platform slotted credential storage for `agy 1.6+`

| Field | Value |
|---|---|
| Status | completed |
| Owner | maintainer |
| Date | 2026-12-23 |
| Related | [ADR-0008](../../adr/0008-slotted-credential-storage.md), [Issue #13](https://github.com/fikrilal/agy-auth/issues/13), [PR #7](https://github.com/fikrilal/agy-auth/pull/7) |

## Objective

Refactor `agy-auth`'s live credential storage from a single-slot macOS-probed model to a cross-platform two-slot model matching `agy 1.6+`'s `slottedTokenStorage` and session markers, and harden `internal/usage/native.go` and `login --via-agy` subprocess isolation with `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`.

## Context

`agy 1.6+` defaults to unified login across Windows, macOS, and Linux, storing unified tokens in `gemini`/`antigravity-unified` and `antigravity-oauth-token-unified` and selecting the active slot via `os.Stat` on `~/.gemini/antigravity-unified-session` (or `antigravity-oauth-token-unified-session` when keyring is bypassed). `agy-auth v0.5.5` only probes Keychain on macOS, hardcodes `antigravity-oauth-token`, locks one slot per invocation, never manages session markers, omits `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` in subprocess helpers, and only reads `antigravity-oauth-token` in `login --via-agy`.

## Scope

### In scope

- Refactor `internal/agy/storage.go` and add `internal/agy/env.go` for two-slot (`legacy` / `unified`) read, write, backup, delete, session-marker management, keyring-bypass environment detection, and shared subprocess environment sanitization (`IsolatedAgyEnv`).
- Update `internal/usage/native.go` to use `IsolatedAgyEnv` (`AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`), check canceled context upfront, and stage unified credentials in `antigravity-oauth-token-unified` (plus both unified session markers) and `antigravity-oauth-token`.
- Update `internal/cli/cmd_login.go` (`loginViaAgy` and `isolatedAgyEnv`) to use `IsolatedAgyEnv`, canonicalize `--agy` paths, and resolve isolated credentials via explicit session-marker checks and raw reads.
- Update `internal/cli/cmd_status.go`, `internal/cli/cmd_path.go`, `internal/cli/cmd_import.go`, `internal/cli/cmd_list.go`, `internal/cli/cmd_remove.go`, `internal/cli/cmd_switch.go`, `internal/cli/live.go`, `internal/cli/spec.go`, and `internal/cli/help.go` for single-pass status/slot reporting, `mirrorState` accuracy, write-warning propagation, `Unified` auto-sync, live refresh cancellation before mutation, and updated help specs.
- Add comprehensive unit, CLI, live-controller, and isolated `agy 1.6.3` `strace` tests.
- Update `docs/adr/0008-slotted-credential-storage.md`, `docs/adr/0006-macos-keyring-selection.md`, `docs/adr/README.md`, `docs/internals.md`, `docs/user-guide.md`, `docs/engineering/architecture.md`, `docs/engineering/testing.md`, `SECURITY.md`, and `AGENTS.md`.

### Out of scope

- Changing direct PKCE `agy-auth login` (without `--via-agy`) to perform unified onboarding.
- Slotted storage for Antigravity Desktop's standalone token (`jetski-standalone-oauth-token-unified`), which Desktop 2.29.0 does not use yet.
- Registry schema changes or release/version bumps.

## Expected paths

Informational only; this is not enforced by a task controller.

- `internal/agy/env.go`
- `internal/agy/env_test.go`
- `internal/agy/storage.go`
- `internal/agy/storage_test.go`
- `internal/agy/token.go`
- `internal/usage/native.go`
- `internal/usage/native_test.go`
- `internal/cli/cmd_import.go`
- `internal/cli/cmd_list.go`
- `internal/cli/cmd_login.go`
- `internal/cli/cmd_path.go`
- `internal/cli/cmd_remove.go`
- `internal/cli/cmd_status.go`
- `internal/cli/cmd_switch.go`
- `internal/cli/live.go`
- `internal/cli/spec.go`
- `internal/cli/help.go`
- `internal/cli/cli_test.go`
- `docs/adr/0006-macos-keyring-selection.md`
- `docs/adr/0008-slotted-credential-storage.md`
- `docs/adr/README.md`
- `docs/internals.md`
- `docs/user-guide.md`
- `docs/engineering/architecture.md`
- `docs/engineering/testing.md`
- `SECURITY.md`
- `AGENTS.md`

## Risks

- Bypassing `writeFileAtomic` or using modes other than `0600`/`0700` for session markers would violate harness lints (`atomic-writes`, `file-permissions`).
- Creating both normal and file-adjacent session markers on unified writes would leave stale orphan markers after `agy logout`; only create the active environment's marker on unified writes, and remove both markers when clearing unified state.
- Windows `wincred` and macOS Keychain cannot be exercised natively on this Linux host; unit tests must cover platform branches thoroughly and final verification must state the host limitation explicitly.

## Acceptance criteria

- [x] Active slot resolution matches `agy 1.6+` across Windows, macOS, and Linux via `os.Stat` on the environment's session marker without Keychain probing.
- [x] `AGY_AUTH_UNIFIED=1|0` overrides both keyring account and fallback token file path.
- [x] `Write()` transitions `legacy→legacy`, `unified→unified`, `legacy→unified`, and `unified→legacy` atomically with active+target backup-before-mutation, pointer-last commit, rollback on marker creation failure, and stale unified slot cleanup on `unified→legacy`.
- [x] Live-controller helpers (`loadLiveRows`, `liveSwitchWithOpts`, `liveRemove`) transition cleanly across legacy and unified accounts within a single process.
- [x] `Delete()` in auto mode backs up both slots, removes both slots, and removes unified markers only when both slots are cleared.
- [x] `internal/usage/native.go` and `login --via-agy` isolate `agy` with `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` and sanitized env vars and handle unified credentials cleanly.
- [x] `status` and `path` report active slot paths, session flag, and additive `slot` / `session_flag` JSON fields, failing cleanly on slot-resolution errors.
- [x] Isolated end-to-end tests against `agy 1.6.3` (`strace`) and `make verify-full` pass cleanly.

## Verification plan

```shell
make verify-full
```

Additional checks:

- Isolated `strace` test script running built `agy-auth` and installed `agy` (`1.6.3`) across normal mode, `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, SSH/keyring-bypassed mode, `AGY_AUTH_UNIFIED=1|0`, `legacy ↔ unified` switching, and `remove --logout`.

## Rollback

Revert the commits; no registry, snapshot, or encryption format migrations are introduced. Users can always force legacy or unified slots with `AGY_AUTH_UNIFIED=0` or `1`.

## Decision log

| Date | Decision | Rationale |
|---|---|---|
| 2026-12-23 | Prefer `SessionFlagPath` on `darwin + SSH` unless `AGY_CLI_FORCE_FILE_TOKEN_STORAGE` is set, with fallback to `FileSessionFlagPath` when only that marker exists (preserved across subsequent unified writes) | Avoids spawning `/usr/bin/security` or triggering Keychain dialogs while staying compatible with both unlocked and locked macOS Keychains over SSH. |
| 2026-12-23 | Keep strict `AGY_AUTH_UNIFIED=1\|0` parsing | Matches documented `docs/user-guide.md` contract without adding ambiguous truthy values. |
| 2026-12-23 | Keep Desktop standalone fallback on `jetski-standalone-oauth-token` | Verified installed Desktop `2.29.0` `language_server` uses single-slot `NewCompositeTokenStorage` without `-unified`. |

## Completion

- Commit/tag: `v0.5.6`
- Verification result: `make verify-full` passed on final candidate; isolated `strace` verification against installed `agy 1.6.3` confirmed exact syscall parity across normal mode, `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, SSH/keyring-bypassed mode, `AGY_AUTH_UNIFIED=1` and `AGY_AUTH_UNIFIED=0`, `legacy ↔ unified` switching, and `remove --logout`.
- Residual risk: Live OS keyring round-trips on Windows Credential Manager (`wincred`) and macOS Keychain were not executed on this Linux host (covered via platform-injected unit tests and mock keyring tests).
