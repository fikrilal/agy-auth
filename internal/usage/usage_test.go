package usage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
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
