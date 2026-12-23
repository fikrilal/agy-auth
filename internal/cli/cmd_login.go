package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
	"github.com/fikrilal/agy-auth/internal/oauth"
	"github.com/fikrilal/agy-auth/internal/registry"
)

func (a *App) cmdLogin(args []string) int {
	fs := a.newFlagSet("login")
	alias := fs.String("alias", "", "short name used by switch/remove queries")
	authMethod := fs.String("auth-method", agy.AuthMethodConsumer, "stored auth_method value")
	gcp := fs.Bool("gcp", false, "sign in with a Google Cloud project (Pay As You Go)")
	project := fs.String("project", "", "Google Cloud project ID for --gcp")
	region := fs.String("region", "", "Google Cloud region for --gcp (global, us, or eu)")
	noBrowser := fs.Bool("no-browser", false, "only print the authorization URL")
	viaAgy := fs.Bool("via-agy", false, "let agy perform the sign-in flow")
	agyPath := fs.String("agy", "", "agy executable for OAuth client discovery and --via-agy")
	relaunch := fs.Bool("relaunch", false, "relaunch Antigravity desktop after logging in")
	closeDesktop := fs.Bool("close-desktop", false, "gracefully close Antigravity desktop before syncing")
	if ok, code := a.parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.usageFor("login", "login takes no positional arguments")
	}
	if *alias != "" {
		if err := registry.ValidateAlias(*alias); err != nil {
			return a.usageFor("login", "%s", err)
		}
	}

	effectiveAuthMethod := strings.TrimSpace(*authMethod)
	if effectiveAuthMethod == "" {
		effectiveAuthMethod = agy.AuthMethodConsumer
	}
	isGCP := *gcp || strings.TrimSpace(*project) != "" || strings.EqualFold(effectiveAuthMethod, agy.AuthMethodGCP)
	if !isGCP && strings.TrimSpace(*region) != "" {
		return a.usageFor("login", "--region requires --gcp or --project")
	}

	var projectID, regionValue string
	if isGCP {
		effectiveAuthMethod = agy.AuthMethodGCP
		rawProject := strings.TrimSpace(*project)
		rawRegion := strings.TrimSpace(*region)
		if !*viaAgy && rawProject == "" {
			if a.TTY && !a.JSON {
				inputProject, err := a.readLine("Google Cloud project ID: ")
				if err != nil {
					return a.failCode("input_error", "Pass --project <id> or try again.", "could not read the Google Cloud project ID")
				}
				rawProject = strings.TrimSpace(inputProject)
				if rawRegion == "" && rawProject != "" {
					inputRegion, err := a.readLine("Google Cloud region [global/us/eu] (default: global): ")
					if err != nil {
						return a.failCode("input_error", "Pass --region <region> or try again.", "could not read the Google Cloud region")
					}
					rawRegion = strings.TrimSpace(inputRegion)
				}
			} else {
				return a.usageFor("login", "--gcp requires --project <id>")
			}
		}
		if rawProject != "" || !*viaAgy {
			validatedProject, err := agy.ValidateProjectID(rawProject)
			if err != nil {
				return a.usageFor("login", "%s", err)
			}
			projectID = validatedProject
		}
		if rawRegion != "" || projectID != "" {
			validatedRegion, err := agy.ValidateRegion(rawRegion)
			if err != nil {
				return a.usageFor("login", "%s", err)
			}
			regionValue = validatedRegion
		}
	}

	deskOpts := switchOptions{
		Target:       "all",
		Relaunch:     *relaunch,
		CloseDesktop: *closeDesktop,
	}
	if *viaAgy {
		return a.loginViaAgy(*alias, *agyPath, isGCP, projectID, regionValue, deskOpts)
	}
	if err := oauth.EnsureClientForMethod(*agyPath, effectiveAuthMethod); err != nil {
		hint := "Pass --agy <path>, set AGY_AUTH_AGY_PATH, or set AGY_AUTH_CLIENT_ID and AGY_AUTH_CLIENT_SECRET."
		if isGCP {
			hint = "Pass --agy <path>, set AGY_AUTH_AGY_PATH, or set AGY_AUTH_GCP_CLIENT_ID and AGY_AUTH_GCP_CLIENT_SECRET."
		}
		return a.failCode("oauth_error", hint, "could not discover the Antigravity OAuth client")
	}
	return a.loginOAuth(*alias, effectiveAuthMethod, projectID, regionValue, *noBrowser, deskOpts)
}

