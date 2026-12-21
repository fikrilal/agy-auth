package usage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
	"github.com/fikrilal/agy-auth/internal/oauth"
)

var usageTestNow = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func usageTestToken(expiry time.Time) *agy.TokenFile {
	return &agy.TokenFile{
		Token: agy.Token{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			TokenType:    "Bearer",
			Expiry:       expiry.Format(time.RFC3339Nano),
		},
		AuthMethod: "consumer",
	}
}

func TestFetchPlanAndSummary(t *testing.T) {
	var requests []struct {
		method string
		auth   string
		ua     string
		body   map[string]any
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests = append(requests, struct {
			method string
			auth   string
			ua     string
			body   map[string]any
		}{request.URL.Path, request.Header.Get("Authorization"), request.Header.Get("User-Agent"), body})
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, ":loadCodeAssist"):
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"currentTier":             map[string]any{"id": "free-tier", "name": "Antigravity"},
				"paidTier":                map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
				"cloudaicompanionProject": "aicode-consumers",
			})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuotaSummary"):
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"groups": []any{
					map[string]any{"buckets": []any{
						map[string]any{"bucketId": "3p-weekly", "window": "weekly", "remainingFraction": 1, "resetTime": "2026-10-29T13:11:00Z"},
						map[string]any{"bucketId": "3p-5h", "window": "5h", "remainingFraction": 1, "resetTime": "2026-10-22T18:11:00Z"},
					}},
					map[string]any{"buckets": []any{
						map[string]any{"bucketId": "3p-weekly", "window": "weekly", "remainingFraction": 0.5, "resetTime": "2026-10-29T14:11:00Z"},
						map[string]any{"bucketId": "3p-5h", "window": "5h", "remainingFraction": 0.75, "resetTime": "2026-10-22T19:11:00Z"},
					}},
				},
			})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "project-1",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	snapshot, err := client.Fetch(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Plan != "Pro" {
		t.Errorf("plan = %q", snapshot.Plan)
	}
	if snapshot.FiveHour == nil || snapshot.FiveHour.RemainingPercent != 75 {
		t.Errorf("five hour = %+v", snapshot.FiveHour)
	}
	if snapshot.Weekly == nil || snapshot.Weekly.RemainingPercent != 50 {
		t.Errorf("weekly = %+v", snapshot.Weekly)
	}
	if snapshot.FiveHour.ResetsAt == nil || snapshot.FiveHour.ResetsAt.Hour() != 19 {
		t.Errorf("five hour reset = %v", snapshot.FiveHour.ResetsAt)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	for _, request := range requests {
		if request.auth != "Bearer access-token" {
			t.Errorf("authorization = %q", request.auth)
		}
		if !strings.HasPrefix(request.ua, "antigravity/") {
			t.Errorf("user agent = %q", request.ua)
		}
		if got := request.body["cloudaicompanionProject"]; got != nil && got != "project-1" {
			t.Errorf("project = %v", got)
		}
		if got := request.body["project"]; got != nil && got != "aicode-consumers" {
			t.Errorf("summary project = %v, want aicode-consumers", got)
		}
	}
}

func TestFetchRefreshesExpiredToken(t *testing.T) {
	refreshed := false
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			t.Errorf("authorization = %q", got)
		}
		writer.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(request.URL.Path, ":loadCodeAssist") {
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"paidTier": map[string]any{"id": "g1-pro-tier"},
			})
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{})
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "project-1",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
		RefreshToken: func(ctx context.Context, refreshToken string) (string, time.Time, error) {
			refreshed = true
			if refreshToken != "refresh-token" {
				t.Errorf("refresh token = %q", refreshToken)
			}
			return "refreshed-token", usageTestNow.Add(time.Hour), nil
		},
	}
	if _, err := client.Fetch(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if !refreshed {
		t.Error("expired token was not refreshed")
	}
}

