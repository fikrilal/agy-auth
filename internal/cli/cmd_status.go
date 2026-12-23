package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
	"github.com/fikrilal/agy-auth/internal/desktop"
)

func (a *App) cmdStatus(args []string) int {
	fs := a.newFlagSet("status")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.usageFor("status", "status takes no arguments")
	}

	reg, err := a.Store.Load()
	if err != nil {
		return a.failCode("registry_error", "Run `agy-auth status` or `agy-auth path` to check storage.", "could not read the account registry")
	}

	state, stateErr := a.Storage.ReadActiveState()
	if stateErr != nil {
		return a.failCode("credential_error", "Check permissions on ~/.gemini and the unified session marker.", "could not inspect active agy credential slot: %v", stateErr)
	}
	target := state.Target

	var currentRaw []byte
	var current *agy.TokenFile
	var currentSource agy.Source
	if state.CurrentErr == nil {
		currentRaw = state.Current.Raw
		currentSource = state.Current.Source
		current, _ = agy.ParseTokenFile(currentRaw)
	} else if !errors.Is(state.CurrentErr, agy.ErrNoCredentials) {
		a.warn("%v", state.CurrentErr)
	}

	var matched = (*accountView)(nil)
	if current != nil {
		if account, err := reg.Match(currentRaw); err != nil {
			a.warn("could not match the live account: %v", err)
		} else if account != nil {
			matched = &accountView{ID: account.ID, Name: account.DisplayName()}
		}
	}

	mirror := mirrorState(state.KeyringRaw, state.FileRaw, state.KeyringErr, state.FileErr)
	running := runningAgyCount()
	var desktopRunning bool
	var desktopPid int
	var desktopLastLogin string
	if a.Desktop != nil {
		desktopRunning, desktopPid, _ = a.Desktop.IsRunning()
		desktopLastLogin = desktop.LastLoginEmail(a.Desktop.ConfigDir)
	}

	now := a.now()
	var expiryAt time.Time
	var hasExpiry bool
	var expiryText string
	if current != nil {
		if expiry, ok := current.ExpiryTime(); ok {
			expiryAt = expiry
			hasExpiry = true
			expiryText = fmt.Sprintf("%s (%s)", expiry.Format("2006-01-02 15:04 MST"), humanUntil(expiry, now))
		}
	}

	if a.JSON {
		payload := map[string]any{
			"registry":          a.Store.Dir,
			"registry_file":     a.Store.Registry,
			"accounts_dir":      a.Store.AccountsDir,
			"slot":              string(target.Slot),
			"token_file":        target.FilePath,
			"keyring_service":   target.KeyringService,
			"keyring_user":      target.KeyringUser,
			"keyring_available": a.Storage.KeyringAvailable(),
			"mirror":            mirror,
			"running_agy":       running,
			"stored_accounts":   len(reg.Accounts),
		}
		if target.SessionFlagPath != "" {
			payload["session_flag"] = target.SessionFlagPath
		}
		if a.Desktop != nil {
			payload["desktop_config"] = a.Desktop.ConfigDir
			if a.Desktop.DataDir != "" {
				payload["desktop_data"] = a.Desktop.DataDir
			}
			if a.Storage.DesktopFilePath != "" {
				payload["desktop_token_file"] = a.Storage.DesktopFilePath
			}
			if desktopLastLogin != "" {
				payload["desktop_last_login"] = desktopLastLogin
			}
			payload["desktop_running"] = desktopRunning
			if desktopRunning {
				payload["desktop_pid"] = desktopPid
			}
		}
		if current != nil {
			row := map[string]any{
				"email":       current.Email(),
				"source":      string(currentSource),
				"auth_method": current.AuthMethod,
				"has_refresh": current.HasRefreshToken(),
				"stored":      matched != nil,
			}
			if projectID := strings.TrimSpace(current.ProjectID); projectID != "" {
				row["project_id"] = projectID
			}
			if region := strings.TrimSpace(current.Region); region != "" {
				row["region"] = region
			}
			if hasExpiry {
				row["expires_at"] = expiryAt.Format(time.RFC3339Nano)
				row["expires_in"] = humanUntil(expiryAt, now)
				row["expired"] = !expiryAt.After(now)
			} else {
				row["expires_at"] = nil
			}
			if matched != nil {
				row["account_id"] = matched.ID
			}
			payload["current"] = row
		} else {
			payload["current"] = nil
		}
		if err := a.emitJSON(payload); err != nil {
			return a.failCode("output_error", "", "could not write JSON output")
		}
		return 0
	}

	fmt.Fprintf(a.Out, "Registry:   %s\n", a.Store.Dir)
	fmt.Fprintf(a.Out, "Slot:       %s\n", target.Slot)
	fmt.Fprintf(a.Out, "Token file: %s\n", target.FilePath)
	if target.SessionFlagPath != "" {
		fmt.Fprintf(a.Out, "Session:    %s\n", target.SessionFlagPath)
	}
	keyringState := a.green("available")
	if !a.Storage.KeyringAvailable() {
		keyringState = a.yellow("unavailable")
	}
	fmt.Fprintf(a.Out, "Keyring:    %s / %s (%s)\n", target.KeyringService, target.KeyringUser, keyringState)
	fmt.Fprintln(a.Out)

	if current == nil {
		fmt.Fprintf(a.Out, "Current:    %s\n", a.yellow("not signed in"))
	} else {
		name := current.Email()
		if name == "" {
			name = "(unknown account)"
		}
		fmt.Fprintf(a.Out, "Current:    %s (%s)\n", name, currentSource)
		fmt.Fprintf(a.Out, "Method:     %s\n", valueOr(current.AuthMethod, "-"))
		if projectID := strings.TrimSpace(current.ProjectID); projectID != "" {
			fmt.Fprintf(a.Out, "Project:    %s\n", projectID)
		}
		if region := strings.TrimSpace(current.Region); region != "" {
			fmt.Fprintf(a.Out, "Region:     %s\n", region)
		}
		if expiryText != "" {
			fmt.Fprintf(a.Out, "Expires:    %s\n", expiryText)
		}
		fmt.Fprintf(a.Out, "Refresh:    %s\n", yesNo(current.HasRefreshToken()))
		if matched != nil {
			fmt.Fprintf(a.Out, "Stored as:  %s\n", matched.Name)
		} else {
			fmt.Fprintf(a.Out, "Stored as:  %s\n", a.yellow("not stored (run \"agy-auth add\")"))
		}
	}
	fmt.Fprintf(a.Out, "Mirror:     %s\n", mirror)
	switch {
	case running > 0:
		fmt.Fprintf(a.Out, "agy:        %d process(es) running; restart after switching\n", running)
	case running == 0:
		fmt.Fprintln(a.Out, "agy:        not running")
	default:
		fmt.Fprintln(a.Out, "agy:        running state unknown on this platform")
	}
	if a.Desktop != nil {
		switch {
		case desktopRunning:
			if desktopLastLogin != "" {
				fmt.Fprintf(a.Out, "Desktop:    running (PID %d, %s); restart with --relaunch on switch\n", desktopPid, desktopLastLogin)
			} else {
				fmt.Fprintf(a.Out, "Desktop:    running (PID %d); restart with --relaunch on switch\n", desktopPid)
			}
		default:
			if desktopLastLogin != "" {
				fmt.Fprintf(a.Out, "Desktop:    not running (last login: %s)\n", desktopLastLogin)
			} else {
				fmt.Fprintln(a.Out, "Desktop:    not running")
			}
		}
	}
	fmt.Fprintf(a.Out, "Accounts:   %d stored\n", len(reg.Accounts))
	return 0
}