func (a *App) loginOAuth(alias, authMethod, projectID, region string, noBrowser bool, deskOpts switchOptions) int {
	state, err := oauth.NewState()
	if err != nil {
		return a.failCode("oauth_error", "Retry the login flow.", "could not start the OAuth flow")
	}
	verifier, err := oauth.NewVerifier()
	if err != nil {
		return a.failCode("oauth_error", "Retry the login flow.", "could not start the OAuth flow")
	}
	authURL := oauth.AuthURLForMethod(state, verifier, authMethod)

	prompt := a.promptWriter()
	fmt.Fprintln(prompt, "Open this URL in a browser and approve access:")
	fmt.Fprintln(prompt)
	fmt.Fprintln(prompt, authURL)
	fmt.Fprintln(prompt)
	if !noBrowser {
		if err := openBrowser(authURL); err != nil {
			fmt.Fprintln(prompt, "Could not open a browser automatically; open the URL manually.")
		}
	}
	fmt.Fprintln(prompt, "After approving, antigravity.google/oauth-callback shows an authorization code.")
	input, err := a.readLine("Paste the authorization code shown on that page: ")
	if err != nil {
		return a.failCode("input_error", "Try again with the code from antigravity.google/oauth-callback.", "could not read the authorization code")
	}
	code, err := oauth.NormalizeCode(input, state)
	if err != nil {
		return a.failCode("oauth_error", "Copy the code shown after approving access and try again.", "the authorization code is invalid")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	response, err := oauth.ExchangeForMethod(ctx, code, verifier, authMethod)
	if err != nil {
		return a.failCode("oauth_error", "Check your network connection and try again.", "could not exchange the authorization code")
	}
	if response.IDToken == "" {
		return a.failCode("oauth_error", "Try signing in again; the account cannot be identified without an ID token.", "Google did not return an id_token")
	}

	tokenFile := oauth.TokenFromResponse(response, authMethod, a.now())
	tokenFile.ProjectID = projectID
	tokenFile.Region = region
	var warnings []string
	if tokenFile.Token.RefreshToken == "" {
		if old := a.existingRefreshToken(tokenFile); old != "" {
			tokenFile.Token.RefreshToken = old
			warnings = append(warnings, "Google did not issue a new refresh token; reused the stored one")
		}
	}
	if tokenFile.Token.RefreshToken == "" {
		return a.failCode("oauth_error", "Re-run login and approve offline access.", "Google did not return a refresh token")
	}

	raw, err := oauth.MarshalTokenFile(tokenFile)
	if err != nil {
		return a.failCode("oauth_error", "Try signing in again.", "could not prepare the credential document")
	}
	a.saveLiveAccount()
	prevKeeper := a.currentDesktopKeeperHint()
	claimLive := a.retainLiveInstallationID()
	result, err := a.Store.Upsert(raw, alias, true)
	if err != nil {
		return a.registryFailure(err, "could not save the logged-in account")
	}
	report := a.Storage.Write(raw)
	if !report.OK() {
		if errors.Is(report.Error(), agy.ErrBackup) {
			return a.failCode("backup_error", fmt.Sprintf("The account is saved; fix backup permissions and run `agy-auth switch %s`.", result.Account.ID), "could not back up the current agy credential")
		}
		msg := "the account was saved, but the agy credential could not be written"
		if err := report.Error(); err != nil {
			msg = fmt.Sprintf("%s: %v", msg, err)
		}
		return a.errorDoc(1, ErrorDoc{
			Code:    "state_uncertain",
			Message: msg,
			Hint:    fmt.Sprintf("Run `agy-auth switch %s` after fixing credential storage.", result.Account.ID),
		})
	}
	if err := a.Storage.SyncSettings(authMethod, projectID, region); err != nil {
		warnings = append(warnings, fmt.Sprintf("settings: %v", err))
	}
	if err := report.Error(); err != nil {
		warnings = append(warnings, err.Error())
	}
	if result.Account.Email == "" {
		warnings = append(warnings, "the ID token did not include an email address")
	}
	if err := a.ensureLiveInstallationID(result.Account.ID, claimLive); err != nil {
		warnings = append(warnings, fmt.Sprintf("could not set the installation id: %v", err))
	}
	isGCP := strings.EqualFold(strings.TrimSpace(authMethod), agy.AuthMethodGCP) || strings.TrimSpace(projectID) != ""
	deskRes, _ := a.syncDesktopForAccount(&result.Account, raw, isGCP, deskOpts, prevKeeper)
	warnings = append(warnings, deskRes.Warnings...)
	return a.finishLoginWithDesktop(result, report, deskRes, warnings)
}

func (a *App) loginViaAgy(alias, agyPath string, isGCP bool, projectID, region string, deskOpts switchOptions) int {
	if !a.TTY {
		return a.usageFor("login", "--via-agy requires an interactive terminal; use the default OAuth flow instead")
	}
	if read, err := a.Storage.Read(); err == nil {
		if result, err := a.Store.Upsert(read.Raw, "", true); err == nil {
			fmt.Fprintf(a.promptWriter(), "Saved current account %s.\n", result.Account.DisplayName())
		}
	}

	binary := strings.TrimSpace(agyPath)
	if binary == "" {
		binary = strings.TrimSpace(os.Getenv("AGY_AUTH_AGY_PATH"))
	}
	if binary == "" {
		found, err := exec.LookPath("agy")
		if err != nil {
			return a.failCode("agy_not_found", "Pass --agy <path> or set AGY_AUTH_AGY_PATH.", "agy executable not found in PATH")
		}
		binary = found
	} else {
		found, err := exec.LookPath(binary)
		if err != nil {
			return a.failCode("agy_not_found", "Pass --agy <path> or set AGY_AUTH_AGY_PATH.", "agy executable not found: %s", binary)
		}
		binary = found
	}
	if abs, err := filepath.Abs(binary); err == nil {
		binary = abs
	}
	if a.StdinFile == nil || a.StdoutFile == nil || a.StderrFile == nil {
		return a.usageFor("login", "interactive terminal unavailable for --via-agy")
	}

	home, err := os.MkdirTemp("", "agy-auth-login-*")
	if err != nil {
		return a.failCode("credential_error", "Check that the temporary directory is writable.", "could not create an isolated login directory")
	}
	defer os.RemoveAll(home)
	isolatedCLI := filepath.Join(home, ".gemini", "antigravity-cli")
	tokenPath := filepath.Join(isolatedCLI, agy.LegacyTokenFileName)
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		return a.failCode("credential_error", "Check that the temporary directory is writable.", "could not prepare the isolated login directory")
	}

	command := exec.Command(binary)
	command.Dir = home
	command.Env = isolatedAgyEnv(home)
	command.Stdin = a.StdinFile
	command.Stdout = a.StdoutFile
	command.Stderr = a.StderrFile
	fmt.Fprintln(a.promptWriter(), "Starting agy in an isolated login directory. Your current account will not be changed unless sign-in succeeds.")
	runErr := command.Run()

	raw, err := readIsolatedViaAgyCredential(home, tokenPath)
	if errors.Is(err, agy.ErrNoCredentials) {
		return a.failCode("credential_not_found", "Your previous active account was not changed. Run `agy-auth list` to verify it.", "agy did not leave a credential in the isolated login directory")
	}
	if err != nil {
		return a.failCode("credential_error", "Your previous active account was not changed. Check temporary directory permissions.", "could not read the isolated agy credential")
	}

	isolatedSettingsPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	if isolatedData, sErr := os.ReadFile(isolatedSettingsPath); sErr == nil {
		var s struct {
			GCP struct {
				Project  string `json:"project"`
				Location string `json:"location"`
			} `json:"gcp"`
		}
		if json.Unmarshal(isolatedData, &s) == nil && s.GCP.Project != "" {
			isGCP = true
			if projectID == "" {
				projectID = s.GCP.Project
			}
			if region == "" {
				region = s.GCP.Location
			}
		}
	}

	tokenFile, err := agy.ParseTokenFile(raw)
	if err != nil {
		return a.failCode("credential_error", "Your previous active account was not changed. Sign in again with agy.", "the isolated agy credential is invalid")
	}
	if strings.EqualFold(tokenFile.AuthMethod, agy.AuthMethodGCP) || tokenFile.ProjectID != "" {
		isGCP = true
		if projectID == "" {
			projectID = tokenFile.ProjectID
		}
		if region == "" {
			region = tokenFile.Region
		}
	}
	if isGCP || projectID != "" || region != "" {
		effectiveProject := projectID
		if effectiveProject == "" {
			effectiveProject = tokenFile.ProjectID
		}
		if isGCP && strings.TrimSpace(effectiveProject) == "" {
			return a.failCode("credential_error", "Select a Google Cloud project in agy, or pass --project <id>.", "Google Cloud login completed without a project_id")
		}
		effectiveRegion := region
		if effectiveRegion == "" {
			effectiveRegion = tokenFile.Region
		}
		if effectiveRegion == "" && effectiveProject != "" {
			effectiveRegion = agy.RegionGlobal
		}
		updatedRaw, err := agy.WithGCPOptions(raw, agy.AuthMethodGCP, effectiveProject, effectiveRegion)
		if err != nil {
			return a.failCode("credential_error", "Check the --project and --region flags.", "%s", err)
		}
		raw = updatedRaw
		tokenFile, _ = agy.ParseTokenFile(raw)
	}

	prevKeeper := a.currentDesktopKeeperHint()
	result, err := a.Store.Upsert(raw, alias, true)
	if err != nil {
		return a.registryFailure(err, "could not save the new account")
	}
	claimLive := a.retainLiveInstallationID()
	report := a.Storage.Write(raw)
	if !report.OK() {
		if errors.Is(report.Error(), agy.ErrBackup) {
			return a.failCode("backup_error", fmt.Sprintf("The account is saved; fix backup permissions and run `agy-auth switch %s`.", result.Account.ID), "could not back up the current agy credential")
		}
		msg := "the account was saved, but the agy credential could not be written"
		if err := report.Error(); err != nil {
			msg = fmt.Sprintf("%s: %v", msg, err)
		}
		return a.errorDoc(1, ErrorDoc{
			Code:    "state_uncertain",
			Message: msg,
			Hint:    fmt.Sprintf("Run `agy-auth switch %s` after fixing credential storage.", result.Account.ID),
		})
	}
	var warnings []string
	effectiveAuth := tokenFile.AuthMethod
	if isGCP || projectID != "" {
		effectiveAuth = agy.AuthMethodGCP
	}
	if err := a.Storage.SyncSettings(effectiveAuth, tokenFile.ProjectID, tokenFile.Region); err != nil {
		warnings = append(warnings, fmt.Sprintf("settings: %v", err))
	}
	if err := report.Error(); err != nil {
		warnings = append(warnings, err.Error())
	}
	if runErr != nil {
		warnings = append(warnings, "agy exited with an error; imported the credential it left behind")
	}
	if !tokenFile.HasRefreshToken() {
		warnings = append(warnings, "the new snapshot has no refresh token; it will stop working when the access token expires")
	}
	if result.Account.Email == "" {
		warnings = append(warnings, "the ID token did not include an email address")
	}
	if err := a.ensureLiveInstallationID(result.Account.ID, claimLive); err != nil {
		warnings = append(warnings, fmt.Sprintf("could not set the installation id: %v", err))
	}
	effectiveGCP := strings.EqualFold(strings.TrimSpace(effectiveAuth), agy.AuthMethodGCP) || strings.TrimSpace(tokenFile.ProjectID) != ""
	deskRes, _ := a.syncDesktopForAccount(&result.Account, raw, effectiveGCP, deskOpts, prevKeeper)
	warnings = append(warnings, deskRes.Warnings...)
	return a.finishLoginWithDesktop(result, report, deskRes, warnings)
}

