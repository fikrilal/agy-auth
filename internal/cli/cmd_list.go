package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
	"github.com/fikrilal/agy-auth/internal/desktop"
	"github.com/fikrilal/agy-auth/internal/registry"
)

func (a *App) cmdList(args []string) int {
	fs := a.newFlagSet("list")
	all := fs.Bool("all", false, "show all quota groups across all stored accounts")
	activeOnly := fs.Bool("active", false, "only show the active account")
	noSync := fs.Bool("no-sync", false, "do not refresh the stored snapshot of the live account")
	noUsage := fs.Bool("no-usage", false, "do not look up plan and quota")
	live := fs.Bool("live", false, "interactive live view")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.usageFor("list", "list takes no arguments")
	}
	if *live {
		if *activeOnly {
			return a.usageFor("list", "list --live cannot be combined with --active")
		}
		if *all {
			return a.usageFor("list", "list --live cannot be combined with --all")
		}
		return a.runLive(liveModeList, false, switchOptions{})
	}
	if *all {
		if *activeOnly {
			return a.usageFor("list", "list --all cannot be combined with --active")
		}
		if *noUsage {
			return a.usageFor("list", "list --all cannot be combined with --no-usage")
		}
		return a.cmdUsageAll()
	}

	reg, err := a.Store.Load()
	if err != nil {
		return a.failCode("registry_error", "Run `agy-auth status` or `agy-auth path` to check storage.", "could not read the account registry")
	}

	var currentRaw []byte
	var currentSource agy.Source
	var current *agy.TokenFile
	read, readErr := a.Storage.Read()
	if readErr == nil {
		currentRaw = read.Raw
		currentSource = read.Source
		current, _ = agy.ParseTokenFile(currentRaw)
	} else if !errors.Is(readErr, agy.ErrNoCredentials) {
		a.warn("%v", readErr)
	}

	var matched *registry.Account
	if current != nil {
		matched, _ = reg.Match(currentRaw)
		if matched != nil && !*noSync {
			storedUnifiedMismatch := false
			if storedRaw, err := a.Store.LoadToken(matched.ID); err == nil {
				if storedTF, err := agy.ParseTokenFile(storedRaw); err == nil {
					storedUnifiedMismatch = storedTF.Unified != current.Unified
				}
			}
			if matched.Fingerprint != current.Fingerprint() ||
				storedUnifiedMismatch ||
				(current.Email() != "" && matched.Email != current.Email()) ||
				matched.ProjectID != strings.TrimSpace(current.ProjectID) ||
				matched.Region != strings.TrimSpace(current.Region) {
				if _, err := a.Store.Upsert(currentRaw, "", false); err != nil {
					a.warn("could not refresh the stored snapshot of the live account: %v", err)
				} else if reloaded, err := a.Store.Load(); err != nil {
					a.warn("could not reload registry: %v", err)
				} else {
					reg = reloaded
					matched, _ = reg.Match(currentRaw)
				}
			}
		}
	}

	now := a.now()
	storedRows := make([]accountRow, 0, len(reg.Accounts))
	for i := range reg.Accounts {
		account := reg.Accounts[i]
		row := accountRow{
			Number:     i + 1,
			ID:         account.ID,
			Active:     matched != nil && matched.ID == account.ID,
			Stored:     true,
			Email:      account.Email,
			Alias:      account.Alias,
			AuthMethod: account.AuthMethod,
			ProjectID:  account.ProjectID,
			Region:     account.Region,
			AddedAt:    timePtr(account.AddedAt),
			LastUsedAt: timePtr(account.LastUsedAt),
		}
		if row.Active {
			row.Source = string(currentSource)
		}
		var tf *agy.TokenFile
		if row.Active {
			tf = current
		} else if raw, err := a.Store.LoadToken(account.ID); err == nil {
			tf, _ = agy.ParseTokenFile(raw)
		}
		if tf != nil {
			row.token = tf
			if expiry, ok := tf.ExpiryTime(); ok {
				value := expiry
				row.ExpiresAt = &value
				row.Expired = !expiry.After(now)
			}
			if row.Email == "" {
				row.Email = tf.Email()
			}
			if row.AuthMethod == "" {
				row.AuthMethod = tf.AuthMethod
			}
			if row.ProjectID == "" {
				row.ProjectID = strings.TrimSpace(tf.ProjectID)
			}
			if row.Region == "" {
				row.Region = strings.TrimSpace(tf.Region)
			}
		}
		storedRows = append(storedRows, row)
	}

	var currentRow *accountRow
	if current != nil {
		if matched != nil {
			for i := range storedRows {
				if storedRows[i].ID == matched.ID {
					copied := storedRows[i]
					if copied.Email == "" {
						copied.Email = current.Email()
					}
					if copied.AuthMethod == "" {
						copied.AuthMethod = current.AuthMethod
					}
					if copied.ProjectID == "" {
						copied.ProjectID = strings.TrimSpace(current.ProjectID)
					}
					if copied.Region == "" {
						copied.Region = strings.TrimSpace(current.Region)
					}
					currentRow = &copied
					break
				}
			}
		} else {
			row := accountRow{
				Active:     true,
				Stored:     false,
				Email:      current.Email(),
				AuthMethod: current.AuthMethod,
				ProjectID:  strings.TrimSpace(current.ProjectID),
				Region:     strings.TrimSpace(current.Region),
				Source:     string(currentSource),
				token:      current,
			}
			if expiry, ok := current.ExpiryTime(); ok {
				value := expiry
				row.ExpiresAt = &value
				row.Expired = !expiry.After(now)
			}
			currentRow = &row
		}
	}

	if !*noUsage {
		failures := map[string]int{}
		for code, count := range a.enrichUsage(storedRows) {
			failures[code] += count
		}
		if currentRow != nil {
			enriched := false
			for i := range storedRows {
				if storedRows[i].ID == currentRow.ID {
					*currentRow = storedRows[i]
					enriched = true
					break
				}
			}
			if !enriched {
				single := []accountRow{*currentRow}
				for code, count := range a.enrichUsage(single) {
					failures[code] += count
				}
				*currentRow = single[0]
			}
		}
		if !a.JSON {
			a.warnUsageFailures(failures)
		}
	}

	displayRows := storedRows
	if matched == nil && currentRow != nil {
		displayRows = append([]accountRow{*currentRow}, storedRows...)
	}
	if *activeOnly {
		if currentRow != nil {
			displayRows = []accountRow{*currentRow}
		} else {
			displayRows = nil
		}
	}

	if len(displayRows) == 0 {
		if a.JSON {
			if err := a.emitJSON(map[string]any{"accounts": []accountRow{}, "current": nil}); err != nil {
				return a.failCode("output_error", "", "could not write JSON output")
			}
			return 0
		}
		if *activeOnly && len(reg.Accounts) > 0 {
			fmt.Fprintln(a.Out, "No active account. Run \"agy-auth switch\" to choose one.")
			return 0
		}
		fmt.Fprintln(a.Out, "No accounts yet.")
		fmt.Fprintln(a.Out, "Sign in with agy and run \"agy-auth add\", or run \"agy-auth login\".")
		return 0
	}

	if a.JSON {
		if *activeOnly {
			storedRows = filterActiveRows(storedRows, matched)
		}
		payload := map[string]any{"accounts": storedRows}
		if currentRow != nil {
			payload["current"] = currentRow
		} else {
			payload["current"] = nil
		}
		if err := a.emitJSON(payload); err != nil {
			return a.failCode("output_error", "", "could not write JSON output")
		}
		return 0
	}

	if currentRow != nil && !currentRow.Stored {
		fmt.Fprintln(a.Out, a.yellow("The live agy account is not in the registry. Run \"agy-auth add\" to store it."))
		fmt.Fprintln(a.Out)
	}
	a.renderAccountRows(displayRows, now)
	if a.OutTTY && !*noUsage {
		hasQuota := false
		for _, row := range displayRows {
			if row.Usage != nil && (row.Usage.FiveHour != nil || row.Usage.Weekly != nil) {
				hasQuota = true
				break
			}
		}
		if hasQuota {
			fmt.Fprintln(a.Out)
			fmt.Fprintln(a.Out, a.dim("Tip: Showing limiting quota groups. Run 'agy-auth list --all' to see all groups."))
		}
	}
	return 0
}