func TestFetchFull(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, ":loadCodeAssist"):
			_ = json.NewEncoder(writer).Encode(map[string]any{"paidTier": map[string]any{"id": "g1-pro-tier"}})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuotaSummary"):
			_ = json.NewEncoder(writer).Encode(map[string]any{"groups": []any{
				map[string]any{"displayName": "Gemini Models", "buckets": []any{
					map[string]any{"bucketId": "gemini-weekly", "window": "weekly", "remainingFraction": 0.6, "resetTime": "2026-10-29T13:11:00Z"},
					map[string]any{"bucketId": "gemini-5h", "window": "5h", "remainingFraction": 0.8, "resetTime": "2026-10-22T18:11:00Z"},
				}},
			}})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuota"):
			_ = json.NewEncoder(writer).Encode(map[string]any{"buckets": []any{
				map[string]any{"modelId": "gemini-2.5-pro", "remainingFraction": 0.95, "resetTime": "2026-10-22T14:11:00Z"},
			}})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "project-1",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	full, err := client.FetchFull(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if full.Err != nil {
		t.Errorf("partial error = %v", full.Err)
	}
	if full.Snapshot.Plan != "Pro" || full.Snapshot.FiveHour == nil || full.Snapshot.FiveHour.RemainingPercent != 80 {
		t.Errorf("snapshot = %+v", full.Snapshot)
	}
	if full.Detail.Lowest() == nil || full.Detail.Lowest().RemainingPercent != 95 {
		t.Errorf("detail = %+v", full.Detail)
	}
	if len(full.Groups.Groups) != 1 || full.Groups.Groups[0].Name != "Gemini Models" {
		t.Errorf("groups = %+v", full.Groups)
	}
	if len(full.Groups.Groups[0].Buckets) != 2 || full.Groups.Groups[0].Buckets[0].RemainingPercent != 60 {
		t.Errorf("group buckets = %+v", full.Groups.Groups[0].Buckets)
	}
}

func TestFetchFullKeepsDetailWhenSummaryFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, ":loadCodeAssist"):
			_ = json.NewEncoder(writer).Encode(map[string]any{"paidTier": map[string]any{"id": "g1-pro-tier"}})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuotaSummary"):
			writer.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(writer).Encode(map[string]any{})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuota"):
			_ = json.NewEncoder(writer).Encode(map[string]any{"buckets": []any{
				map[string]any{"modelId": "gemini-2.5-pro", "remainingFraction": 0.95},
			}})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "project-1",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	full, err := client.FetchFull(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(full.Err, ErrForbidden) {
		t.Errorf("partial error = %v", full.Err)
	}
	if full.Detail.Lowest() == nil || full.Detail.Lowest().RemainingPercent != 95 {
		t.Errorf("detail = %+v", full.Detail)
	}
}

type fakeFullProvider struct {
	calls int
	full  Full
	err   error
}

func (f *fakeFullProvider) FetchFull(context.Context, string, *agy.TokenFile) (Full, error) {
	f.calls++
	return f.full, f.err
}

func TestFullCacheTTLAndStaleFallback(t *testing.T) {
	now := usageTestNow
	provider := &fakeFullProvider{full: Full{
		Snapshot: Snapshot{Plan: "Pro", FiveHour: &Window{RemainingPercent: 80}},
		Detail:   Detail{Buckets: []Model{{ModelID: "gemini-2.5-pro", RemainingPercent: 95}}},
		Groups:   Groups{Groups: []Group{{Name: "Gemini Models", Buckets: []GroupBucket{{Window: "5h", RemainingPercent: 80}}}}},
	}}
	cache := &FullCache{Provider: provider, TTL: time.Minute, Now: func() time.Time { return now }}
	token := usageTestToken(now.Add(time.Hour))

	first, err := cache.FetchFull(context.Background(), "acct_1", token)
	if err != nil || first.Detail.Lowest() == nil {
		t.Fatalf("first fetch = %+v, %v", first, err)
	}
	now = now.Add(30 * time.Second)
	second, err := cache.FetchFull(context.Background(), "acct_1", token)
	if err != nil || provider.calls != 1 || second.Snapshot.Stale {
		t.Fatalf("cached fetch calls=%d stale=%v err=%v", provider.calls, second.Snapshot.Stale, err)
	}

	now = now.Add(2 * time.Minute)
	provider.err = ErrTimeout
	stale, err := cache.FetchFull(context.Background(), "acct_1", token)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("stale error = %v", err)
	}
	if !stale.Snapshot.Stale || !stale.Detail.Stale || !stale.Groups.Stale || stale.Detail.Lowest() == nil {
		t.Fatalf("stale full = %+v", stale)
	}
}

func TestDetailLowestAndExhausted(t *testing.T) {
	detail := Detail{Buckets: []Model{
		{ModelID: "a", RemainingPercent: 100},
		{ModelID: "b", RemainingPercent: 20},
		{ModelID: "c", RemainingPercent: 20},
	}}
	if lowest := detail.Lowest(); lowest == nil || lowest.ModelID != "b" {
		t.Errorf("lowest = %+v", lowest)
	}
	if detail.Exhausted() {
		t.Error("detail should not be exhausted")
	}
	detail.Buckets[1].RemainingPercent = 0
	if !detail.Exhausted() {
		t.Error("detail should be exhausted")
	}
}