func readIsolatedViaAgyCredential(home, legacyTokenPath string) ([]byte, error) {
	// Resolve the slot explicitly via agy's session markers, then read raw
	// bytes without parsing so loginViaAgy's agy.ParseTokenFile step classifies
	// corrupt credentials separately from filesystem I/O failures and never
	// falls back to an inactive legacy file when a unified marker is present.
	fileFlag := legacyTokenPath + agy.UnifiedSessionSuffix
	primaryFlag := filepath.Join(home, ".gemini", agy.UnifiedSessionFileName)

	useUnified := false
	for _, flagPath := range []string{fileFlag, primaryFlag} {
		_, err := os.Stat(flagPath)
		if err == nil {
			useUnified = true
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}

	targetPath := legacyTokenPath
	if useUnified {
		targetPath = legacyTokenPath + agy.UnifiedSuffix
	}
	raw, err := os.ReadFile(targetPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, agy.ErrNoCredentials
	}
	return raw, err
}

func isolatedAgyEnv(home string) []string {
	return agy.IsolatedAgyEnv(os.Environ(), home, false)
}

func (a *App) existingRefreshToken(tokenFile agy.TokenFile) string {
	claims, err := tokenFile.Claims()
	if err != nil || claims.Subject == "" {
		return ""
	}
	reg, err := a.Store.Load()
	if err != nil {
		return ""
	}
	for i := range reg.Accounts {
		if reg.Accounts[i].Subject != claims.Subject || !reg.Accounts[i].SameScope(tokenFile.AuthMethod, tokenFile.ProjectID) {
			continue
		}
		raw, err := a.Store.LoadToken(reg.Accounts[i].ID)
		if err != nil {
			return ""
		}
		old, err := agy.ParseTokenFile(raw)
		if err != nil {
			return ""
		}
		return old.Token.RefreshToken
	}
	return ""
}

func (a *App) currentDesktopKeeperHint() string {
	keeper, err := a.desktopStateKeeper("")
	if err != nil {
		return ""
	}
	return keeper
}

func (a *App) finishLogin(result registry.UpsertResult, report agy.WriteReport, warnings []string) int {
	return a.finishLoginWithDesktop(result, report, desktopSyncResult{}, warnings)
}

func (a *App) finishLoginWithDesktop(result registry.UpsertResult, report agy.WriteReport, deskRes desktopSyncResult, warnings []string) int {
	if a.JSON {
		for _, warning := range warnings {
			a.warn("%s", warning)
		}
		payload := map[string]any{
			"created": result.Created,
			"account": result.Account,
			"written": report.Written,
		}
		if deskRes.Switched || deskRes.Relaunched {
			payload["desktop_switched"] = deskRes.Switched
			payload["desktop_relaunched"] = deskRes.Relaunched
		}
		if err := a.emitJSON(payload); err != nil {
			return a.failCode("output_error", "", "could not write JSON output")
		}
		return 0
	}
	verb := "Updated"
	if result.Created {
		verb = "Added"
	}
	fmt.Fprintf(a.Out, "%s account %s [%s].\n", verb, result.Account.DisplayName(), result.Account.ID)
	if len(report.Written) > 0 {
		fmt.Fprintf(a.Out, "Wrote %s.\n", strings.Join(sourceNames(report.Written), " and "))
	}
	if deskRes.Switched {
		if deskRes.RestoredProfile {
			fmt.Fprintln(a.Out, "Restored Antigravity Desktop profile.")
		} else {
			fmt.Fprintln(a.Out, "Updated Antigravity Desktop state.")
		}
		if deskRes.Relaunched {
			fmt.Fprintln(a.Out, "Relaunched Antigravity Desktop.")
		}
	}
	for _, warning := range warnings {
		fmt.Fprintf(a.Err, "warning: %s\n", warning)
	}
	if deskRes.Switched && !deskRes.Relaunched {
		fmt.Fprintln(a.Out, "Restart agy and Antigravity Desktop for the new account to take effect.")
	} else {
		fmt.Fprintln(a.Out, "Restart agy for the new account to take effect.")
	}
	return 0
}

func sourceNames(sources []agy.Source) []string {
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		if source == agy.SourceKeyring {
			names = append(names, "OS keyring")
		} else {
			names = append(names, "file mirror")
		}
	}
	return names
}

func isYes(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value == "y" || value == "yes"
}
