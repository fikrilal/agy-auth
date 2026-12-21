package usage

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
)

const DefaultTTL = 60 * time.Second

var (
	ErrMissingAuth     = errors.New("missing credential")
	ErrAuth            = errors.New("authentication failed")
	ErrTimeout         = errors.New("quota request timed out")
	ErrInvalidResponse = errors.New("invalid quota response")
	ErrUnavailable     = errors.New("quota provider unavailable")
)

type Window struct {
	RemainingPercent int        `json:"remaining_percent"`
	ResetsAt         *time.Time `json:"resets_at,omitempty"`
	Group            string     `json:"group,omitempty"`
}

func (s Snapshot) LimitGroup() string {
	switch {
	case s.FiveHour == nil && s.Weekly == nil:
		return ""
	case s.FiveHour == nil:
		return s.Weekly.Group
	case s.Weekly == nil:
		return s.FiveHour.Group
	case s.Weekly.RemainingPercent < s.FiveHour.RemainingPercent:
		return s.Weekly.Group
	case s.FiveHour.RemainingPercent < s.Weekly.RemainingPercent:
		return s.FiveHour.Group
	case s.FiveHour.Group != "":
		return s.FiveHour.Group
	default:
		return s.Weekly.Group
	}
}

type Snapshot struct {
	Plan      string    `json:"-"`
	FiveHour  *Window   `json:"five_hour,omitempty"`
	Weekly    *Window   `json:"weekly,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Stale     bool      `json:"stale,omitempty"`
}

type Provider interface {
	Fetch(ctx context.Context, key string, token *agy.TokenFile) (Snapshot, error)
}

type Model struct {
	ModelID          string     `json:"model_id"`
	RemainingPercent int        `json:"remaining_percent"`
	ResetsAt         *time.Time `json:"resets_at,omitempty"`
	TokenType        string     `json:"token_type,omitempty"`
}

type Detail struct {
	Plan      string    `json:"-"`
	Buckets   []Model   `json:"buckets"`
	UpdatedAt time.Time `json:"updated_at"`
	Stale     bool      `json:"stale,omitempty"`
}

func (d Detail) Lowest() *Model {
	if len(d.Buckets) == 0 {
		return nil
	}
	best := 0
	for i := 1; i < len(d.Buckets); i++ {
		if d.Buckets[i].RemainingPercent < d.Buckets[best].RemainingPercent {
			best = i
			continue
		}
		if d.Buckets[i].RemainingPercent == d.Buckets[best].RemainingPercent && d.Buckets[i].ResetsAt != nil {
			if d.Buckets[best].ResetsAt == nil || d.Buckets[i].ResetsAt.Before(*d.Buckets[best].ResetsAt) {
				best = i
			}
		}
	}
	return &d.Buckets[best]
}

func (d Detail) Exhausted() bool {
	for _, bucket := range d.Buckets {
		if bucket.RemainingPercent <= 0 {
			return true
		}
	}
	return false
}

type Full struct {
	Snapshot Snapshot
	Detail   Detail
	Groups   Groups
	Err      error
}

type FullProvider interface {
	FetchFull(ctx context.Context, key string, token *agy.TokenFile) (Full, error)
}

type Client struct {
	Now func() time.Time
}

func (c *Client) Fetch(ctx context.Context, key string, token *agy.TokenFile) (Snapshot, error) {
	full, err := c.FetchFull(ctx, key, token)
	return full.Snapshot, err
}

func (c *Client) FetchFull(ctx context.Context, _ string, token *agy.TokenFile) (Full, error) {
	groups, err := c.FetchGroups(ctx, token)
	return Full{Snapshot: nativeSnapshot(groups, token), Groups: groups}, err
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func ShortError(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, ErrMissingAuth):
		return "missing_auth"
	case errors.Is(err, ErrAuth):
		return "auth"
	case errors.Is(err, ErrTimeout):
		return "timeout"
	case errors.Is(err, ErrInvalidResponse):
		return "invalid_response"
	default:
		return "unavailable"
	}
}

type Cache struct {
	Provider Provider
	TTL      time.Duration
	Now      func() time.Time

	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	Snapshot Snapshot
	Fetched  time.Time
}

func NewCache(provider Provider) *Cache {
	return &Cache{Provider: provider, TTL: DefaultTTL, Now: time.Now}
}

func (c *Cache) Fetch(ctx context.Context, key string, token *agy.TokenFile) (Snapshot, error) {
	if c == nil || c.Provider == nil {
		return Snapshot{}, ErrUnavailable
	}
	if key == "" {
		return c.Provider.Fetch(ctx, key, token)
	}
	now := c.now()
	c.mu.Lock()
	entry, found := c.entries[key]
	c.mu.Unlock()
	if found && now.Sub(entry.Fetched) < c.ttl() {
		return entry.Snapshot, nil
	}

	snapshot, err := c.Provider.Fetch(ctx, key, token)
	if err != nil {
		if found {
			entry.Snapshot.Stale = true
			return entry.Snapshot, err
		}
		return snapshot, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[key] = cacheEntry{Snapshot: snapshot, Fetched: now}
	c.mu.Unlock()
	return snapshot, nil
}

func (c *Cache) SetTTL(ttl time.Duration) {
	c.mu.Lock()
	c.TTL = ttl
	c.mu.Unlock()
}

func (c *Cache) ttl() time.Duration {
	c.mu.Lock()
	ttl := c.TTL
	c.mu.Unlock()
	if ttl > 0 {
		return ttl
	}
	return DefaultTTL
}

func (c *Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

type FullCache struct {
	Provider FullProvider
	TTL      time.Duration
	Now      func() time.Time

	mu      sync.Mutex
	entries map[string]fullCacheEntry
}

type fullCacheEntry struct {
	Full    Full
	Fetched time.Time
}

func NewFullCache(provider FullProvider) *FullCache {
	return &FullCache{Provider: provider, TTL: DefaultTTL, Now: time.Now}
}

func (c *FullCache) FetchFull(ctx context.Context, key string, token *agy.TokenFile) (Full, error) {
	if c == nil || c.Provider == nil {
		return Full{}, ErrUnavailable
	}
	if key == "" {
		return c.Provider.FetchFull(ctx, key, token)
	}
	now := c.now()
	c.mu.Lock()
	entry, found := c.entries[key]
	c.mu.Unlock()
	if found && now.Sub(entry.Fetched) < c.ttl() {
		return entry.Full, nil
	}

	full, err := c.Provider.FetchFull(ctx, key, token)
	if err != nil {
		if found {
			entry.Full.Snapshot.Stale = true
			entry.Full.Detail.Stale = true
			entry.Full.Groups.Stale = true
			return entry.Full, err
		}
		return full, err
	}
	if full.Err != nil {
		return full, nil
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]fullCacheEntry{}
	}
	c.entries[key] = fullCacheEntry{Full: full, Fetched: now}
	c.mu.Unlock()
	return full, nil
}

func (c *FullCache) SetTTL(ttl time.Duration) {
	c.mu.Lock()
	c.TTL = ttl
	c.mu.Unlock()
}

func (c *FullCache) ttl() time.Duration {
	c.mu.Lock()
	ttl := c.TTL
	c.mu.Unlock()
	if ttl > 0 {
		return ttl
	}
	return DefaultTTL
}

func (c *FullCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func percent(fraction float64) int {
	if fraction < 0 {
		fraction = 0
	}
	if fraction > 1 {
		fraction = 1
	}
	return int(math.Round(fraction * 100))
}

func bucketWindow(window, bucketID string) string {
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h", "5-hour", "five_hour", "five-hour":
		return "5h"
	case "weekly", "week":
		return "weekly"
	}
	id := strings.ToLower(bucketID)
	switch {
	case strings.Contains(id, "weekly"):
		return "weekly"
	case strings.Contains(id, "5h"), strings.Contains(id, "five"):
		return "5h"
	default:
		return ""
	}
}

func lowerWindow(current *Window, candidate Window) *Window {
	if current == nil {
		return &candidate
	}
	if candidate.RemainingPercent < current.RemainingPercent {
		return &candidate
	}
	if candidate.RemainingPercent == current.RemainingPercent && candidate.ResetsAt != nil {
		if current.ResetsAt == nil || candidate.ResetsAt.Before(*current.ResetsAt) {
			return &candidate
		}
	}
	return current
}

func parseReset(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func tierLabel(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "free-tier":
		return "Free"
	case "standard-tier":
		return "Standard"
	case "g1-pro-tier":
		return "Pro"
	case "g1-ultra-tier":
		return "Ultra"
	default:
		return ""
	}
}
