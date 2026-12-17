package usage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
)

func TestLocation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{
			name:   "paid tier with empty allowedTiers and unsupported location",
			status: 200,
			body:   `{"paidTier":{"name":"Pro"},"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION"}]}`,
			want:   ErrLocation,
		},
		{
			name:   "active paid tier explicitly ineligible while another tier is allowed",
			status: 200,
			body:   `{"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"},"allowedTiers":[{"id":"free-tier"}],"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION","tierId":"g1-pro-tier"}]}`,
			want:   ErrLocation,
		},
		{
			name:   "active current tier explicitly ineligible while another tier is allowed",
			status: 200,
			body:   `{"currentTier":{"id":"free-tier"},"allowedTiers":[{"id":"standard-tier"}],"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION","tierId":"free-tier"}]}`,
			want:   ErrLocation,
		},
		{
			name:   "unused ultra tier ineligible while free tier is allowed",
			status: 200,
			body:   `{"currentTier":{"id":"free-tier"},"allowedTiers":[{"id":"free-tier"}],"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION","tierId":"g1-ultra-tier"}]}`,
			want:   nil,
		},
		{
			name:   "unused ultra tier ineligible while pro tier is allowed",
			status: 200,
			body:   `{"currentTier":{"id":"free-tier"},"paidTier":{"id":"g1-pro-tier"},"allowedTiers":[{"id":"free-tier"},{"id":"g1-pro-tier"}],"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION","tierId":"g1-ultra-tier"}]}`,
			want:   nil,
		},
		{
			name:   "unscoped ineligible entry ignored when allowedTiers is non-empty",
			status: 200,
			body:   `{"currentTier":{"id":"free-tier"},"allowedTiers":[{"id":"free-tier"}],"ineligibleTiers":[{"reasonCode":"UNSUPPORTED_LOCATION"}]}`,
			want:   nil,
		},
		{
			name:   "other ineligible reason ignored",
			status: 200,
			body:   `{"ineligibleTiers":[{"reasonCode":"OTHER"}]}`,
			want:   nil,
		},
		{
			name:   "403 location message",
			status: 403,
			body:   `{"error":{"message":"Your location is not eligible for this service at this time."}}`,
			want:   ErrLocation,
		},
		{
			name:   "403 structured UNSUPPORTED_LOCATION",
			status: 403,
			body:   `{"error":{"details":[{"reason":"UNSUPPORTED_LOCATION"}]}}`,
			want:   ErrLocation,
		},
		{
			name:   "403 generic IAM denial stays ErrForbidden",
			status: 403,
			body:   `{"error":{"details":[{"reason":"IAM_PERMISSION_DENIED"}]}}`,
			want:   ErrForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			c := Client{Endpoint: server.URL + "/v1internal", HTTPClient: server.Client()}
			_, _, err := c.loadCodeAssist(context.Background(), "fake", nil)
			if err != tc.want {
				t.Errorf("%s: got %v, want %v", tc.body, err, tc.want)
			}
		})
	}
}

