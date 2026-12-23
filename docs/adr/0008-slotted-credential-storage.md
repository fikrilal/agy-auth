# ADR-0008: Cross-platform slotted credential storage for `agy 1.6+`

- **Status:** Accepted
- **Date:** 2026-12-23
- **Decision makers:** maintainer
- **Related:** [Issue #13](https://github.com/fikrilal/agy-auth/issues/13), [PR #7](https://github.com/fikrilal/agy-auth/pull/7), [ADR-0006](0006-macos-keyring-selection.md), [Execution plan](../exec-plans/completed/2026-12-23_slotted-credential-storage.md)

## Context

`agy 1.6+` enables unified login (`AGY_UNIFIED_LOGIN=true`) by default on Windows, macOS, and Linux via a two-slot store (`slottedTokenStorage`):

- Legacy slot: keyring `gemini` / `antigravity` and file `~/.gemini/antigravity-cli/antigravity-oauth-token`.
- Unified slot: keyring `gemini` / `antigravity-unified` and file `~/.gemini/antigravity-cli/antigravity-oauth-token-unified`.
- Active-slot selector: `os.Stat` on `~/.gemini/antigravity-unified-session` in normal environments, or `~/.gemini/antigravity-cli/antigravity-oauth-token-unified-session` when `agy` bypasses the OS keyring (`AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1|true`, non-macOS SSH, WSL, containers, Android, or headless Linux without a D-Bus socket at `$XDG_RUNTIME_DIR/bus` or `/run/user/<uid>/bus`).

[ADR-0006](0006-macos-keyring-selection.md) modeled storage as a single static slot per invocation, probed macOS Keychain lazily to pick `antigravity-unified`, left Windows/Linux on the legacy slot, kept the file mirror hardcoded to `antigravity-oauth-token`, and never managed session markers. That broke switching on Windows and Linux (Issue #13), broke file-fallback and `AGY_AUTH_UNIFIED=1` file targeting, broke mixed unified/legacy switches (including `switch --live`), left Windows native quota lookups able to read the live Credential Manager, and broke `login --via-agy` on `agy 1.6+`.

## Decision drivers

- Stay in exact agreement with `agy 1.6+` across Windows, macOS, and Linux without platform-specific keyring probing.
- Support arbitrary switching between legacy (`unified: false`) and unified (`unified: true`) snapshots, including repeated transitions within a single `switch --live` process.
- Keep backup-before-mutation, atomic `0600`/`0700` writes, symlink safety, and strict keyring/test isolation intact.
- Keep `AGY_AUTH_UNIFIED=1` and `0` as a deterministic escape hatch covering both keyring account and token file path.
- Isolate `agy` helper subprocesses (`internal/usage/native.go` and `login --via-agy`) from the host OS keyring on all platforms.

## Considered options

- **Option A — Extend ADR-0006 single-slot selection with `os.Stat`:** Still fails on mixed legacy ↔ unified switches and `switch --live` because one slot is locked per invocation and session markers are not updated on write.
- **Option B — Mirror writes to both slots simultaneously:** Overwrites unrelated legacy/Desktop 2.x credentials on unified switches, still drifts when the session marker points the wrong way, and conflicts with `agy`'s refresh-time `SaveToken` slot rules.
- **Option C — Model `agy`'s two-slot store and session marker directly (chosen):** Resolve reads statelessly via the environment's session marker, route writes by `TokenFile.Unified` with pointer-last commit ordering, and isolate helper subprocesses with `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`.

## Decision

Supersede [ADR-0006](0006-macos-keyring-selection.md) and adopt a cross-platform slotted storage model in `internal/agy`:

1. **Stateless read selection:** In auto mode, determine the active slot (`legacy` vs `unified`) via `os.Stat` on the active session marker (`~/.gemini/antigravity-unified-session`, or `<baseTokenFile>-unified-session` when `agy` bypasses the OS keyring or when `AGY_AUTH_AGY_TOKEN_FILE` isolates host paths). On `darwin` over SSH, prefer `~/.gemini/antigravity-unified-session` unless `AGY_CLI_FORCE_FILE_TOKEN_STORAGE` is set, and fall back to the file-adjacent marker when only that marker exists (preserved across subsequent unified writes). `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1|true` also disables `agy-auth`'s own keyring calls, Linux keyring availability reuses the D-Bus socket probe (`$XDG_RUNTIME_DIR/bus` when set, else `/run/user/<uid>/bus`), and keyring-bypassed reads prefer the file over a stale keyring entry. Remove the macOS Keychain probe and per-process `sync.Once` slot cache.
2. **Credential-driven write routing with pointer-last commit:** Back up the active and target slots first (plus any stale unified slot on auto-mode legacy writes). In auto mode, write `"unified": true` tokens to the unified slot (keyring `antigravity-unified` + `<baseTokenFile>-unified`) and atomically ensure the active session marker (`0600`, replacing symlinks and rejecting directories); leave the legacy slot untouched (matching `agy`'s `saveUnified` and preserving Antigravity Desktop 2.x compatibility). Write legacy tokens to the legacy slot, remove active unified session marker(s) first (aborting if an active marker cannot be removed) and any inactive marker best-effort, then remove the now-inactive unified slot (matching `agy`'s `removeUnified`). If marker creation fails on a slot without a prior marker, roll back the newly written unified slot and fail the write so the pointer never drifts from committed state.
3. **Full logout cleanup:** In auto mode, `Storage.Delete()` backs up both slots, removes both legacy and unified slots, and removes unified session markers only when both slots are cleared (matching `agy`'s `RemoveToken`, so a failed legacy removal cannot silently log back into a stale legacy account).
4. **Explicit override:** `AGY_AUTH_UNIFIED=1` forces the unified slot (both keyring and `-unified` file), ensures the active marker exists on write (rolling back on failure if no marker existed), and restricts `Delete()` to the unified slot plus unified markers. `AGY_AUTH_UNIFIED=0` forces the legacy slot (both keyring and legacy file), clears unified markers on write while leaving the unified slot intact, and restricts `Delete()` to the legacy slot without touching markers. Values other than `"1"` or `"0"` stay in auto mode.
5. **Subprocess isolation:** `internal/usage/native.go` and `login --via-agy` share `agy.IsolatedAgyEnv`, setting `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` and a disabled D-Bus socket while stripping host auth, project, directory-override, and gateway variables. Native unified quota lookups stage `antigravity-oauth-token-unified`, both unified session markers (`antigravity-oauth-token-unified-session` and `~/.gemini/antigravity-unified-session`), and `antigravity-oauth-token` (for older `agy` compatibility). `login --via-agy` resolves the isolated credential via explicit session-marker checks and raw file reads so corrupt credentials are classified distinctly from filesystem I/O errors.
6. **Observability:** `status` (using a single-pass `ReadActiveState` read) and `path` report the resolved active slot's token file, keyring service/account, and unified session flag in text and JSON (additive `slot` and `session_flag` fields), and fail with `credential_error` if slot resolution fails.

## Consequences

- **Good:** Unified switching, file fallback, mixed legacy/unified accounts, `switch --live`, Windows native quota lookup, and `login --via-agy` all work consistently across Windows, macOS, and Linux without Keychain prompts on inspection commands.
- **Neutral:** No registry schema or snapshot format migration is required. Antigravity Desktop standalone fallback stays on `~/.gemini/jetski-standalone-oauth-token` until Desktop adopts slotted storage.
- **Bad:** Environment bypass detection mirrors `agy 1.6+` heuristics (`AGY_CLI_FORCE_FILE_TOKEN_STORAGE`, SSH, WSL, containers, missing D-Bus, Android); if upstream `agy` changes marker locations or bypass rules, users must fall back to `AGY_AUTH_UNIFIED=1|0` until `agy-auth` is updated.

## Confirmation

- Unit tests in `internal/agy` covering all four slot transitions (`legacy→legacy`, `unified→unified`, `legacy→unified`, `unified→legacy`), cross-slot target backups, marker failure rollback and partial cleanup, `Delete()` (auto, forced, and legacy-delete failure preserving markers), `AGY_AUTH_UNIFIED=1|0` writes and deletes, `defaultStorageFromEnv` isolation (`AGY_AUTH_AGY_TOKEN_FILE`, `AGY_CLI_FORCE_FILE_TOKEN_STORAGE`), symlink safety, nil-receiver safety, `ReadActiveState` single keyring read, `IsolatedAgyEnv`, and keyring-bypass detectors (including `XDG_RUNTIME_DIR/bus`).
- Unit tests in `internal/usage` and `internal/cli` covering `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` and env sanitization, unified/legacy `--via-agy` slot routing and corrupt-token handling, `status`/`path` reporting and `mirrorState`, `list` auto-sync on unified transitions, `import --activate` / `add --gcp` write warnings, and live-controller (`loadLiveRows`, `liveSwitchWithOpts`, `liveRemove`) cross-slot switching within one process.
- Isolated `strace` verification against the installed `agy 1.6.3` binary across normal mode, `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, SSH/keyring-bypassed mode, `AGY_AUTH_UNIFIED=1|0`, `legacy ↔ unified` switching, and `remove --logout`, plus `make verify-full`.

## Links

- [ADR-0006: Select the Antigravity Keychain account on macOS](0006-macos-keyring-selection.md) (Superseded)
- [Execution plan](../exec-plans/completed/2026-12-23_slotted-credential-storage.md)
- [Internals](../internals.md)
