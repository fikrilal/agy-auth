package agy

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	EnvUnified               = "AGY_AUTH_UNIFIED"
	EnvForceFileTokenStorage = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"

	LegacyTokenFileName        = "antigravity-oauth-token"
	UnifiedSuffix              = "-unified"
	UnifiedSessionSuffix       = "-unified-session"
	UnifiedTokenFileName       = LegacyTokenFileName + UnifiedSuffix
	UnifiedSessionFileName     = KeyringUser + UnifiedSessionSuffix
	FileUnifiedSessionFileName = LegacyTokenFileName + UnifiedSessionSuffix
)

type bypassProbe struct {
	goos     string
	getenv   func(string) string
	getuid   func() int
	stat     func(string) (os.FileInfo, error)
	readFile func(string) ([]byte, error)
}

func defaultBypassProbe() bypassProbe {
	return bypassProbe{
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		getuid:   os.Getuid,
		stat:     os.Stat,
		readFile: os.ReadFile,
	}
}

// ForceFileTokenStorageFromEnv reports whether agy's own force-file toggle
// (AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1|true) is enabled.
func ForceFileTokenStorageFromEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	value := strings.TrimSpace(getenv(EnvForceFileTokenStorage))
	return value == "1" || strings.EqualFold(value, "true")
}

// DetectAgyKeyringBypass reports whether agy 1.6+ bypasses the OS keyring in
// the current environment and therefore tracks unified sessions via the
// file-adjacent marker (<tokenFile>-unified-session) instead of
// ~/.gemini/antigravity-unified-session.
//
// On darwin over SSH, agy checks Keychain lock state dynamically; agy-auth
// avoids spawning /usr/bin/security here and instead keeps the primary marker
// unless AGY_CLI_FORCE_FILE_TOKEN_STORAGE is set, with a fallback to the
// file-adjacent marker when only that marker exists (preserved across
// subsequent unified writes).
func DetectAgyKeyringBypass() bool {
	return defaultBypassProbe().keyringBypassed()
}

func detectDarwinSSH() bool {
	return defaultBypassProbe().isDarwinSSH()
}

func (p bypassProbe) isDarwinSSH() bool {
	return p.goos == "darwin" && isSSHSession(p.getenv)
}

func (p bypassProbe) keyringBypassed() bool {
	if ForceFileTokenStorageFromEnv(p.getenv) {
		return true
	}
	if p.goos == "android" {
		return true
	}
	if p.goos != "darwin" && isSSHSession(p.getenv) {
		return true
	}
	if p.goos == "linux" {
		if p.isWSL() || p.isContainer() || p.isMissingDBus() {
			return true
		}
	}
	return false
}

func isSSHSession(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return getenv("SSH_TTY") != "" || getenv("SSH_CLIENT") != "" || getenv("SSH_CONNECTION") != ""
}

func (p bypassProbe) isWSL() bool {
	if p.getenv != nil && (p.getenv("WSL_DISTRO_NAME") != "" || p.getenv("WSL_INTEROP") != "") {
		return true
	}
	if p.readFile == nil {
		return false
	}
	raw, err := p.readFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(raw))
	return strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
}

func (p bypassProbe) isContainer() bool {
	if p.stat != nil {
		if _, err := p.stat("/.dockerenv"); err == nil {
			return true
		}
	}
	if p.readFile == nil {
		return false
	}
	raw, err := p.readFile("/proc/1/cgroup")
	if err != nil {
		return false
	}
	text := string(raw)
	return strings.Contains(text, "docker") ||
		strings.Contains(text, "containerd") ||
		strings.Contains(text, "kubepods")
}

func (p bypassProbe) isMissingDBus() bool {
	var addr string
	var runtimeDir string
	if p.getenv != nil {
		addr = p.getenv("DBUS_SESSION_BUS_ADDRESS")
		runtimeDir = p.getenv("XDG_RUNTIME_DIR")
	}
	if addr != "" && addr != "none:" && addr != "disabled:" {
		return false
	}
	if p.stat == nil {
		return true
	}
	var socketPath string
	if runtimeDir != "" {
		socketPath = filepath.Join(runtimeDir, "bus")
	} else {
		if p.getuid == nil {
			return true
		}
		socketPath = fmt.Sprintf("/run/user/%d/bus", p.getuid())
	}
	info, err := p.stat(socketPath)
	if err != nil {
		return true
	}
	return info.Mode()&os.ModeSocket == 0
}