func TestFetchAndFetchFullClearPlanOnSummaryLocation403(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"},"allowedTiers":[{"id":"g1-pro-tier"}]}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"details":[{"reason":"UNSUPPORTED_LOCATION"}]}}`)
		default:
			t.Errorf("unexpected follow-up request %s after location 403", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := &Client{
		Endpoint:   server.URL + "/v1internal",
		HTTPClient: server.Client(),
		Now:        func() time.Time { return usageTestNow },
	}
	token := usageTestToken(usageTestNow.Add(time.Hour))

	snap, err := client.Fetch(context.Background(), "acct_1", token)
	if !errors.Is(err, ErrLocation) {
		t.Fatalf("Fetch err = %v, want ErrLocation", err)
	}
	if snap.Plan != "" || snap.FiveHour != nil || snap.Weekly != nil {
		t.Fatalf("Fetch leaked snapshot on ErrLocation: %+v", snap)
	}

	full, err := client.FetchFull(context.Background(), "acct_1", token)
	if !errors.Is(err, ErrLocation) {
		t.Fatalf("FetchFull err = %v, want ErrLocation", err)
	}
	if full.Snapshot.Plan != "" || full.Detail.Buckets != nil || full.Groups.Groups != nil {
		t.Fatalf("FetchFull leaked data on ErrLocation: %+v", full)
	}
}

type scriptedProvider struct {
	snap Snapshot
	err  error
}

func (p *scriptedProvider) Fetch(context.Context, string, *agy.TokenFile) (Snapshot, error) {
	return p.snap, p.err
}

type scriptedFullProvider struct {
	full Full
	err  error
}

func (p *scriptedFullProvider) FetchFull(context.Context, string, *agy.TokenFile) (Full, error) {
	return p.full, p.err
}

func TestCacheAndFullCacheEvictOnLocationBlock(t *testing.T) {
	now := usageTestNow
	healthy := Snapshot{
		Plan:     "Pro",
		FiveHour: &Window{RemainingPercent: 80},
	}

	t.Run("Cache", func(t *testing.T) {
		provider := &scriptedProvider{snap: healthy}
		cache := &Cache{Provider: provider, TTL: time.Minute, Now: func() time.Time { return now }}

		first, err := cache.Fetch(context.Background(), "acct_1", nil)
		if err != nil || first.Plan != "Pro" {
			t.Fatalf("first fetch = %+v, err = %v", first, err)
		}

		now = now.Add(2 * time.Minute)
		provider.snap = Snapshot{Plan: "Pro"}
		provider.err = ErrLocation
		blocked, err := cache.Fetch(context.Background(), "acct_1", nil)
		if !errors.Is(err, ErrLocation) {
			t.Fatalf("blocked err = %v, want ErrLocation", err)
		}
		if blocked.Plan != "" || blocked.FiveHour != nil || blocked.Stale {
			t.Fatalf("expected empty non-stale snapshot on ErrLocation, got %+v", blocked)
		}

		provider.snap = Snapshot{}
		provider.err = ErrNetwork
		after, err := cache.Fetch(context.Background(), "acct_1", nil)
		if !errors.Is(err, ErrNetwork) {
			t.Fatalf("after err = %v, want ErrNetwork", err)
		}
		if after.Plan != "" || after.FiveHour != nil || after.Stale {
			t.Fatalf("expected evicted cache entry not to resurrect stale data, got %+v", after)
		}
	})

	t.Run("FullCache", func(t *testing.T) {
		now = usageTestNow
		provider := &scriptedFullProvider{
			full: Full{
				Snapshot: healthy,
				Groups: Groups{Groups: []Group{{
					Name:    "Gemini Models",
					Buckets: []GroupBucket{{ID: "g-5h", Window: "5h", RemainingPercent: 80}},
				}}},
			},
		}
		cache := &FullCache{Provider: provider, TTL: time.Minute, Now: func() time.Time { return now }}

		first, err := cache.FetchFull(context.Background(), "acct_1", nil)
		if err != nil || first.Snapshot.Plan != "Pro" {
			t.Fatalf("first fetch = %+v, err = %v", first, err)
		}

		now = now.Add(2 * time.Minute)
		provider.full = Full{Snapshot: healthy}
		provider.err = ErrLocation
		blocked, err := cache.FetchFull(context.Background(), "acct_1", nil)
		if !errors.Is(err, ErrLocation) {
			t.Fatalf("blocked err = %v, want ErrLocation", err)
		}
		if blocked.Snapshot.Plan != "" || blocked.Snapshot.FiveHour != nil || blocked.Snapshot.Stale || len(blocked.Groups.Groups) != 0 {
			t.Fatalf("expected empty Full on ErrLocation, got %+v", blocked)
		}

		provider.full = Full{}
		provider.err = ErrNetwork
		after, err := cache.FetchFull(context.Background(), "acct_1", nil)
		if !errors.Is(err, ErrNetwork) {
			t.Fatalf("after err = %v, want ErrNetwork", err)
		}
		if after.Snapshot.Plan != "" || after.Snapshot.Stale || len(after.Groups.Groups) != 0 {
			t.Fatalf("expected evicted FullCache entry not to resurrect stale data, got %+v", after)
		}
	})

	t.Run("FullCachePartialErrLocation", func(t *testing.T) {
		now = usageTestNow
		provider := &scriptedFullProvider{full: Full{Snapshot: healthy}}
		cache := &FullCache{Provider: provider, TTL: time.Minute, Now: func() time.Time { return now }}
		if _, err := cache.FetchFull(context.Background(), "acct_1", nil); err != nil {
			t.Fatal(err)
		}

		now = now.Add(2 * time.Minute)
		provider.full = Full{Snapshot: healthy, Err: ErrLocation}
		provider.err = nil
		blocked, err := cache.FetchFull(context.Background(), "acct_1", nil)
		if err != nil || !errors.Is(blocked.Err, ErrLocation) {
			t.Fatalf("blocked = %+v, err = %v", blocked, err)
		}
		if blocked.Snapshot.Plan != "" || blocked.Snapshot.FiveHour != nil {
			t.Fatalf("expected empty snapshot on partial ErrLocation, got %+v", blocked)
		}

		provider.full = Full{}
		provider.err = ErrNetwork
		after, err := cache.FetchFull(context.Background(), "acct_1", nil)
		if !errors.Is(err, ErrNetwork) || after.Snapshot.Stale || after.Snapshot.Plan != "" {
			t.Fatalf("expected evicted cache entry, got %+v err=%v", after, err)
		}
	})
}
