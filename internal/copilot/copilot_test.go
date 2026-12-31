package copilot

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/McKean/aiquokka/internal/httpx/httpxtest"
)

func TestFetchWindowIDsAndAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", "github-copilot")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	apps := `{"github.com:Iv1.x":{"user":"octocat","oauth_token":"tok","githubAppId":"Iv1.x"}}`
	if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(apps), 0o600); err != nil {
		t.Fatal(err)
	}
	sku := "monthly_subscriber_quota"
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		if got := r.Header.Get("Authorization"); got != "token tok" {
			t.Errorf("Authorization = %q", got)
		}
		return http.StatusOK, `{"copilot_plan":"individual","access_type_sku":"` + sku + `","quota_reset_date_utc":"2026-11-01T00:00:00Z","quota_snapshots":{
			"premium_interactions":{"percent_remaining":75},"chat":{"percent_remaining":100}}}`
	})

	report, err := Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 2 || report.Windows[0].ID != "premium_interactions" || report.Windows[1].ID != "chat" {
		t.Fatalf("windows = %+v", report.Windows)
	}
	if report.Windows[0].Label != "Premium" || report.Windows[0].Duration <= 0 {
		t.Fatalf("premium window = %+v", report.Windows[0])
	}
	if a := report.Account; a == nil || a.ID != "octocat" || a.Email != "" {
		t.Fatalf("account = %+v", a)
	}
	if report.Plan != "individual" {
		t.Fatalf("plan = %q, want copilot_plan", report.Plan)
	}

	// A Free or Student login reports "individual" too: its SKU names it.
	for _, sku = range []string{"free_limited_copilot", "free_educational_quota"} {
		report, err := Fetch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if report.Plan != sku {
			t.Fatalf("plan = %q, want the SKU %q", report.Plan, sku)
		}
	}
}

func TestFetchRedactsCopilotCLIError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("COPILOT_HOME", dir)
	config := `{"lastLoggedInUser":{"host":"github.com","login":"octocat"},"authTokens":{"https://github.com:octocat":{"token":"cli-token"}}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		if r.Header.Get("Authorization") != "token cli-token" {
			t.Fatal("missing CLI token")
		}
		return http.StatusUnauthorized, "cli-token"
	})
	_, err := Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "cli-token") {
		t.Fatal("expected a redacted Copilot HTTP 401")
	}
}

func TestGetTokenFromCopilotCLI(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		authKey string
	}{
		{"hostname", "github.com", "https://github.com:octocat"},
		{"hostname with github suffix", "github.com", "https://github.com:octocat:github"},
		{"full host with github suffix", "https://github.com", "https://github.com:octocat:github"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("COPILOT_HOME", "")

			dir := filepath.Join(home, ".copilot")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			config := "// Copilot CLI config\n// Do not edit\n" +
				`{"lastLoggedInUser":{"host":"` + tt.host + `","login":"octocat"},"authTokens":{"` + tt.authKey + `":{"token":"cli-token"}}}`
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}

			app, err := getToken()
			if err != nil {
				t.Fatal(err)
			}
			if app.OAuthToken != "cli-token" || app.User != "octocat" {
				t.Fatalf("token = %+v", app)
			}
		})
	}
}
