package cli

import "fmt"

func (a *App) cmdPath(args []string) int {
	fs := a.newFlagSet("path")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.usageFor("path", "path takes no arguments")
	}
	target, targetErr := a.Storage.ActiveTarget()
	if targetErr != nil {
		return a.failCode("credential_error", "Check permissions on ~/.gemini and the unified session marker.", "could not resolve active agy credential slot: %v", targetErr)
	}
	payload := map[string]any{
		"registry":          a.Store.Dir,
		"registry_file":     a.Store.Registry,
		"accounts_dir":      a.Store.AccountsDir,
		"encryption_key":    a.Store.Vault.KeyPath,
		"slot":              string(target.Slot),
		"agy_token_file":    target.FilePath,
		"keyring_service":   target.KeyringService,
		"keyring_user":      target.KeyringUser,
		"keyring_available": a.Storage.KeyringAvailable(),
	}
	if target.SessionFlagPath != "" {
		payload["session_flag"] = target.SessionFlagPath
	}
	if a.Storage.DesktopFilePath != "" {
		payload["desktop_token_file"] = a.Storage.DesktopFilePath
	}
	if a.Desktop != nil {
		payload["desktop_config"] = a.Desktop.ConfigDir
		if a.Desktop.DataDir != "" {
			payload["desktop_data"] = a.Desktop.DataDir
		}
	}
	if a.JSON {
		if err := a.emitJSON(payload); err != nil {
			return a.failCode("output_error", "", "could not write JSON output")
		}
		return 0
	}
	fmt.Fprintf(a.Out, "registry:      %s\n", a.Store.Dir)
	fmt.Fprintf(a.Out, "accounts:      %s\n", a.Store.AccountsDir)
	fmt.Fprintf(a.Out, "encryption:    %s\n", a.Store.Vault.KeyPath)
	fmt.Fprintf(a.Out, "slot:          %s\n", target.Slot)
	fmt.Fprintf(a.Out, "agy token:     %s\n", target.FilePath)
	if target.SessionFlagPath != "" {
		fmt.Fprintf(a.Out, "session flag:  %s\n", target.SessionFlagPath)
	}
	if a.Storage.DesktopFilePath != "" {
		fmt.Fprintf(a.Out, "desktop token: %s\n", a.Storage.DesktopFilePath)
	}
	if a.Desktop != nil {
		fmt.Fprintf(a.Out, "desktop dir:   %s\n", a.Desktop.ConfigDir)
		if a.Desktop.DataDir != "" {
			fmt.Fprintf(a.Out, "desktop data:  %s\n", a.Desktop.DataDir)
		}
	}
	fmt.Fprintf(a.Out, "keyring:       %s / %s\n", target.KeyringService, target.KeyringUser)
	return 0
}
