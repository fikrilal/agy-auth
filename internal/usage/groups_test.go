package usage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
)

func TestGroupsChooseMostConstrainedWindow(t *testing.T) {
	groups, err := parseNativeGroups([]byte(`{
		"status": "SUCCESS",
		"command": {"name":"usage","data":{
			"description": "Shared limits",
			"groups": [
				{"name": "Gemini Models", "buckets": [
					{"id": "gemini-5h", "remaining_fraction": 0.8, "reset_time": "2026-10-22T18:11:00Z"},
					{"id": "gemini-weekly", "remaining_fraction": 0.4, "reset_time": "2026-10-29T13:11:00Z"}
				]},
				{"name": "Claude and GPT models", "buckets": [
					{"id": "3p-5h", "window": "5h", "remaining_fraction": 0.2, "reset_time": "2026-10-22T19:11:00Z"},
					{"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.6, "reset_time": "2026-10-29T14:11:00Z"}
				]}
			]
		}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(groups.Groups) != 2 || groups.Description != "Shared limits" {
		t.Fatalf("groups = %+v", groups)
	}
	snapshot := nativeSnapshot(groups, nil)
	if got := snapshot.FiveHour; got == nil || got.RemainingPercent != 20 || got.Group != "Claude and GPT models" ||
		got.ResetsAt == nil || got.ResetsAt.Format(time.RFC3339) != "2026-10-22T19:11:00Z" {
		t.Errorf("five hour = %+v", got)
	}
	if got := snapshot.Weekly; got == nil || got.RemainingPercent != 40 || got.Group != "Gemini Models" ||
		got.ResetsAt == nil || got.ResetsAt.Format(time.RFC3339) != "2026-10-29T13:11:00Z" {
		t.Errorf("weekly = %+v", got)
	}
}

func TestQuotaRequiresVerifiableIdentityAndCLI(t *testing.T) {
	t.Setenv("AGY_AUTH_AGY_PATH", filepath.Join(t.TempDir(), "missing-agy"))
	client := &Client{}
	ctx := context.Background()
	token := usageTestToken(usageTestNow.Add(-time.Hour))
	for _, invalid := range []*agy.TokenFile{nil, token, {IDTokenEmail: "user@example.com"}} {
		if _, err := client.FetchGroups(ctx, invalid); !errors.Is(err, ErrMissingAuth) {
			t.Errorf("invalid credential error = %v, want ErrMissingAuth", err)
		}
	}
	token.IDTokenEmail = "user@example.com"
	token.UserTier = "g1-pro-tier"
	snapshot, err := client.Fetch(ctx, "acct", token)
	if !errors.Is(err, ErrUnavailable) || snapshot.Plan != "Pro" || snapshot.FiveHour != nil || snapshot.Weekly != nil {
		t.Fatalf("missing CLI snapshot = %+v, err = %v", snapshot, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := client.FetchFull(canceled, "acct", token); !errors.Is(err, ErrTimeout) {
		t.Errorf("canceled lookup error = %v, want ErrTimeout", err)
	}
}