// IsolatedAgyEnv returns a sanitized subprocess environment for running agy
// inside an isolated temporary home directory without touching host config,
// host OS keyrings, host project overrides, or ambient auth credentials.
// When noColor is true, ANSI color override variables are stripped and
// NO_COLOR=1 is set.
func IsolatedAgyEnv(base []string, home string, noColor bool) []string {
	stripped := map[string]bool{
		"HOME":                             true,
		"USERPROFILE":                      true,
		"HOMEDRIVE":                        true,
		"HOMEPATH":                         true,
		"APPDATA":                          true,
		"LOCALAPPDATA":                     true,
		"XDG_CONFIG_HOME":                  true,
		"XDG_CACHE_HOME":                   true,
		"XDG_DATA_HOME":                    true,
		"XDG_STATE_HOME":                   true,
		"XDG_RUNTIME_DIR":                  true,
		"DBUS_SESSION_BUS_ADDRESS":         true,
		"AGY_CLI_DISABLE_AUTO_UPDATE":      true,
		"AGY_CLI_FORCE_FILE_TOKEN_STORAGE": true,
		"AGY_AUTH_UNIFIED":                 true,
		"AGY_UNIFIED_LOGIN":                true,
		"AGY_ADC_AUTH":                     true,
		"ANTIGRAVITY_GEMINI_DIR":           true,
		"GEMINI_HOME":                      true,
		"ANTIGRAVITY_APP_DATA_DIR":         true,
		"ANTIGRAVITY_CONFIG_REL_DIR":       true,
		"ANTIGRAVITY_CREDENTIAL_SCOPE":     true,
		"ANTIGRAVITY_PROJECT_ID":           true,
		"GEMINI_DEFAULT_PROJECT":           true,
		"GOOGLE_CLOUD_PROJECT":             true,
		"GOOGLE_CLOUD_LOCATION":            true,
		"GOOGLE_CLOUD_REGION":              true,
		"GOOGLE_CLOUD_QUOTA_PROJECT":       true,
		"CLOUDSDK_CORE_PROJECT":            true,
		"CLOUDSDK_CONFIG":                  true,
		"CLOUDSDK_CORE_ACCOUNT":            true,
		"CLOUDSDK_ACTIVE_CONFIG_NAME":      true,
		"GEMINI_API_KEY":                   true,
		"GOOGLE_APPLICATION_CREDENTIALS":   true,
	}
	if noColor {
		stripped["FORCE_COLOR"] = true
		stripped["CLICOLOR_FORCE"] = true
		stripped["NO_COLOR"] = true
	}

	env := make([]string, 0, len(base)+16)
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			upper := strings.ToUpper(key)
			if stripped[upper] || strings.HasPrefix(upper, "AGY_LLM_GATEWAY_") {
				continue
			}
		}
		env = append(env, entry)
	}
	// Force file-based token storage so agy 1.6+ never reads or mutates the
	// host OS keyring (including Windows Credential Manager and macOS Keychain).
	// Also point DBUS_SESSION_BUS_ADDRESS at a nonexistent socket inside the
	// temp home (empty string causes godbus to fall back to /run/user/<uid>/bus)
	// as defense-in-depth for older agy builds on Linux.
	env = append(env,
		"HOME="+home,
		"USERPROFILE="+home,
		"APPDATA="+filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"XDG_RUNTIME_DIR=",
		"DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(home, "disabled-dbus"),
		EnvForceFileTokenStorage+"=1",
		"AGY_CLI_DISABLE_AUTO_UPDATE=1",
	)
	if noColor {
		env = append(env, "NO_COLOR=1")
	}
	if vol := filepath.VolumeName(home); vol != "" {
		env = append(env, "HOMEDRIVE="+vol, "HOMEPATH="+strings.TrimPrefix(home, vol))
	}
	return env
}

func unifiedTokenFilePath(legacyPath string) string {
	if legacyPath == "" {
		return ""
	}
	return legacyPath + UnifiedSuffix
}

func fileSessionFlagPath(legacyPath string) string {
	if legacyPath == "" {
		return ""
	}
	return legacyPath + UnifiedSessionSuffix
}