func TestFetchKeepsPlanOnForbiddenQuota(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(request.URL.Path, ":loadCodeAssist") {
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"paidTier": map[string]any{"id": "g1-pro-tier"},
			})
			return
		}
		writer.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"status": "PERMISSION_DENIED"}})
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "project-1",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	snapshot, err := client.Fetch(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(time.Hour)))
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("error = %v", err)
	}
	if snapshot.Plan != "Pro" {
		t.Errorf("plan = %q", snapshot.Plan)
	}
	if ShortError(err) != "forbidden" {
		t.Errorf("short error = %q", ShortError(err))
	}
}

type fakeUsageProvider struct {
	calls    int
	snapshot Snapshot
	err      error
}

func (f *fakeUsageProvider) Fetch(context.Context, string, *agy.TokenFile) (Snapshot, error) {
	f.calls++
	return f.snapshot, f.err
}

func TestCacheTTLAndStaleFallback(t *testing.T) {
	now := usageTestNow
	provider := &fakeUsageProvider{snapshot: Snapshot{
		Plan:      "Pro",
		FiveHour:  &Window{RemainingPercent: 80},
		UpdatedAt: now,
	}}
	cache := &Cache{Provider: provider, TTL: time.Minute, Now: func() time.Time { return now }}
	token := usageTestToken(now.Add(time.Hour))

	first, err := cache.Fetch(context.Background(), "acct_1", token)
	if err != nil || first.FiveHour == nil {
		t.Fatalf("first fetch = %+v, %v", first, err)
	}
	now = now.Add(30 * time.Second)
	second, err := cache.Fetch(context.Background(), "acct_1", token)
	if err != nil || provider.calls != 1 || second.Stale {
		t.Fatalf("cached fetch calls=%d stale=%v err=%v", provider.calls, second.Stale, err)
	}

	now = now.Add(2 * time.Minute)
	provider.err = ErrTimeout
	stale, err := cache.Fetch(context.Background(), "acct_1", token)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("stale error = %v", err)
	}
	if !stale.Stale || stale.FiveHour == nil || stale.FiveHour.RemainingPercent != 80 {
		t.Fatalf("stale snapshot = %+v", stale)
	}
}

func TestCacheSetTTL(t *testing.T) {
	cache := &Cache{TTL: time.Minute}
	cache.SetTTL(5 * time.Second)
	if got := cache.ttl(); got != 5*time.Second {
		t.Errorf("ttl = %s", got)
	}
	cache.SetTTL(0)
	if got := cache.ttl(); got != DefaultTTL {
		t.Errorf("default ttl = %s", got)
	}
}

func TestSummaryChoosesMostConstrainedWindow(t *testing.T) {
	var summary quotaSummaryResponse
	if err := json.Unmarshal([]byte(`{
		"groups": [
			{"buckets": [
				{"bucketId": "3p-5h", "window": "5h", "remainingFraction": 0.8, "resetTime": "2026-10-22T18:11:00Z"},
				{"bucketId": "3p-weekly", "window": "weekly", "remainingFraction": 0.6, "resetTime": "2026-10-29T13:11:00Z"}
			]},
			{"buckets": [
				{"bucketId": "3p-5h", "window": "5h", "remainingFraction": 0.2, "resetTime": "2026-10-22T19:11:00Z"},
				{"bucketId": "3p-weekly", "window": "weekly", "remainingFraction": 0.4, "resetTime": "2026-10-29T14:11:00Z"}
			]}
		]
	}`), &summary); err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot{}
	applySummary(&snapshot, summary)
	if snapshot.FiveHour == nil || snapshot.FiveHour.RemainingPercent != 20 {
		t.Errorf("five hour = %+v", snapshot.FiveHour)
	}
	if snapshot.Weekly == nil || snapshot.Weekly.RemainingPercent != 40 {
		t.Errorf("weekly = %+v", snapshot.Weekly)
	}
}

