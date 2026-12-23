package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fikrilal/agy-auth/internal/agy"
)

const (
	nativeCommandTimeout = 20 * time.Second
	nativeWaitDelay      = 2 * time.Second
)

// fetchNativeGroups lets agy handle unified token refresh and quota routing.
// Use one private home per lookup rather than switching the live credential.
func (c *Client) fetchNativeGroups(ctx context.Context, token *agy.TokenFile) (Groups, error) {
	if token.Email() == "" {
		return Groups{}, ErrMissingAuth
	}
	if ctx.Err() != nil {
		return Groups{}, ErrTimeout
	}
	binary := strings.TrimSpace(os.Getenv("AGY_AUTH_AGY_PATH"))
	if binary == "" {
		binary = "agy"
	}
	resolved, err := exec.LookPath(binary)
	if err != nil {
		return Groups{}, ErrUnavailable
	}
	binary, err = filepath.Abs(resolved)
	if err != nil {
		return Groups{}, ErrUnavailable
	}
	home, err := os.MkdirTemp("", "agy-auth-quota-*")
	if err != nil {
		return Groups{}, ErrUnavailable
	}
	defer os.RemoveAll(home)
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cliDir, 0o700); err != nil {
		return Groups{}, ErrUnavailable
	}
	raw, err := token.NativeCredential()
	if err != nil {
		return Groups{}, ErrInvalidResponse
	}
	if err := os.WriteFile(filepath.Join(cliDir, agy.UnifiedTokenFileName), raw, 0o600); err != nil {
		return Groups{}, ErrUnavailable
	}
	if err := os.WriteFile(filepath.Join(cliDir, agy.FileUnifiedSessionFileName), nil, 0o600); err != nil {
		return Groups{}, ErrUnavailable
	}
	// Also stage the normal-mode unified session marker inside the ephemeral
	// temp home so intermediate slotted agy builds that ignore
	// AGY_CLI_FORCE_FILE_TOKEN_STORAGE still resolve the unified slot.
	if err := os.WriteFile(filepath.Join(home, ".gemini", agy.UnifiedSessionFileName), nil, 0o600); err != nil {
		return Groups{}, ErrUnavailable
	}
	// Keep the legacy file path populated as a fallback for older pre-slotted
	// agy builds that ignore AGY_CLI_FORCE_FILE_TOKEN_STORAGE and -unified files.
	if err := os.WriteFile(filepath.Join(cliDir, agy.LegacyTokenFileName), raw, 0o600); err != nil {
		return Groups{}, ErrUnavailable
	}
	if err := agy.SyncSettings(filepath.Join(cliDir, "settings.json"), token.AuthMethod, token.ProjectID, token.Region); err != nil {
		return Groups{}, ErrUnavailable
	}

	identity, err := runNativeUsageCommand(ctx, binary, home, "login", "--status")
	if err != nil {
		return Groups{}, err
	}
	if !nativeIdentityMatches(string(identity), token.Email()) {
		return Groups{}, ErrAuth
	}
	payload, err := runNativeUsageCommand(ctx, binary, home, "usage", "--json")
	if err != nil {
		return Groups{}, err
	}
	groups, err := parseNativeGroups(payload)
	if err != nil {
		return Groups{}, err
	}
	groups.UpdatedAt = c.now().UTC()
	return groups, nil
}

func runNativeUsageCommand(ctx context.Context, binary, home string, args ...string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, nativeCommandTimeout)
		defer cancel()
	}
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = home
	command.WaitDelay = nativeWaitDelay
	command.Env = isolatedNativeEnv(os.Environ(), home)
	var out nativeOutput
	command.Stdout = &out
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ErrTimeout
		}
		if out.overflow {
			return nil, ErrInvalidResponse
		}
		return nil, ErrUnavailable
	}
	return out.buffer.Bytes(), nil
}

func isolatedNativeEnv(base []string, home string) []string {
	return agy.IsolatedAgyEnv(base, home, true)
}

type nativeOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *nativeOutput) Write(p []byte) (int, error) {
	if len(p) > maxResponseBytes-b.buffer.Len() {
		b.overflow = true
		return 0, errors.New("agy response too large")
	}
	return b.buffer.Write(p)
}

func nativeIdentityMatches(output, email string) bool {
	email = strings.TrimSpace(email)
	if email == "" {
		return false
	}
	for _, line := range strings.Split(output, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Signed in as")
		if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		identity := strings.Trim(fields[0], "<>.,;:)")
		if strings.EqualFold(identity, email) {
			return true
		}
	}
	return false
}

func parseNativeGroups(payload []byte) (Groups, error) {
	var result struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Description string `json:"description"`
				Groups      []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Buckets     []struct {
						GroupBucket
						Fraction *float64 `json:"remaining_fraction"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		return Groups{}, ErrInvalidResponse
	}
	if result.Status != "SUCCESS" || result.Command.Name != "usage" {
		return Groups{}, ErrUnavailable
	}
	data := result.Command.Data
	groups := Groups{Description: data.Description, Groups: []Group{}}
	for _, source := range data.Groups {
		group := Group{Name: source.Name, Description: source.Description, Buckets: []GroupBucket{}}
		for _, item := range source.Buckets {
			if item.Fraction == nil || bucketWindow(item.Window, item.ID) == "" {
				continue
			}
			bucket := item.GroupBucket
			bucket.Window = bucketWindow(bucket.Window, bucket.ID)
			bucket.RemainingFraction = *item.Fraction
			bucket.RemainingPercent = percent(*item.Fraction)
			group.Buckets = append(group.Buckets, bucket)
		}
		if len(group.Buckets) > 0 {
			groups.Groups = append(groups.Groups, group)
		}
	}
	if len(groups.Groups) == 0 {
		return Groups{}, ErrUnavailable
	}
	return groups, nil
}

func nativeSnapshot(groups Groups, token *agy.TokenFile) Snapshot {
	plan := ""
	if token != nil {
		plan = tierLabel(token.UserTier)
		if plan == "" {
			plan = strings.TrimPrefix(strings.TrimSpace(token.TierDisplayName), "Google AI ")
		}
		if plan == "" {
			plan = strings.TrimSpace(token.UserTier)
		}
		isGCP := strings.EqualFold(strings.TrimSpace(token.AuthMethod), agy.AuthMethodGCP) && strings.TrimSpace(token.ProjectID) != ""
		if isGCP && (plan == "" || strings.EqualFold(plan, "Free")) {
			plan = "PayGo"
		}
	}
	snapshot := Snapshot{Plan: plan, UpdatedAt: groups.UpdatedAt}
	for _, group := range groups.Groups {
		for _, bucket := range group.Buckets {
			candidate := Window{RemainingPercent: bucket.RemainingPercent, Group: group.Name}
			if reset, ok := bucket.ResetAt(); ok {
				candidate.ResetsAt = &reset
			}
			switch bucket.Window {
			case "5h":
				snapshot.FiveHour = lowerWindow(snapshot.FiveHour, candidate)
			case "weekly":
				snapshot.Weekly = lowerWindow(snapshot.Weekly, candidate)
			}
		}
	}
	return snapshot
}
