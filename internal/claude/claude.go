package claude

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/usage"
)

// usageEndpoint is Claude Code's undocumented subscription-usage endpoint.
const usageEndpoint = "https://api.anthropic.com/api/oauth/usage"

// userAgent must be a claude-code/<ver> string or the endpoint drops the
// request into an aggressively rate-limited bucket (429s).
const userAgent = "claude-code/2.0.32"

const week = 7 * 24 * time.Hour

// usageResponse is the endpoint's payload. Every window we render comes from
// `limits`: the top-level five_hour and seven_day objects restate its first
// two entries, and Fable's cap appears nowhere else.
type usageResponse struct {
	Limits []limit `json:"limits"`
}

// limit is one entry of the `limits` array.
type limit struct {
	Kind     string   `json:"kind"`
	Percent  *float64 `json:"percent"`
	ResetsAt string   `json:"resets_at"`
}

// Fetch reads local credentials (refreshing the token if expiring within 60s
// or once on a 401) and returns the current Claude subscription usage.
func Fetch(ctx context.Context) (*usage.Report, error) {
	creds, err := loadCredentials(ctx)
	if err != nil {
		return nil, err
	}
	refreshed := false
	if creds.expired(time.Now()) {
		if err := refresh(ctx, creds); err != nil {
			return nil, err
		}
		refreshed = true
	}

	var resp usageResponse
	status, err := doUsage(ctx, creds.AccessToken, &resp)
	if err != nil && status == http.StatusUnauthorized && !refreshed && creds.RefreshToken != "" {
		if rerr := refresh(ctx, creds); rerr != nil {
			if errors.Is(rerr, usage.ErrNoRefresh) {
				return nil, rerr
			}
			return nil, fmt.Errorf("token expired and refresh failed: %w", rerr)
		}
		refreshed = true
		_, err = doUsage(ctx, creds.AccessToken, &resp)
	}
	if err != nil {
		return nil, err
	}

	report := &usage.Report{
		Provider: "Claude",
		Plan:     plan(creds),
		Account:  loadAccount(),
	}
	for _, w := range []*usage.Window{
		resp.window("session", "5h", 5*time.Hour),
		resp.window("weekly_all", "Weekly", week),
		resp.window("weekly_scoped", "Weekly Fable", week),
	} {
		if w != nil {
			report.Windows = append(report.Windows, *w)
		}
	}
	if len(report.Windows) == 0 {
		return nil, fmt.Errorf("Claude usage response contained no recognized quota windows")
	}
	return report, nil
}

func doUsage(ctx context.Context, accessToken string, out *usageResponse) (int, error) {
	return httpx.DoJSON(ctx, http.MethodGet, usageEndpoint, nil, out, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+accessToken)
		r.Header.Set("anthropic-beta", "oauth-2025-04-20")
		r.Header.Set("User-Agent", userAgent)
		r.Header.Set("Accept", "application/json")
	})
}

func plan(o *oauth) string {
	switch {
	case o.SubscriptionType != "" && o.RateLimitTier != "":
		return o.SubscriptionType + "/" + o.RateLimitTier
	case o.SubscriptionType != "":
		return o.SubscriptionType
	case o.RateLimitTier != "":
		return o.RateLimitTier
	}
	return ""
}

// window converts the limit of the given kind into the shared model, or nil
// when the account does not have that limit.
func (resp *usageResponse) window(kind, label string, d time.Duration) *usage.Window {
	for _, l := range resp.Limits {
		if l.Kind != kind || l.Percent == nil || math.IsNaN(*l.Percent) || math.IsInf(*l.Percent, 0) {
			continue
		}
		pct := usage.ClampPercent(*l.Percent)
		// The endpoint's own kind is the ID: it outlives a reworded label.
		out := usage.Window{ID: kind, Label: label, UsedPercent: &pct, Duration: d}
		if kind == "weekly_scoped" {
			// The endpoint names no model; the scoped window counts for
			// Fable alone.
			out.Model = "Fable"
		}
		if t, err := time.Parse(time.RFC3339, l.ResetsAt); err == nil {
			out.ResetsAt = t
		}
		return &out
	}
	return nil
}