func filterActiveRows(rows []accountRow, matched *registry.Account) []accountRow {
	if matched == nil {
		return []accountRow{}
	}
	for _, row := range rows {
		if row.ID == matched.ID {
			return []accountRow{row}
		}
	}
	return []accountRow{}
}

func timePtr(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}

func (a *App) cmdAdd(args []string) int {
	fs := a.newFlagSet("add")
	alias := fs.String("alias", "", "short name used by switch/remove queries")
	target := fs.String("target", "all", "capture target: all, cli, or desktop")
	gcp := fs.Bool("gcp", false, "save as a Google Cloud project (Pay As You Go) account")
	project := fs.String("project", "", "Google Cloud project ID")
	region := fs.String("region", "", "Google Cloud region (global, us, or eu)")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.usageFor("add", "add takes no positional arguments")
	}
	if *alias != "" {
		if err := registry.ValidateAlias(*alias); err != nil {
			return a.usageFor("add", "%s", err)
		}
	}
	tgt := strings.ToLower(strings.TrimSpace(*target))
	switch tgt {
	case "all", "cli", "desktop":
	default:
		return a.usageFor("add", "target must be 'all', 'cli', or 'desktop'")
	}
	isGCP := *gcp || strings.TrimSpace(*project) != ""
	if !isGCP && strings.TrimSpace(*region) != "" {
		return a.usageFor("add", "--region requires --gcp or --project")
	}

	read, err := a.Storage.Read()
	if errors.Is(err, agy.ErrNoCredentials) {
		return a.failCode("credential_not_found", "Sign in with `agy` first, or use `agy-auth login`.", "no agy credentials found")
	}
	if err != nil {
		return a.failCode("credential_error", "Run `agy-auth status` to check keyring and file-mirror access.", "could not read the agy credential")
	}
	tf, err := agy.ParseTokenFile(read.Raw)
	if err != nil {
		return a.failCode("credential_error", "Sign in with agy again, or use `agy-auth login`.", "the live agy credential is invalid")
	}
	raw := read.Raw
	if isGCP {
		effectiveProject := strings.TrimSpace(*project)
		if effectiveProject == "" {
			effectiveProject = strings.TrimSpace(tf.ProjectID)
		}
		if effectiveProject == "" {
			return a.usageFor("add", "--gcp requires --project <id> when the live credential has no project_id")
		}
		effectiveRegion := strings.TrimSpace(*region)
		if effectiveRegion == "" {
			effectiveRegion = strings.TrimSpace(tf.Region)
		}
		updatedRaw, err := agy.WithGCPOptions(raw, agy.AuthMethodGCP, effectiveProject, effectiveRegion)
		if err != nil {
			return a.usageFor("add", "%s", err)
		}
		raw = updatedRaw
		report := a.Storage.Write(raw)
		if !report.OK() {
			if errors.Is(report.Error(), agy.ErrBackup) {
				return a.failCode("backup_error", "Check the backup directory permissions.", "could not back up the current agy credential")
			}
			if err := report.Error(); err != nil {
				return a.failCode("credential_error", "Run `agy-auth status` to check keyring and file-mirror access.", "could not update the live agy credential: %v", err)
			}
			return a.failCode("credential_error", "Run `agy-auth status` to check keyring and file-mirror access.", "could not update the live agy credential")
		}
		if err := report.Error(); err != nil {
			a.warn("%s", err)
		}
		if err := a.Storage.SyncSettings(agy.AuthMethodGCP, effectiveProject, effectiveRegion); err != nil {
			a.warn("settings: %v", err)
		}
	}
	result, err := a.Store.Upsert(raw, *alias, true)
	if err != nil {
		return a.registryFailure(err, "could not save the live agy credential")
	}
	if tgt == "all" || tgt == "cli" {
		if err := a.ensureLiveInstallationID(result.Account.ID, true); err != nil {
			a.warn("could not set the installation id: %v", err)
		}
	}

	desktopCaptured := false
	if a.Desktop != nil && (tgt == "all" || tgt == "desktop") {
		if desktop.HasProfile(a.Desktop.ConfigDir) {
			deskEmail := desktop.LastLoginEmail(a.Desktop.ConfigDir)
			if deskEmail != "" && result.Account.Email != "" && !strings.EqualFold(deskEmail, result.Account.Email) {
				if tgt == "desktop" {
					return a.failCode("state_conflict", "Sign in to the same account in both Antigravity Desktop and agy CLI before capturing.", "Antigravity Desktop is signed in as %s while agy CLI is signed in as %s", deskEmail, result.Account.Email)
				}
				a.warn("Antigravity Desktop is signed in as %s while agy CLI is signed in as %s; skipped Desktop profile capture", deskEmail, result.Account.Email)
			} else {
				deskDest := a.Store.DesktopProfilePath(result.Account.ID)
				if err := a.Desktop.Snapshot(deskDest); err != nil {
					if tgt == "desktop" {
						return a.failCode("desktop_snapshot_failed", "Check permissions for Antigravity Desktop's profile directory.", "could not capture Antigravity Desktop profile: %v", err)
					}
					a.warn("could not capture Antigravity Desktop profile: %v", err)
				} else {
					desktopCaptured = true
					if err := a.ensureDesktopUpdaterID(result.Account.ID, true, true); err != nil {
						a.warn("could not set the desktop updater id: %v", err)
					}
					if err := a.ensureDesktopInstallationID(result.Account.ID, true); err != nil {
						a.warn("could not set the desktop installation id: %v", err)
					}
					result.Account.HasDesktop = true
					if reg, err := a.Store.Load(); err == nil {
						for i := range reg.Accounts {
							if reg.Accounts[i].ID == result.Account.ID {
								reg.Accounts[i].HasDesktop = true
								break
							}
						}
						_ = a.Store.Save(reg)
					}
				}
			}
		} else if tgt == "desktop" {
			return a.failCode("desktop_profile_not_found", "Log in to Antigravity Desktop first.", "no active Antigravity Desktop profile found")
		}
	}

	if a.JSON {
		if err := a.emitJSON(map[string]any{
			"created":          result.Created,
			"account":          result.Account,
			"source":           read.Source,
			"desktop_captured": desktopCaptured,
		}); err != nil {
			return a.failCode("output_error", "", "could not write JSON output")
		}
		return 0
	}
	verb := "Updated"
	if result.Created {
		verb = "Added"
	}
	fmt.Fprintf(a.Out, "%s account %s [%s].\n", verb, result.Account.DisplayName(), result.Account.ID)
	if desktopCaptured {
		fmt.Fprintln(a.Out, "Captured Antigravity Desktop profile.")
	}
	return 0
}