type accountView struct {
	ID   string
	Name string
}

func mirrorState(keyringRaw, fileRaw []byte, keyringErr, fileErr error) string {
	keyringToken, keyringOK := parseStoredToken(keyringRaw, keyringErr)
	fileToken, fileOK := parseStoredToken(fileRaw, fileErr)
	switch {
	case keyringOK && fileOK:
		if keyringToken.Fingerprint() == fileToken.Fingerprint() &&
			keyringToken.Unified == fileToken.Unified &&
			strings.TrimSpace(keyringToken.AuthMethod) == strings.TrimSpace(fileToken.AuthMethod) &&
			strings.TrimSpace(keyringToken.ProjectID) == strings.TrimSpace(fileToken.ProjectID) &&
			strings.TrimSpace(keyringToken.Region) == strings.TrimSpace(fileToken.Region) {
			return "in sync"
		}
		return "keyring and file contain different credentials (run switch again)"
	case keyringOK:
		if errors.Is(fileErr, agy.ErrNoCredentials) {
			return "keyring only (file mirror missing)"
		}
		return "keyring only (file mirror unreadable or invalid)"
	case fileOK:
		if errors.Is(keyringErr, agy.ErrNoCredentials) {
			return "file only (keyring unavailable or empty)"
		}
		return "file only (keyring unreadable or invalid)"
	default:
		if errors.Is(keyringErr, agy.ErrNoCredentials) && errors.Is(fileErr, agy.ErrNoCredentials) {
			return "no credentials"
		}
		return "unavailable (credential store unreadable or invalid)"
	}
}

func parseStoredToken(raw []byte, err error) (*agy.TokenFile, bool) {
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	token, parseErr := agy.ParseTokenFile(raw)
	if parseErr != nil {
		return nil, false
	}
	return token, true
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}
