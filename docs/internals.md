# agy-auth internals

This document records the behavior `agy-auth` relies on so changes can be made without re-discovering them.

## Credential storage

Antigravity CLI (`agy 1.6+`) uses `github.com/zalando/go-keyring` inside a two-slot store (`slottedTokenStorage`):

- service: `gemini`
- legacy slot: keyring user `antigravity`, file `~/.gemini/antigravity-cli/antigravity-oauth-token`
- unified slot: keyring user `antigravity-unified`, file `~/.gemini/antigravity-cli/antigravity-oauth-token-unified`
- schema: `org.freedesktop.Secret.Generic` (Linux)
- label: `Password for 'antigravity' on 'gemini'` (or `antigravity-unified`)

On Linux this is an item in the `login` collection of the Secret Service. On macOS it is a Keychain generic password; on Windows it is a Credential Manager entry.

Across all platforms (Windows, macOS, Linux), `agy 1.6+` selects the active slot by checking (`os.Stat`) a unified session marker file instead of probing the OS keyring:

- Normal mode: `$HOME/.gemini/antigravity-unified-session`
- Keyring-bypassed mode (`AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1|true`, non-macOS SSH, WSL, container, Android, or Linux without a D-Bus session socket at `$XDG_RUNTIME_DIR/bus` or `/run/user/<uid>/bus`): `$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified-session`

When the marker exists, `agy` reads only the unified slot; when absent, it reads only the legacy slot. `agy-auth` follows the same rule in auto mode (statelessly, so `switch --live` tracks slot transitions within one process, and inspection commands never probe macOS Keychain). On macOS over SSH, `agy-auth` prefers `$HOME/.gemini/antigravity-unified-session` unless `AGY_CLI_FORCE_FILE_TOKEN_STORAGE` is set, with a fallback to the file-adjacent marker when only that marker exists (preserved across subsequent unified writes). `AGY_AUTH_UNIFIED=1` or `0` explicitly forces the unified or legacy slot for both the keyring account and fallback token file. `AGY_AUTH_STORAGE=file` and `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1|true` disable `agy-auth`'s own keyring calls; in keyring-bypassed environments, `agy-auth` prefers the live file over a stale keyring entry on read.

When activating a credential (`switch`, `login`, `import --activate`) in auto mode, `agy-auth` routes writes by `TokenFile.Unified`:

- `"unified": true` → backs up both the current active slot and the target unified slot, writes `antigravity-unified` and `antigravity-oauth-token-unified`, and atomically creates the active unified session marker (`0600`); rolls back a newly written unified slot if marker creation fails, and leaves the legacy slot untouched (matching `agy` and preserving Antigravity Desktop 2.x compatibility).
- Legacy (`"unified": false`) → backs up both the current active slot and the target legacy slot (plus any stale unified slot), writes `antigravity` and `antigravity-oauth-token`, removes active unified session marker(s) (aborting if an active marker cannot be removed) and any inactive marker best-effort, and cleans up the now-inactive unified slot.

`remove --logout` in auto mode backs up both slots, deletes both slots, and removes unified session markers only when both legacy and unified slots are cleared (preventing a failed legacy removal from resurrecting a stale legacy account). Under `AGY_AUTH_UNIFIED=1`, `remove --logout` deletes only the unified slot and clears unified markers; under `AGY_AUTH_UNIFIED=0`, it deletes only the legacy slot without touching markers.

`agy` may also write a keyring timeout marker after a keyring failure and keep using the file for a period. `agy-auth` writes both keyring and file within the active slot so either path carries the selected account. See [ADR-0008](adr/0008-slotted-credential-storage.md).

The same directory holds the CLI installation id:

```
$HOME/.gemini/antigravity-cli/installation_id
```

That file is one UUID. `agy` creates it once and sends it on telemetry. It is not part of the credential document and it is not a secret. `agy-auth` keeps a copy for each account at `accounts/<id>.installation_id` (`0600`). `add` for `--target=all` or `--target=cli` stores the live id with the account that is signed in. `add --target=desktop` does not change it. `switch`, `login`, and `import --activate` write the selected account's id back. An account with no stored id claims the live id only when that id is not already stored and could be bound to the signed-in account. Otherwise `agy-auth` mints a new UUID. See ADR 0003.

