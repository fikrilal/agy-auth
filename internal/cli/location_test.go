package cli

import (
	"encoding/json"
	"testing"

	"github.com/fikrilal/agy-auth/internal/agy"
	"github.com/fikrilal/agy-auth/internal/usage"
)

func TestEnrichUsageFullClearsStaleQuotaOnLocationBlock(t *testing.T) {
	env := newTestEnv(t, true)
	app, _, _ := env.app("")
	tf, err := agy.ParseTokenFile(env.raw)
	if err != nil {
		t.Fatal(err)
	}
	staleSnap := usageSnapshot()
	staleSnap.Stale = true
	staleGroups := usage.Groups{
		Stale: true,
		Groups: []usage.Group{{
			Name:    "Gemini Models",
			Buckets: []usage.GroupBucket{{ID: "g-5h", Window: "5h", RemainingPercent: 75}},
		}},
	}
	app.UsageFull = &testFullProvider{
		full: usage.Full{Snapshot: staleSnap, Groups: staleGroups},
		err:  usage.ErrLocation,
	}
	rows := []accountRow{{ID: "acct_1", Email: "user@example.com", token: tf}}
	failures := app.enrichUsageFull(rows)
	if failures[usage.LocationCode] != 1 {
		t.Fatalf("failures = %+v, want %s=1", failures, usage.LocationCode)
	}
	if rows[0].UsageError != usage.LocationCode {
		t.Fatalf("UsageError = %q, want %q", rows[0].UsageError, usage.LocationCode)
	}
	if rows[0].Plan != "" || rows[0].Usage != nil || rows[0].groups != nil || rows[0].detail != nil {
		t.Fatalf("expected stale plan and quota cleared on location denial, got plan=%q usage=%+v groups=%+v detail=%+v", rows[0].Plan, rows[0].Usage, rows[0].groups, rows[0].detail)
	}
}

func TestListJSONOmitsPlanOnLocationBlock(t *testing.T) {
	env := newTestEnv(t, true)
	app, _, errOut := env.app("")
	if code := app.Run([]string{"add", "--alias", "personal"}); code != 0 {
		t.Fatalf("add exit = %d, stderr = %s", code, errOut)
	}

	app, out, errOut := env.app("")
	app.Usage = &testUsageProvider{
		snapshot: usageSnapshot(),
		err:      usage.ErrLocation,
	}
	if code := app.Run([]string{"list", "--json"}); code != 0 {
		t.Fatalf("list --json exit = %d, stderr = %s", code, errOut)
	}
	envl := decodeTestEnvelope(t, out)
	var data struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if err := json.Unmarshal(envl.Data, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Accounts) != 1 {
		t.Fatalf("accounts = %+v", data.Accounts)
	}
	acct := data.Accounts[0]
	if acct["usage_error"] != usage.LocationCode {
		t.Fatalf("usage_error = %v, want %q", acct["usage_error"], usage.LocationCode)
	}
	if _, hasPlan := acct["plan"]; hasPlan {
		t.Fatalf("expected plan omitted on location denial, got %+v", acct)
	}
	if _, hasUsage := acct["usage"]; hasUsage {
		t.Fatalf("expected usage omitted on location denial, got %+v", acct)
	}
}

func TestLocationSelection(t *testing.T) {
	full := &usage.Snapshot{FiveHour: &usage.Window{RemainingPercent: 100}}
	rows := []accountRow{{Active: true, ID: "pro", UsageError: usage.LocationCode},
		{ID: "blocked", Usage: full, UsageError: usage.LocationCode},
		{ID: "main", Usage: full}}
	if got := autoSwitchCandidate(rows); got == nil || got.ID != "main" {
		t.Fatal("expected eligible main")
	}
	if autoSwitchCandidate(rows[:2]) != nil {
		t.Fatal("selected blocked account")
	}
	rows[0].UsageError = "forbidden"
	if autoSwitchCandidate(rows) != nil {
		t.Fatal("generic 403 treated as location")
	}
}

func TestPlanColumnWidth(t *testing.T) {
	for _, row := range []accountRow{{Plan: "Google AI Ultra"}, {UsageError: usage.LocationCode}} {
		cols, ok := accountTableLayout([]accountRow{row})
		if !ok {
			t.Fatal("missing plan column")
		}
		label := new(App).planCell(row)
		if label == "" || label == "-" {
			t.Fatal("empty plan label")
		}
		for _, width := range []int{40, 80, 100, 140} {
			widths, selected := fitTableColumns(width, cols, []tableRow{{Cells: []string{"01", "*", "example", label}}})
			total := -2
			for _, i := range selected {
				total += widths[i] + 2
			}
			if total > width || widths[3] < len(label) {
				t.Fatalf("width %d: %v", width, widths)
			}
		}
	}
}
