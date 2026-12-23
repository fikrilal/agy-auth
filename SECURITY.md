# Security

`agy-auth` handles OAuth access and refresh tokens for Antigravity CLI accounts. Treat those tokens as passwords.

## Reporting

Please report vulnerabilities privately through GitHub Security Advisories:

https://github.com/fikrilal/agy-auth/security/advisories/new

Do not open a public issue for token leakage, credential storage flaws, or authentication bypasses.

## What is stored

- The active credential is written to the matching slot in the OS keyring (`gemini` / `antigravity` for legacy accounts or `gemini` / `antigravity-unified` for unified `agy 1.6+` accounts) and its file mirror (`~/.gemini/antigravity-cli/antigravity-oauth-token` or `antigravity-oauth-token-unified`), alongside `agy`'s empty `0600` unified session marker when unified is active. Switching from a legacy account to a unified account intentionally leaves the legacy slot untouched (matching `agy` and preserving Antigravity Desktop 2.x compatibility); `remove --logout` clears both slots and unified session markers in auto mode (while `AGY_AUTH_UNIFIED=1|0` restricts logout deletion to the forced slot).
- Account snapshots under `~/.config/agy-auth/accounts/` are encrypted with AES-256-GCM. The key is `~/.config/agy-auth/encryption.key` (`0600`); snapshots and the key directory are `0600`/`0700`.
- Before changing the live credential or registry, timestamped active-credential backups are encrypted under `~/.config/agy-auth/backups/`; registry backups contain metadata only. Files keep the newest 5 of each kind.
- `export` deliberately writes plaintext credential JSON. Exported files are secrets.
- Quota lookups for unified OAuth credentials temporarily write two `0600` plaintext credential files (`antigravity-oauth-token-unified` and `antigravity-oauth-token`) plus empty `0600` session markers inside a `0700` isolated directory under the OS temporary directory (`agy-auth-quota-*`), isolating `agy` from the host OS keyring with `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` and a disabled D-Bus socket so `agy usage --json` can query that account without touching your live credential; the directory is removed as soon as the lookup finishes or is canceled.
- `login --via-agy` similarly runs `agy` inside a temporary directory (`agy-auth-login-*`) with `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` and a disabled D-Bus socket, where `agy` writes plaintext credentials until the directory is removed on command exit.
- No telemetry. Tokens only go to Google OAuth endpoints, the local `agy` binary, and the Code Assist quota API. The update check sends only the package metadata request to `registry.npmjs.org`; it sends no account or token data.

## Trust model

The encryption key sits beside the encrypted snapshots, so someone who can read your entire user account can read both. The key protects against copying or syncing snapshot files without the key, not against a fully compromised session. Treat `~/.config/agy-auth` like a password store: use full-disk encryption, lock your OS session, and protect `encryption.key` separately. Losing the key makes encrypted snapshots unrecoverable.

Review the [user guide](docs/user-guide.md#storage-and-switching) for paths and export behavior.

## Supported versions

Only the latest release receives security fixes.