### agy settings.json synchronization

In addition to the credential token, `agy` reads its active Google Cloud project and location from:

```
$HOME/.gemini/antigravity-cli/settings.json
```

When running in GCP Pay As You Go mode, `agy` expects:

```json
{
  "gcp": {
    "project": "<project-id>",
    "location": "global"
  }
}
```

If the `gcp` block is missing, `agy` dynamically falls back to `default-cli-project` for conversations, resulting in Vertex AI model resolution errors (`Could not determine Vertex model ID`).

`agy-auth` keeps `settings.json` synchronized automatically:
- When activating a GCP PayGo account, it ensures the `gcp` block with `project` and `location` is present (preserving all other user settings in the file).
- When activating a consumer (personal) account, it removes the `gcp` block so `agy` does not treat consumer credentials as an Enterprise/Platform account.

## Credential document

Both stores contain the same JSON document:

```json
{
  "token": {
    "access_token": "...",
    "token_type": "Bearer",
    "refresh_token": "...",
    "expiry": "RFC3339Nano timestamp"
  },
  "auth_method": "consumer",
  "id_token": "..."
}
```

`id_token` is an OIDC JWT. `agy-auth` decodes (but does not verify) the payload to read `email` and `sub`. The `sub` value is the stable account identity used for deduplication; the refresh token hash is the fallback fingerprint.

`auth_method` is `consumer` for personal accounts and `gcp` for Google Cloud project accounts (which also carry `project_id`, `region` (`global`, `us`, or `eu`), and `id_token_email`). When `auth_method` is `gcp` and `project_id` is non-empty, `agy-auth` scopes the derived account ID by `:gcp:<project_id>` so the same Google identity can maintain separate personal and per-project Pay As You Go profiles side by side.

Newer `agy` releases may write unified OAuth credentials with `"unified": true` (and optional fields such as `user_tier` and `tier_display_name`). `agy-auth` stores snapshots raw so unknown fields are preserved across reads, switches, and isolated quota lookups.

## Flow

```text
agy credential (keyring or file)
        │  add / list
        ▼
~/.config/agy-auth/accounts/<id>.json
        │  switch
        ▼
keyring + file mirror → restart agy
```

The registry is only an index; the account snapshots are the source of truth.

## Registry

Default directory: `os.UserConfigDir()/agy-auth` (for example `~/.config/agy-auth` on Linux). Override with `AGY_AUTH_HOME`.

```
encryption.key
registry.json
accounts/<id>.json
accounts/<id>.installation_id
backups/active-<timestamp>.json
backups/registry-<timestamp>.json
```

`registry.json`:

```json
{
  "version": 2,
  "active": "acct_...",
  "previous": "acct_...",
  "config": {
    "live_interval_seconds": 30,
    "snapshot_encryption": "aes-gcm-v1"
  },
  "accounts": [
    {
      "id": "acct_...",
      "email": "user@example.com",
      "sub": "...",
      "alias": "personal",
      "auth_method": "consumer",
      "fingerprint": "...",
      "added_at": "2026-10-20T15:58:44Z",
      "last_used_at": "2026-10-20T15:58:44Z"
    }
  ]
}
```

Account IDs are the first 10 hex characters of SHA-256 over the Google subject (or the refresh-token fingerprint when no ID token is available). Snapshot files and active-credential backups are AES-256-GCM ciphertext with the `agy-auth-encrypted:v1:` prefix; the key is `encryption.key` (`0600`), generated on first write and guarded by an exclusive `.lock` directory during creation. Registry backups contain only metadata and are not encrypted. Snapshot/backup files are `0600`; the registry is `0600`; directories are `0700`. Legacy plaintext snapshots are encrypted on first read, and legacy active backups are encrypted on the next registry load.

The registry's `active` field is a hint. `list` and `status` treat the live credential as authoritative and match it against snapshots by subject first, then fingerprint, then a unique email.

`previous` records the account that was active before the last switch (including `add`, `login`, and `import --activate`). `switch -` uses it; it is cleared when that account is removed, when the registry no longer contains it, or when it equals `active`.

