package usage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
)

func TestParseNativeGroups(t *testing.T) {
	payload := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"description":"Shared limits","groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","remaining_fraction":0.78,"window":"weekly"},{"id":"gemini-5h","remaining_fraction":0,"window":"5h","reset_time":"2026-12-16T21:51:33Z"},{"id":"missing","window":"weekly"}]},{"name":"All Models","buckets":[{"id":"model","remaining_fraction":1}]}]}}}`)
	groups, err := parseNativeGroups(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups.Groups) != 1 || len(groups.Groups[0].Buckets) != 2 || groups.Description != "Shared limits" {
		t.Fatalf("groups = %+v", groups)
	}
	snapshot := nativeSnapshot(groups, &agy.TokenFile{TierDisplayName: "Google AI Pro"})
	if snapshot.Plan != "Pro" || snapshot.FiveHour == nil || snapshot.FiveHour.RemainingPercent != 0 || snapshot.FiveHour.ResetsAt == nil || snapshot.Weekly == nil || snapshot.Weekly.RemainingPercent != 78 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	gcpSnapshot := nativeSnapshot(groups, &agy.TokenFile{AuthMethod: agy.AuthMethodGCP, ProjectID: "proj-1"})
	if gcpSnapshot.Plan != "PayGo" {
		t.Fatalf("gcp snapshot plan = %q, want PayGo", gcpSnapshot.Plan)
	}
	gcpFreeSnapshot := nativeSnapshot(groups, &agy.TokenFile{AuthMethod: agy.AuthMethodGCP, ProjectID: "proj-1", UserTier: "free-tier"})
	if gcpFreeSnapshot.Plan != "PayGo" {
		t.Fatalf("gcp free-tier snapshot plan = %q, want PayGo", gcpFreeSnapshot.Plan)
	}
	rawTierSnapshot := nativeSnapshot(groups, &agy.TokenFile{UserTier: "custom-tier"})
	if rawTierSnapshot.Plan != "custom-tier" {
		t.Fatalf("raw tier snapshot plan = %q, want custom-tier", rawTierSnapshot.Plan)
	}
	nilSnapshot := nativeSnapshot(groups, nil)
	if nilSnapshot.Plan != "" || nilSnapshot.FiveHour == nil {
		t.Fatalf("nil token snapshot = %+v", nilSnapshot)
	}
	for _, tc := range []struct {
		input string
		want  error
	}{
		{"garbled output", ErrInvalidResponse},
		{`{"status":"FAILED"}`, ErrUnavailable},
		{`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`, ErrUnavailable},
	} {
		if _, err := parseNativeGroups([]byte(tc.input)); !errors.Is(err, tc.want) {
			t.Errorf("got %v, want %v", err, tc.want)
		}
	}
}

func TestNativeOutputLimit(t *testing.T) {
	var output nativeOutput
	if _, err := output.Write(make([]byte, maxResponseBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := output.Write([]byte("x")); err == nil || !output.overflow || output.buffer.Len() != maxResponseBytes {
		t.Fatalf("overflow = %t, bytes = %d, err = %v", output.overflow, output.buffer.Len(), err)
	}
}

func TestQuotaUsesIsolatedNativeCLI(t *testing.T) {
	for _, tc := range []struct {
		name, credential, plan string
	}{
		{"unified", `{"unified":true,"id_token_email":"example@example.com","token":{"refresh_token":"fixture"},"tier_display_name":"Google AI Pro","preserve_this":true}`, "Pro"},
		{"legacy", `{"auth_method":"consumer","id_token_email":"example@example.com","token":{"access_token":"fixture","expiry":"2099-01-01T00:00:00Z"},"user_tier":"free-tier","preserve_this":true}`, "Free"},
		{"expired", `{"auth_method":"consumer","id_token_email":"example@example.com","token":{"access_token":"fixture","expiry":"2000-01-01T00:00:00Z","refresh_token":"fixture"},"preserve_this":true}`, ""},
		{"gcp", `{"auth_method":"gcp","id_token_email":"example@example.com","project_id":"fixture-project","region":"eu","token":{"refresh_token":"fixture"},"preserve_this":true}`, "PayGo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testIsolatedNativeCLI(t, tc.credential, tc.plan)
		})
	}
}

func testIsolatedNativeCLI(t *testing.T, credentialJSON, plan string) {
	if runtime.GOOS == "windows" {
		t.Skip("native CLI test stub is a POSIX script")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "agy")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$HOME" >> "$TEST_NATIVE_HOMES"
test "$(pwd -P)" = "$(cd "$HOME" && pwd -P)"
test "$AGY_CLI_DISABLE_AUTO_UPDATE" = 1
test "$NO_COLOR" = 1
test "$DBUS_SESSION_BUS_ADDRESS" = "unix:path=$HOME/disabled-dbus"
test -z "${XDG_RUNTIME_DIR:-}"
test -z "${FORCE_COLOR:-}"
test -z "${ANTIGRAVITY_PROJECT_ID:-}"
test -z "${AGY_AUTH_UNIFIED:-}"
credential="$HOME/.gemini/antigravity-cli/antigravity-oauth-token"
test -f "$credential"
cmp -s "$credential" "$TEST_NATIVE_ORIGINAL"
test "$(ls -ld "$credential" | cut -c1-10)" = "-rw-------"
settings="$HOME/.gemini/antigravity-cli/settings.json"
if grep -q 'fixture-project' "$credential"; then
  grep -q '"project": "fixture-project"' "$settings"
  grep -q '"location": "eu"' "$settings"
else
  test ! -e "$settings"
fi
test "$#" = 2
if [ "$1" = login ]; then
  test "$2" = --status
  printf 'Signed in as %s (Google OAuth).\n' "$TEST_NATIVE_EMAIL"
  exit 0
fi
test "$1" = usage
test "$2" = --json
printf '%s\n' '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"group-5h","window":"5h","remaining_fraction":0.2}]}]}}}'
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	homeLog := filepath.Join(dir, "homes")
	t.Setenv("AGY_AUTH_AGY_PATH", binary)
	t.Setenv("TEST_NATIVE_EMAIL", "example@example.com")
	t.Setenv("TEST_NATIVE_HOMES", homeLog)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1000/bus")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	t.Setenv("FORCE_COLOR", "1")
	t.Setenv("ANTIGRAVITY_PROJECT_ID", "leaked-project")
	t.Setenv("AGY_AUTH_UNIFIED", "1")
	original := filepath.Join(dir, "fixture.json")
	if err := os.WriteFile(original, []byte(credentialJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_NATIVE_ORIGINAL", original)
	token, err := agy.ParseTokenFile([]byte(credentialJSON))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{Now: func() time.Time { return usageTestNow }}
	ctx := context.Background()
	snapshot, err := client.Fetch(ctx, "a", token)
	if err != nil || snapshot.FiveHour == nil || snapshot.FiveHour.RemainingPercent != 20 || snapshot.Plan != plan {
		t.Fatalf("snapshot = %+v, err = %v", snapshot, err)
	}
	full, err := client.FetchFull(ctx, "a", token)
	if err != nil || len(full.Groups.Groups) != 1 || full.Snapshot.Plan != plan || full.Snapshot.FiveHour == nil || full.Snapshot.FiveHour.RemainingPercent != 20 || !full.Groups.UpdatedAt.Equal(usageTestNow) {
		t.Fatalf("full = %+v, err = %v", full, err)
	}
	groups, err := client.FetchGroups(ctx, token)
	if err != nil || len(groups.Groups) != 1 || groups.Groups[0].Name != "Gemini Models" || !groups.UpdatedAt.Equal(usageTestNow) {
		t.Fatalf("groups = %+v, err = %v", groups, err)
	}
	t.Setenv("TEST_NATIVE_EMAIL", "wrong@example.com")
	if groups, err := client.FetchGroups(ctx, token); !errors.Is(err, ErrAuth) || !groups.UpdatedAt.IsZero() {
		t.Fatalf("wrong identity groups = %+v, error = %v", groups, err)
	}
	verifyNativeCleanup(t, homeLog)
}

func TestIsolatedNativeEnv(t *testing.T) {
	home := filepath.Join(t.TempDir(), "isolated")
	base := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/real/home",
		"XDG_CONFIG_HOME=/real/config",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		"XDG_RUNTIME_DIR=/run/user/1000",
		"FORCE_COLOR=1",
		"CLICOLOR_FORCE=1",
		"ANTIGRAVITY_PROJECT_ID=leaked-proj",
		"GEMINI_API_KEY=secret-placeholder",
		"GOOGLE_APPLICATION_CREDENTIALS=/real/creds.json",
		"AGY_AUTH_UNIFIED=1",
		"AGY_AUTH_AGY_TOKEN_FILE=/real/creds",
		"AGY_AUTH_CLIENT_SECRET=placeholder",
		"GOOGLE_API_KEY=placeholder",
		"CUSTOM_KEEP=ok",
	}
	env := isolatedNativeEnv(base, home)
	got := map[string]string{}
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("invalid env entry %q", entry)
		}
		got[k] = v
	}
	if got["PATH"] != "/usr/bin:/bin" || got["CUSTOM_KEEP"] != "ok" {
		t.Fatalf("unexpected preserved env: %+v", got)
	}
	if got["HOME"] != home || got["USERPROFILE"] != home {
		t.Fatalf("HOME=%q USERPROFILE=%q, want %q", got["HOME"], got["USERPROFILE"], home)
	}
	if wantDBus := "unix:path=" + filepath.Join(home, "disabled-dbus"); got["DBUS_SESSION_BUS_ADDRESS"] != wantDBus {
		t.Fatalf("DBUS_SESSION_BUS_ADDRESS = %q, want %q", got["DBUS_SESSION_BUS_ADDRESS"], wantDBus)
	}
	if got["NO_COLOR"] != "1" || got["AGY_CLI_DISABLE_AUTO_UPDATE"] != "1" || got["XDG_RUNTIME_DIR"] != "" {
		t.Fatalf("unexpected control env: NO_COLOR=%q AUTO=%q RUNTIME=%q", got["NO_COLOR"], got["AGY_CLI_DISABLE_AUTO_UPDATE"], got["XDG_RUNTIME_DIR"])
	}
	for _, stripped := range []string{"FORCE_COLOR", "CLICOLOR_FORCE", "ANTIGRAVITY_PROJECT_ID", "GEMINI_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "AGY_AUTH_UNIFIED", "AGY_AUTH_AGY_TOKEN_FILE", "AGY_AUTH_CLIENT_SECRET", "GOOGLE_API_KEY"} {
		if _, exists := got[stripped]; exists {
			t.Errorf("expected %s to be stripped", stripped)
		}
	}
}

func TestNativeIdentityMatches(t *testing.T) {
	for _, tc := range []struct {
		name, output, email string
		want                bool
	}{
		{"standard", "Signed in as user@example.com (Google OAuth).\n", "user@example.com", true},
		{"case insensitive", "Signed in as USER@EXAMPLE.COM\n", "user@example.com", true},
		{"trailing period", "Signed in as user@example.com.\n", "user@example.com", true},
		{"angle brackets and tabs", "  Signed in as\t<user@example.com>, active\n", "user@example.com", true},
		{"different email", "Signed in as other@example.com (Google OAuth).\n", "user@example.com", false},
		{"empty email", "Signed in as user@example.com\n", "", false},
		{"whitespace email", "Signed in as user@example.com\n", "   ", false},
		{"empty identity", "Signed in as   \n", "user@example.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nativeIdentityMatches(tc.output, tc.email); got != tc.want {
				t.Fatalf("nativeIdentityMatches(%q, %q) = %t, want %t", tc.output, tc.email, got, tc.want)
			}
		})
	}
}

func TestUnifiedFetchFullErrorPreservesFullCacheStaleFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native CLI test stub is a POSIX script")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "agy")
	script := `#!/bin/sh