func TestSnapshotLimitGroup(t *testing.T) {
	snapshot := Snapshot{
		FiveHour: &Window{RemainingPercent: 100, Group: "Claude and GPT models"},
		Weekly:   &Window{RemainingPercent: 58, Group: "Gemini Models"},
	}
	if got := snapshot.LimitGroup(); got != "Gemini Models" {
		t.Errorf("limit group = %q", got)
	}
	snapshot.Weekly.RemainingPercent = 100
	if got := snapshot.LimitGroup(); got != "Claude and GPT models" {
		t.Errorf("tie group = %q", got)
	}
}

func TestSnapshotHasMixedLimitGroups(t *testing.T) {
	cases := []struct {
		name     string
		snapshot Snapshot
		want     bool
	}{
		{
			name: "split exhausted windows across different groups",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 0, Group: "Gemini Models"},
				Weekly:   &Window{RemainingPercent: 0, Group: "Claude and GPT models"},
			},
			want: true,
		},
		{
			name: "both windows partially depleted by different groups",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 75, Group: "Claude and GPT models"},
				Weekly:   &Window{RemainingPercent: 50, Group: "Gemini Models"},
			},
			want: true,
		},
		{
			name: "same group owns both depleted windows",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 95, Group: "Gemini Models"},
				Weekly:   &Window{RemainingPercent: 12, Group: "Gemini Models"},
			},
			want: false,
		},
		{
			name: "case insensitive group match",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 40, Group: "Gemini Models"},
				Weekly:   &Window{RemainingPercent: 20, Group: "gemini models"},
			},
			want: false,
		},
		{
			name: "five hour unconstrained at 100 percent",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 100, Group: "Claude and GPT models"},
				Weekly:   &Window{RemainingPercent: 58, Group: "Gemini Models"},
			},
			want: false,
		},
		{
			name: "both windows unconstrained at 100 percent",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 100, Group: "Claude and GPT models"},
				Weekly:   &Window{RemainingPercent: 100, Group: "Gemini Models"},
			},
			want: false,
		},
		{
			name: "missing window or group name",
			snapshot: Snapshot{
				FiveHour: &Window{RemainingPercent: 0, Group: "Gemini Models"},
				Weekly:   &Window{RemainingPercent: 0},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.snapshot.HasMixedLimitGroups(); got != tc.want {
				t.Errorf("HasMixedLimitGroups() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestShortError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{ErrMissingAuth, "missing_auth"},
		{ErrAuth, "auth"},
		{ErrForbidden, "forbidden"},
		{ErrTimeout, "timeout"},
		{ErrNetwork, "network"},
		{ErrInvalidResponse, "invalid_response"},
		{ErrRefresh, "refresh_failed"},
		{&HTTPError{Status: 500}, "http_500"},
		{errors.New("other"), "unavailable"},
	}
	for _, test := range cases {
		if got := ShortError(test.err); got != test.want {
			t.Errorf("ShortError(%v) = %q, want %q", test.err, got, test.want)
		}
	}
}

func TestDefaultProjectAndUserAgent(t *testing.T) {
	t.Setenv("AGY_AUTH_PROJECT_ID", "project-from-env")
	if got := DefaultProjectID(); got != "project-from-env" {
		t.Errorf("project = %q", got)
	}
	if got := DefaultUserAgent("1.2.3"); !strings.HasPrefix(got, "antigravity/cli/1.4.5") || !strings.Contains(got, "agy-auth/1.2.3") {
		t.Errorf("user agent = %q", got)
	}
}

func TestFetchGCPTokenUsesTokenProjectAndPayGoPlan(t *testing.T) {
	var seenLoadProject, seenSummaryProject any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(request.Body).Decode(&body)
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, ":loadCodeAssist"):
			seenLoadProject = body["cloudaicompanionProject"]
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"cloudaicompanionProject": "sample-gcp-project",
				"currentTier": map[string]any{
					"id":   "tier-free",
					"name": "Free",
				},
			})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuotaSummary"):
			seenSummaryProject = body["project"]
			_ = json.NewEncoder(writer).Encode(map[string]any{})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "fallback-project",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	tok := usageTestToken(usageTestNow.Add(time.Hour))
	tok.AuthMethod = agy.AuthMethodGCP
	tok.ProjectID = "sample-gcp-project"
	tok.Region = agy.RegionGlobal

	snapshot, err := client.Fetch(context.Background(), "acct_gcp", tok)
	if err != nil {
		t.Fatal(err)
	}
	if seenLoadProject != "sample-gcp-project" {
		t.Errorf("loadCodeAssist project = %v, want sample-gcp-project", seenLoadProject)
	}
	if seenSummaryProject != "sample-gcp-project" {
		t.Errorf("summary project = %v, want sample-gcp-project", seenSummaryProject)
	}
	if snapshot.Plan != "PayGo" {
		t.Errorf("plan = %q, want PayGo", snapshot.Plan)
	}
}