`config.live_interval_seconds` stores the live-view cadence. It is optional; missing or invalid values use 60 seconds. `config live --interval` accepts 5–3600 seconds, and `import --purge` carries the config forward. `config.snapshot_encryption` records the at-rest format (`aes-gcm-v1`). Registry version 2 is the current schema: `migrateRegistry` applies ordered migrations on load, persists the upgrade, and rejects newer versions. Version 1 files migrate by adding the encryption marker and encrypting existing active backups.

## Display and numbering

`Store.Load` sorts accounts active first, then email ascending, with alias and ID as tiebreaks. This is the order used by `list`, pickers, and numeric queries, so `01` always refers to the same row. Same-email accounts are contiguous: the UI prints a dim email header and indented alias/short-ID children; only the child rows are numbered and selectable.

The account table uses `#`, `ACCOUNT`, and, when at least one row has plan or quota data, `PLAN`, `5H`, `WEEKLY`, `GROUP`, `5H RESET`, and `WEEKLY RESET`. It no longer renders token expiry, auth method, or last-used date; those remain in JSON. `switch` selects through a usage-aware picker (`chooseAccountWithUsage`/`resolveOneWithUsage`) so its interactive and numbered selectors show the same quota columns as `list`; alias/remove/export pickers remain account-only. In interactive pickers and live views, the selected account is marked with a green `>` cursor prefix, its account label is highlighted in cyan, and unselected rows and headers are padded to maintain table alignment. `GROUP` names the group that owns the lower of the displayed `5H`/`WEEKLY` values, or `Mixed (5H/Weekly)` when both windows are below 100% and come from different quota groups. The table fits the terminal width by truncating the account label and dropping lower-priority columns on narrow terminals. Cached quota values kept after a failed refresh are marked with `*`.

## Usage and quota

`internal/usage` reads plan and shared quota from the Code Assist backend:

- `POST https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist`
- `POST https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary`

Both requests send the account access token and a project ID. The summary response supplies named groups such as `Gemini Models` and `Claude and GPT models`, each with `5h` and `weekly` buckets. `list` collapses the groups to the lowest remaining fraction for each window; `agy-auth usage` renders the groups individually, matching `agy /usage`.

The backend expects the CLI User-Agent family. `antigravity/cli/<version>` returns all quota groups; a generic `antigravity/agy-auth/...` client receives only the Claude/GPT group. `usage.DefaultUserAgent` therefore uses `antigravity/cli/1.4.5 (agy-auth/<version>; os_type=<goos>; arch=<goarch>; auth_method=consumer)`.

Project lookup order:

1. `AGY_AUTH_PROJECT_ID`
2. `ANTIGRAVITY_PROJECT_ID`
3. `GEMINI_DEFAULT_PROJECT`
4. `~/.gemini/antigravity-cli/cache/default_project_id.txt`
5. `default-cli-project`

When `loadCodeAssist` returns a non-empty `cloudaicompanionProject` (such as `aicode-consumers` for Free-tier consumer accounts), `internal/usage` uses that resolved project ID for subsequent `retrieveUserQuotaSummary` and `retrieveUserQuota` requests.

Plan labels use `paidTier` first, then `currentTier`: `free-tier` → Free, `standard-tier` → Standard, `g1-pro-tier` → Pro, `g1-ultra-tier` → Ultra; unknown IDs fall back to the tier name.

If the access token is expired, `internal/usage` refreshes it through `internal/oauth` using the refresh token and the runtime-discovered Antigravity client. The refreshed token is used in memory only; snapshots are not rewritten. The provider caches successful snapshots for 60 seconds by default, or the configured live interval while a live view is running. On a later failure, the cached value is returned with `stale: true` and a short `usage_error` code.

`list` enriches rows concurrently with a bounded worker count and a 30-second overall budget. A quota failure never fails the command. `list --no-usage` skips the provider entirely.

`agy-auth usage` renders the grouped summary for the live account, the active stored account, or one query-selected snapshot. Each group has a name, description, and `5h`/`weekly` buckets with remaining fraction and reset time; JSON returns the account/email, updated time, and groups. `usage --all` compares the same group rows for every stored account. Ultra/tier-specific groups are displayed automatically when the backend returns them. The per-model `retrieveUserQuota` endpoint is still used by the live auto-switch path, not by the `usage` display.

