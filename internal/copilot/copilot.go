package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/usage"
)

// appData is one entry of apps.json / hosts.json. User is the GitHub login the
// token belongs to.
type appData struct {
	User       string `json:"user"`
	OAuthToken string `json:"oauth_token"`
}

type quotaSnapshot struct {
	PercentRemaining *float64 `json:"percent_remaining"`
}

type copilotResponse struct {
	CopilotPlan       string `json:"copilot_plan"`
	QuotaResetDateUTC string `json:"quota_reset_date_utc"`
	QuotaSnapshots    struct {
		PremiumInteractions *quotaSnapshot `json:"premium_interactions"`
		Chat                *quotaSnapshot `json:"chat"`
		Completions         *quotaSnapshot `json:"completions"`
	} `json:"quota_snapshots"`
}

func getToken() (appData, error) {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".config", "github-copilot", "apps.json"))
		paths = append(paths, filepath.Join(home, ".config", "github-copilot", "hosts.json"))
	}
	if configDir, err := os.UserConfigDir(); err == nil {
		paths = append(paths, filepath.Join(configDir, "github-copilot", "apps.json"))
		paths = append(paths, filepath.Join(configDir, "github-copilot", "hosts.json"))
	}

	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var apps map[string]appData
		if err := json.Unmarshal(b, &apps); err != nil {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(apps)) {
			app := apps[key]
			if app.OAuthToken != "" {
				return app, nil
			}
		}
	}

	copilotHome := os.Getenv("COPILOT_HOME")
	if copilotHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			copilotHome = filepath.Join(home, ".copilot")
		}
	}
	if copilotHome != "" {
		b, err := os.ReadFile(filepath.Join(copilotHome, "config.json"))
		if err == nil {
			var config struct {
				LastLoggedInUser struct {
					Host  string `json:"host"`
					Login string `json:"login"`
				} `json:"lastLoggedInUser"`
				AuthTokens map[string]struct {
					Token string `json:"token"`
				} `json:"authTokens"`
			}

			lines := []byte{}
			for _, line := range bytes.Split(b, []byte("\n")) {
				if bytes.HasPrefix(line, []byte("//")) {
					continue
				}
				lines = append(lines, line...)
				lines = append(lines, '\n')
			}
			if err := json.Unmarshal(lines, &config); err == nil {
				host := config.LastLoggedInUser.Host
				login := config.LastLoggedInUser.Login
				if login != "" {
					hostname := strings.TrimSuffix(strings.TrimPrefix(host, "https://"), "/")
					hostname = strings.TrimSuffix(strings.TrimPrefix(hostname, "http://"), "/")
					for _, key := range slices.Sorted(maps.Keys(config.AuthTokens)) {
						entry := config.AuthTokens[key]
						if entry.Token != "" && (key == fmt.Sprintf("https://%s:%s", host, login) ||
							key == fmt.Sprintf("https://%s", host)+":"+login ||
							key == host+":"+login ||
							key == fmt.Sprintf("https://%s:%s", hostname, login) ||
							key == fmt.Sprintf("https://%s:%s:github", hostname, login)) {
							return appData{User: login, OAuthToken: entry.Token}, nil
						}
					}
				}
			}
		}
	}
	return appData{}, usage.NotConfigured("no Copilot credentials found in ~/.config/github-copilot/ or ~/.copilot/ (try signing in with your IDE or Copilot CLI)")
}

// Fetch reads local Copilot credentials and returns the current usage.
func Fetch(ctx context.Context) (*usage.Report, error) {
	app, err := getToken()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/copilot_internal/user", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "token "+app.OAuthToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Editor-Version", "vscode/1.96.2")
	req.Header.Set("Editor-Plugin-Version", "copilot-chat/0.26.7")
	req.Header.Set("User-Agent", "GitHubCopilotChat/0.26.7")
	req.Header.Set("X-Github-Api-Version", "2025-04-01")

	resp, err := httpx.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: %s", resp.Status, string(body))
	}
	var out copilotResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decoding usage: %w", err)
	}

	report := &usage.Report{Provider: "Copilot", Plan: out.CopilotPlan, Account: usage.NewAccount(app.User, "")}

	var resetsAt time.Time
	var duration time.Duration
	if out.QuotaResetDateUTC != "" {
		if t, err := time.Parse(time.RFC3339, out.QuotaResetDateUTC); err == nil {
			resetsAt = t
			// Copilot windows are monthly. Approximate the start as exactly one month prior.
			start := t.AddDate(0, -1, 0)
			duration = t.Sub(start)
		}
	}

	// Each ID is the snapshot's own key in quota_snapshots.
	addWindow := func(id, label string, snap *quotaSnapshot) {
		if snap != nil && snap.PercentRemaining != nil {
			used := usage.ClampPercent(100.0 - *snap.PercentRemaining)
			report.Windows = append(report.Windows, usage.Window{
				ID:          id,
				Label:       label,
				UsedPercent: &used,
				ResetsAt:    resetsAt,
				Duration:    duration,
			})
		}
	}

	addWindow("premium_interactions", "Premium", out.QuotaSnapshots.PremiumInteractions)
	addWindow("chat", "Chat", out.QuotaSnapshots.Chat)
	addWindow("completions", "Completions", out.QuotaSnapshots.Completions)

	if len(report.Windows) == 0 {
		return nil, fmt.Errorf("Copilot usage response contained no quota snapshots")
	}
	return report, nil
}