func (a *App) cmdCurrent(args []string) int {
	fs := a.newFlagSet("current")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.usageFor("current", "current takes no arguments")
	}

	read, err := a.Storage.Read()
	if errors.Is(err, agy.ErrNoCredentials) {
		return a.failCode("credential_not_found", "Sign in with `agy`, or use `agy-auth login`.", "no agy credentials found")
	}
	if err != nil {
		return a.failCode("credential_error", "Run `agy-auth status` to check keyring and file-mirror access.", "could not read the agy credential")
	}
	tf, err := agy.ParseTokenFile(read.Raw)
	if err != nil {
		return a.failCode("credential_error", "Sign in again with `agy` or `agy-auth login`.", "the live agy credential is invalid")
	}
	now := a.now()
	row := accountRow{
		Active:     true,
		Stored:     true,
		Email:      tf.Email(),
		AuthMethod: tf.AuthMethod,
		ProjectID:  strings.TrimSpace(tf.ProjectID),
		Region:     strings.TrimSpace(tf.Region),
		Source:     string(read.Source),
	}
	if expiry, ok := tf.ExpiryTime(); ok {
		value := expiry
		row.ExpiresAt = &value
		row.Expired = !expiry.After(now)
	}
	if a.JSON {
		if err := a.emitJSON(row); err != nil {
			return a.failCode("output_error", "", "could not write JSON output")
		}
		return 0
	}
	name := row.Email
	if name == "" {
		name = "(unknown account)"
	}
	fmt.Fprintf(a.Out, "%s\n", name)
	fmt.Fprintf(a.Out, "  source:  %s\n", read.Source)
	if row.ExpiresAt != nil {
		fmt.Fprintf(a.Out, "  token:   %s\n", humanUntil(*row.ExpiresAt, now))
	}
	fmt.Fprintf(a.Out, "  method:  %s\n", valueOr(row.AuthMethod, "-"))
	if row.ProjectID != "" {
		fmt.Fprintf(a.Out, "  project: %s\n", row.ProjectID)
	}
	if row.Region != "" {
		fmt.Fprintf(a.Out, "  region:  %s\n", row.Region)
	}
	return 0
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