For unified OAuth credentials (`unified: true`), `internal/usage` delegates refresh and quota lookup to the installed `agy` binary (`AGY_AUTH_AGY_PATH` or `agy` on `PATH`) rather than calling the legacy Code Assist endpoints directly. Each lookup runs `agy login --status` (verifying that the reported email matches the target account) and `agy usage --json` in a private temporary home directory (`agy-auth-quota-*`) with `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, isolated `HOME`/`USERPROFILE`/`XDG_*`/`DBUS_SESSION_BUS_ADDRESS` environment variables, `AGY_CLI_DISABLE_AUTO_UPDATE=1`, `NO_COLOR=1`, synchronized `settings.json`, and bounded command timeouts. The raw credential is staged at mode `0600` in `antigravity-oauth-token-unified` alongside both unified session markers (`antigravity-oauth-token-unified-session` and `$HOME/.gemini/antigravity-unified-session`), plus `antigravity-oauth-token` as a compatibility fallback for pre-slotted `agy` builds. The temporary directory is deleted on exit or cancellation. Plan labels fall back to `user_tier` / `tier_display_name` (or `PayGo` for GCP Pay As You Go tokens when no non-Free tier is set). `list`, `usage`, `usage --all`, `--live`, and `rotate` prefer the live credential for the matched active row so freshly refreshed or unified live tokens are reflected immediately.

## Quota rotation

`agy-auth rotate` provides non-interactive, automated switching based on real-time quota data:
1. Queries quota across all stored accounts using the usage provider.
2. Evaluates the active account: if healthy and `--force` is not passed, it reports the current account's remaining quota and exits 0.
3. If the active account is exhausted (or `--force` is given), it selects the healthiest stored candidate with available quota (`quotaAvailable`), prioritizing accounts with earlier reset times and higher remaining quota.
4. Executes the switch via shared `switchAccount` logic, updating CLI and/or Antigravity Desktop credentials according to `--target` and handling graceful desktop restart when `--relaunch` is specified.

## Live views

`list --live`, `switch --live`, and `remove --live` use a raw-mode, alternate-screen controller. It repaints at 1 Hz, refreshes the live credential and registry on the configured 5–3600 second cadence in the background, and uses a generation counter so an in-flight refresh cannot overwrite a newer switch/remove action.

Input goes through a shared key decoder (`internal/cli/keys.go`): plain runes, control keys, arrows/SS3, CSI sequences with modifiers, CSI-u functional keys, PgUp/PgDn, Home/End, and a 50 ms lone-Esc timeout. Digits select rows by their global `01`-style number, with an 800 ms type-ahead window. Unknown CSI/mouse sequences are ignored instead of canceling the view. The frame is built to a line buffer and painted incrementally with absolute cursor writes, clearing stale tails; it reflows when the terminal size changes. The first frame is built from local credential/registry data, then an asynchronous refresh adds quota data without blocking keys. The viewport keeps the selected row visible, pages with PgUp/PgDn, and preserves selection by account ID across refreshes. `switch --live` switches on Enter and stays open; `remove --live` toggles checkboxes with Space and removes checked accounts on Enter. `switch --live` also auto-switches once per session when any fresh named quota group is at 0% on a 5-hour or weekly bucket; it chooses a healthy stored account with the earliest reset. The shared summary and per-model detail are fallbacks only when group data is missing or stale. Stale data is never used for auto-switch. The status line reports the live source (`keyring`/`file`), the next refresh, and a quota-error count; the action line reports the last switch/remove result. The refresh cadence comes from `config.live_interval_seconds` (5–3600 seconds, default 60) and is also applied to the usage cache TTL. `--live` requires a terminal and is rejected with `--json`.

## Update checks

`internal/cli/update.go` compares `Version` with the latest `@fikrilal/agy-auth` npm release. `list`, `switch`, `status`, and `usage` schedule a check after human-readable output; live views (`--live`) and `--json` skip it. The check is at most once per 24 hours, uses a 2-second timeout, and silently ignores failures. `agy-auth version --check` forces a check and reports the result; `--check --json` returns `current`, `latest`, `update_available`, and `checked_at`.

On an interactive terminal, an available update prompts `Update now? [y/N]`. Yes runs the install-method-specific path: npm-managed binaries run `npm install -g @fikrilal/agy-auth@latest`; standalone Linux/macOS binaries download the matching GitHub release asset and verify it against the release `checksums.txt` before atomically replacing the executable. Windows standalone installs and unsupported architectures print the manual commands. Declining records the version in `update-check.json` so the same release is not prompted again. Non-interactive runs print the manual commands.

The result is cached in `update-check.json` (`0600`) beside `registry.json`; a failed check records the attempt with an empty latest version so it does not retry on every command. `AGY_AUTH_NO_UPDATE_CHECK=1` disables automatic checks. The check request sends only `User-Agent` and `Accept`; no account, credential, or registry data is included. The npm registry is the release feed even for Go/source installs, so the notice always includes npm and `go install` update commands.

## Backups

Before replacing or deleting the live credential, `internal/agy.Storage` writes the current raw credential to `backups/active-<timestamp>.json`. `registry.Store.Save` writes the previous `registry.json` to `backups/registry-<timestamp>.json` before changing it. Both use `0600` files in a `0700` directory and keep the newest 5 of each kind. Identical backup content is deduplicated. Registry and file writes that do not change bytes only re-harden permissions; credential writes still refresh the keyring.

Backups contain the same secrets as snapshots. They are local recovery data, not an offsite backup.

## Switching

Queries resolve in this order: row number, exact account ID, exact alias, exact email, account ID prefix, then email/alias/ID substring. Ambiguous matches open a candidate picker in a terminal for `switch`, `alias`, `remove`, and `export`; non-interactive and `--json` calls return `ambiguous_query` with candidates. `switch -` selects `previous`.

1. Load `accounts/<id>.json`.
2. Validate that it contains an access token or refresh token.
3. Refuse to switch to an expired access token with no refresh token.
4. If the live `installation_id` is not stored yet, save it on the account that owns the current credential. `login` and `import --activate` first store that credential when it is not already in the registry. If the id cannot be bound, the incoming account gets a new id instead of the unbound one.
5. Write the raw document to the target slot (`unified` for `"unified": true`, `legacy` otherwise, or the slot forced by `AGY_AUTH_UNIFIED`):
   - the target keyring slot (`gemini` / `antigravity` or `antigravity-unified`) via go-keyring,
   - the target file fallback (`antigravity-oauth-token` or `antigravity-oauth-token-unified`), atomically with mode `0600`, and
   - update the unified session marker (create for unified; remove markers and clean up stale unified artifacts for legacy in auto mode).
6. Write the selected account's `installation_id` next to the credential file. Mint one when that account has none and the live id already belongs to another account.
7. Update `active`, `previous`, and `last_used_at`.
8. Print a reminder to restart agy.

go-keyring's Linux `Set` uses Secret Service `CreateItem(..., replace=true)` with attributes `service` and `username`. It replaces agy's existing item in place, preserving a single entry.

## Removal

`remove` resolves and deduplicates every selector before confirmation or deletion. It deletes all selected snapshot files first, then optionally deletes the live credential with `--logout`, then removes the registry entries and saves. If a snapshot deletion fails, no registry mutation is committed and the command returns `state_uncertain`; some snapshots may already be gone, so reconcile with `agy-auth list` and `agy-auth import`.

## Clean

`clean` removes managed backups beyond retention and snapshot files not referenced by `registry.json`. It only considers backup names matching `active-*.json`/`registry-*.json` with the managed timestamp form and snapshot names with valid account IDs, including `accounts/<id>.installation_id`; unknown files are left alone. If `registry.json` is missing, snapshots are preserved so the registry can be rebuilt from them. `--dry-run` reports the same set without deleting anything.

## Import and export

`import` reports each file as imported, updated, or skipped. Directory imports continue after invalid files; a single invalid file exits nonzero. Success rows are written to stdout, skipped rows to stderr, and the run ends with a summary.

`import --purge` rebuilds `registry.json` from `accounts/*.json`. It carries aliases and `added_at`/`last_used_at` from the previous registry by account ID or subject, prefers a live credential match for `active`, and falls back to the previous active account or the first snapshot. Invalid snapshots are skipped and reported.

`export` writes deterministic `<name>-<shortID>.json` files with `0600` permissions and reports per-file results plus a summary.

## Recovering the registry

The account snapshots are authoritative. If `registry.json` is lost or corrupted, rebuild it from the snapshots:

```shell
agy-auth import --purge
```

This recreates entries from the raw credentials (email and subject come from the ID token) and carries aliases and active/previous where they can be matched. Managed backups under `backups/` can restore the previous registry or live credential if the change was recent.

## OAuth login

The login flow uses the public Antigravity/Gemini OAuth client embedded in the agy binary. The repository does not contain the client ID or secret; both are discovered at runtime from the installed `agy` binary by matching SHA-256 fingerprints (automatically unwrapping `#!` wrapper scripts that `exec` the target binary, such as Homebrew Cask wrappers). Override the executable path with `AGY_AUTH_AGY_PATH`, or override the client credentials directly with `AGY_AUTH_CLIENT_ID` and `AGY_AUTH_CLIENT_SECRET` (or `AGY_AUTH_GCP_CLIENT_ID` and `AGY_AUTH_GCP_CLIENT_SECRET`) if Google rotates them.

- authorization endpoint: `https://accounts.google.com/o/oauth2/auth`
- token endpoint: `https://oauth2.googleapis.com/token`
- redirect URI: `https://antigravity.google/oauth-callback`
- scopes: `cloud-platform`, `userinfo.email`, `userinfo.profile`, `cclog`, `experimentsandconfigs`, `aicode`, `openid`
- PKCE: `S256`
- `access_type=offline`, `prompt=consent`, `response_type=code`

The callback page displays the authorization code in a copyable box. It removes `code` from the address bar but keeps `state`. `agy-auth` accepts a bare code or a callback URL and validates `state` when present.

`login --via-agy` runs the installed `agy` in a temporary `HOME` using `agy.IsolatedAgyEnv` (`AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, disabled `DBUS_SESSION_BUS_ADDRESS` socket, and stripped host auth/project/directory-override/gateway variables) so `agy` uses file storage on all platforms instead of the live keyring. After `agy` exits, `agy-auth` resolves the resulting unified or legacy credential via explicit session-marker checks and raw file reads, validates it, imports it into the registry, and activates it in the matching live slot. Canceling or failing the agy flow leaves the real active credential untouched, and the temporary home is removed.

The token exchange sends `client_id`, `client_secret`, `code`, `code_verifier`, `grant_type=authorization_code`, and `redirect_uri`.

`oauth.Refresh` uses the same client with `grant_type=refresh_token` and preserves the stored refresh token when Google does not return a replacement. Usage lookups use it for expired access tokens; the refreshed token is not written back to the snapshot.

If Google does not return a new refresh token during a re-login, `agy-auth` reuses the refresh token from the existing snapshot with the same subject.

## Updating OAuth client fingerprints

The repository stores only SHA-256 fingerprints of the Antigravity OAuth client ID and secret. The real values are discovered from the installed `agy` binary at login time.

If Google rotates the client:

1. Extract the candidate values from the local `agy` binary:

   ```shell
   strings "$(command -v agy)" | grep -oE 'GOCSPX-[A-Za-z0-9_-]+|[0-9]+-[a-z0-9]+\.apps\.googleusercontent\.com' | sort -u
   ```

2. Identify the client used by Antigravity and compute its hashes:

   ```shell
   printf %s '<client-id>' | sha256sum
   printf %s '<client-secret>' | sha256sum
   ```

3. Replace `antigravityClientIDHash` and `antigravityClientSecretHash` in `internal/oauth/oauth.go`.
4. Do not commit the values themselves; keep only the hashes.
5. Verify with `agy-auth login --no-browser` and `go test ./internal/oauth`.

## Antigravity Desktop App support

The Antigravity Desktop application runs as an Electron environment with separate user data in `~/.config/Antigravity/` (on Linux), `~/Library/Application Support/Antigravity` (on macOS), and `%APPDATA%\Antigravity` (on Windows), plus an embedded standalone `language_server` that stores its runtime data in `~/.gemini/antigravity/`.

Antigravity Desktop 2.x authenticates through its embedded `language_server`, sharing the legacy OS keyring entry (`gemini` / `antigravity`) with the CLI and falling back to `~/.gemini/jetski-standalone-oauth-token` when the keyring is unavailable. On combined CLI + Desktop switches (`--target=all`), `agy-auth` mirrors the active credential to both the active CLI fallback token file and `~/.gemini/jetski-standalone-oauth-token` (overrideable with `AGY_AUTH_DESKTOP_TOKEN_FILE`), even for accounts added via `agy-auth login` that do not have a captured Desktop profile snapshot yet.

Desktop session and identity state is preserved across:
- `Cookies` and `Cookies-journal` (Chromium encrypted SQLite database)
- `Local Storage/leveldb/` (Web storage for session identity)
- `app_storage.json` (Application preferences and `agy.onboarding.lastLoginUsername` / `agy.onboarding.lastLoginIsGcpTos`)
- `Preferences` (Chromium browser preferences)
- `credential-user-scope` (Authstore user-scope binding; located inside `ConfigDir` on macOS/Windows and `~/.config/antigravity/credential-user-scope` on case-sensitive Linux filesystems)
- `.updaterId` (Electron updater UUID, not a credential). Each account's copy is `desktop/<account-id>/.updaterId` (`0600`). `add` for `--target=all` or `--target=desktop` stores the live id on the account being captured when no other account has it. `switch` and `login` write the selected account's id back when Desktop is stopped. `--target=cli` does not change the live file. A snapshot that has no `.updaterId` does not delete the live one.
- `~/.gemini/antigravity/installation_id` (Desktop `language_server` installation UUID, not a credential). Each account's copy is `desktop/<account-id>/installation_id` (`0600`) and follows the same retain/claim/mint lifecycle when `~/.gemini/antigravity/` is present.

When switching (`--target=all`) or logging in to an account that has no stored Desktop profile snapshot yet, and Desktop is installed, `agy-auth` clears stale `credential-user-scope`, updates `agy.onboarding.lastLoginUsername` and `agy.onboarding.lastLoginIsGcpTos` in `app_storage.json` (preserving all other keys), rotates `.updaterId` and Desktop `installation_id`, and supports `--close-desktop` / `--relaunch`. During `add`, if `app_storage.json` reports a different signed-in email than the active CLI credential, Desktop profile capture is skipped with a warning (or fails with `state_conflict` for `--target=desktop`) to prevent cross-account contamination.

On Linux, Chromium encrypts session cookies with a master key stored in Secret Service (`application: Antigravity`, `schema: chrome_libsecret_os_crypt_password_v2`). Because this key is shared per user profile on the machine, snapshotted profiles in `~/.config/agy-auth/desktop/<account-id>/` decrypt seamlessly when swapped.

### Process protection and relaunch

Modifying SQLite or LevelDB databases while the Electron app is running can lead to WAL lock conflicts or file corruption.
- `agy-auth` detects Desktop processes accurately per platform: `ps -axo pid=,args=` on macOS (matching `Antigravity.app/Contents/MacOS/Antigravity` ahead of helpers and embedded `language_server`), `/proc` on Linux, and `tasklist` on Windows, always excluding its own PID and `agy` CLI processes.
- If running without `--relaunch` or `--close-desktop`, CLI credentials switch cleanly and Desktop file modification is safely deferred with an actionable warning.
- With `--relaunch`, `agy-auth` gracefully terminates the main Desktop process (`SIGTERM` on Unix / `taskkill` on Windows, 5-second deadline, waiting for embedded `language_server` and helper children to exit), swaps or syncs Desktop state atomically, and relaunches Desktop (via `open -a <bundle>` on macOS `.app` bundles, or detached spawn elsewhere).

## File permissions and atomic writes

Every write uses a temporary file in the destination directory, `chmod 0600`, `fsync`, and `rename`. This avoids partially written credentials and keeps permissions stable on Unix.

## Testing

```shell
go test ./...
go vet ./...
```

For manual CLI tests, use a temporary registry and the file backend:

```shell
TMP=$(mktemp -d)
AGY_AUTH_HOME="$TMP/config" \
AGY_AUTH_STORAGE=file \
AGY_AUTH_AGY_TOKEN_FILE="$TMP/token" \
./bin/agy-auth list
```

The opt-in keyring test:

```shell
AGY_AUTH_KEYRING_TEST=1 go test ./internal/agy -run TestKeyringRoundTrip -v
```

It writes to service `agy-auth-selftest`, user `selftest`, then deletes the item.