set -eu
if [ "$1" = login ]; then
  printf 'Signed in as example@example.com (Google OAuth).\n'
  exit 0
fi
if [ "${TEST_NATIVE_FAIL:-0}" = "1" ]; then
  exit 1
fi
printf '%s\n' '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"group-5h","window":"5h","remaining_fraction":0.6}]}]}}}'
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_AUTH_AGY_PATH", binary)
	t.Setenv("TEST_NATIVE_FAIL", "0")

	now := usageTestNow
	token, err := agy.ParseTokenFile([]byte(`{"unified":true,"id_token_email":"example@example.com","token":{"refresh_token":"fixture"},"tier_display_name":"Google AI Pro"}`))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{Now: func() time.Time { return now }}
	cache := &FullCache{Provider: client, TTL: time.Minute, Now: func() time.Time { return now }}

	first, err := cache.FetchFull(context.Background(), "acct_unified", token)
	if err != nil || first.Snapshot.FiveHour == nil || first.Snapshot.FiveHour.RemainingPercent != 60 {
		t.Fatalf("first fetch = %+v, err = %v", first, err)
	}

	now = now.Add(2 * time.Minute)
	t.Setenv("TEST_NATIVE_FAIL", "1")
	stale, err := cache.FetchFull(context.Background(), "acct_unified", token)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on failure, got %v", err)
	}
	if !stale.Snapshot.Stale || !stale.Groups.Stale || stale.Snapshot.FiveHour == nil || stale.Snapshot.FiveHour.RemainingPercent != 60 {
		t.Fatalf("expected stale cached fallback on unified FetchFull error, got %+v", stale)
	}
}

func verifyNativeCleanup(t *testing.T, homeLog string) {
	t.Helper()
	data, err := os.ReadFile(homeLog)
	if err != nil {
		t.Fatal(err)
	}
	homes := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(homes) != 7 {
		t.Fatalf("expected three status/usage pairs and one failed identity check, got %q", homes)
	}
	seen := map[string]bool{}
	for i := 0; i < len(homes); i += 2 {
		home := homes[i]
		if seen[home] || (i+1 < len(homes) && homes[i+1] != home) {
			t.Fatalf("unexpected usage subprocess homes: %q", homes)
		}
		seen[home] = true
		if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temporary home still exists: %s (%v)", home, err)
		}
	}
}