func TestFreeTierUsesResolvedCompanionProjectAcrossEndpoints(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(request.URL.Path, ":loadCodeAssist"):
			if body["cloudaicompanionProject"] != FallbackProjectID {
				t.Errorf("loadCodeAssist project = %v, want %q", body["cloudaicompanionProject"], FallbackProjectID)
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"currentTier":             map[string]any{"id": "free-tier", "name": "Free"},
				"cloudaicompanionProject": "  aicode-consumers  ",
			})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuotaSummary"):
			if body["project"] != "aicode-consumers" {
				writer.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"status": "PERMISSION_DENIED"}})
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"groups": []any{
					map[string]any{
						"displayName": "Gemini Models",
						"buckets": []any{
							map[string]any{"bucketId": "gemini-5h", "window": "5h", "remainingFraction": 0.9, "resetTime": "2026-10-22T18:00:00Z"},
						},
					},
				},
			})
		case strings.HasSuffix(request.URL.Path, ":retrieveUserQuota"):
			if body["project"] != "aicode-consumers" {
				writer.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"status": "PERMISSION_DENIED"}})
				return
			}
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"buckets": []any{
					map[string]any{"modelId": "gemini-2.5-pro", "remainingFraction": 0.9},
				},
			})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  FallbackProjectID,
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	token := usageTestToken(usageTestNow.Add(time.Hour))

	snapshot, err := client.Fetch(context.Background(), "acct_free", token)
	if err != nil {
		t.Fatalf("Fetch error = %v", err)
	}
	if snapshot.Plan != "Free" || snapshot.FiveHour == nil || snapshot.FiveHour.RemainingPercent != 90 {
		t.Fatalf("Fetch snapshot = %+v", snapshot)
	}

	full, err := client.FetchFull(context.Background(), "acct_free", token)
	if err != nil || full.Err != nil {
		t.Fatalf("FetchFull err=%v partial=%v", err, full.Err)
	}
	if full.Snapshot.Plan != "Free" || full.Detail.Lowest() == nil || full.Detail.Lowest().RemainingPercent != 90 || len(full.Groups.Groups) != 1 {
		t.Fatalf("FetchFull = %+v", full)
	}

	groups, err := client.FetchGroups(context.Background(), token)
	if err != nil {
		t.Fatalf("FetchGroups error = %v", err)
	}
	if len(groups.Groups) != 1 || len(groups.Groups[0].Buckets) != 1 || groups.Groups[0].Buckets[0].RemainingPercent != 90 {
		t.Fatalf("FetchGroups = %+v", groups)
	}
}

func TestLoadCodeAssistFallsBackWhenResolvedProjectEmpty(t *testing.T) {
	var seenSummaryProject any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(request.Body).Decode(&body)
		writer.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(request.URL.Path, ":loadCodeAssist") {
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"currentTier":             map[string]any{"id": "free-tier"},
				"cloudaicompanionProject": "   ",
			})
			return
		}
		seenSummaryProject = body["project"]
		_ = json.NewEncoder(writer).Encode(map[string]any{})
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		ProjectID:  "configured-project",
		UserAgent:  "antigravity/test",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	if _, err := client.Fetch(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if seenSummaryProject != "configured-project" {
		t.Fatalf("summary project = %v, want configured-project", seenSummaryProject)
	}
}

func TestRefreshPreservesClientDiscoveryError(t *testing.T) {
	client := &Client{
		Now: func() time.Time { return usageTestNow },
		RefreshToken: func(context.Context, string) (string, time.Time, error) {
			return "", time.Time{}, oauth.ErrClientDiscovery
		},
	}
	_, err := client.Fetch(context.Background(), "acct_1", usageTestToken(usageTestNow.Add(-time.Hour)))
	if err == nil {
		t.Fatal("expected refresh error")
	}
	if !errors.Is(err, ErrRefresh) {
		t.Errorf("expected errors.Is(err, ErrRefresh), got %v", err)
	}
	if !errors.Is(err, oauth.ErrClientDiscovery) {
		t.Errorf("expected errors.Is(err, oauth.ErrClientDiscovery), got %v", err)
	}
	if got := ShortError(err); got != "refresh_failed" {
		t.Errorf("ShortError(err) = %q, want refresh_failed", got)
	}
}
