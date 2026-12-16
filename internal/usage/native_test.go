package usage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

func TestUnifiedQuotaUsesIsolatedNativeCLI(t *testing.T) {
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
test -z "$DBUS_SESSION_BUS_ADDRESS"
credential="$HOME/.gemini/antigravity-cli/antigravity-oauth-token"
test -f "$credential"
grep -q 'preserve_this' "$credential"
if [ "$1" = login ]; then
  printf 'Signed in as %s (Google OAuth).\n' "$TEST_NATIVE_EMAIL"
  exit 0
fi
[ "$1" = usage ] && [ "$2" = --json ]
printf '%s\n' '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"group-5h","window":"5h","remaining_fraction":0.2}]}]}}}'
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	homeLog := filepath.Join(dir, "homes")
	t.Setenv("AGY_AUTH_AGY_PATH", binary)
	t.Setenv("TEST_NATIVE_EMAIL", "example@example.com")
	t.Setenv("TEST_NATIVE_HOMES", homeLog)
	token, err := agy.ParseTokenFile([]byte(`{"unified":true,"id_token_email":"example@example.com","token":{"refresh_token":"fixture"},"tier_display_name":"Google AI Pro","preserve_this":true}`))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{Now: func() time.Time { return usageTestNow }}
	ctx := context.Background()
	snapshot, err := client.Fetch(ctx, "a", token)
	if err != nil || snapshot.FiveHour == nil || snapshot.FiveHour.RemainingPercent != 20 || snapshot.Plan != "Pro" {
		t.Fatalf("snapshot = %+v, err = %v", snapshot, err)
	}
	full, err := client.FetchFull(ctx, "a", token)
	if err != nil || full.Err != nil || len(full.Groups.Groups) != 1 {
		t.Fatalf("full = %+v, err = %v", full, err)
	}
	t.Setenv("TEST_NATIVE_EMAIL", "wrong@example.com")
	if _, err := client.FetchGroups(ctx, token); !errors.Is(err, ErrAuth) {
		t.Fatalf("wrong identity error = %v", err)
	}
	verifyNativeCleanup(t, homeLog)
}

func verifyNativeCleanup(t *testing.T, homeLog string) {
	t.Helper()
	data, err := os.ReadFile(homeLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Fields(data)
	if len(lines) != 5 || !bytes.Equal(lines[0], lines[1]) || !bytes.Equal(lines[2], lines[3]) || bytes.Equal(lines[0], lines[2]) || bytes.Equal(lines[2], lines[4]) {
		t.Fatalf("unexpected usage subprocess calls: %q", lines)
	}
	for _, line := range lines {
		if _, err := os.Stat(string(line)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("temporary home still exists: %s (%v)", line, err)
		}
	}
}
