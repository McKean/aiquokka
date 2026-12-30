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
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		if got := r.Header.Get("Authorization"); got != "token tok" {
			t.Errorf("Authorization = %q", got)
		}
		return http.StatusOK, `{"copilot_plan":"individual","quota_reset_date_utc":"2026-11-01T00:00:00Z","quota_snapshots":{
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
		extra   string
	}{
		{"multiple keys", "github.com", "https://github.com:octocat", `,"https://github.com:octocat:github":{"token":"other"}`},
		{"hostname", "github.com", "https://github.com:octocat", ""},
		{"hostname with github suffix", "github.com", "https://github.com:octocat:github", ""},
		{"full host with github suffix", "https://github.com", "https://github.com:octocat:github", ""},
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
				`{"lastLoggedInUser":{"host":"` + tt.host + `","login":"octocat"},"authTokens":{"` + tt.authKey + `":{"token":"cli-token"}` + tt.extra + `}}`
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}

			for range 20 {
				app, err := getToken()
				if err != nil {
					t.Fatal(err)
				}
				if app.OAuthToken != "cli-token" || app.User != "octocat" {
					t.Fatalf("wrong CLI token for %q", app.User)
				}
			}
		})
	}
}

func TestGetTokenDeterministicAndEnvelopeValidationAndClamp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", "github-copilot")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	apps := `{
		"github.com:z":{"user":"zeta","oauth_token":"tok-z"},
		"github.com:a":{"user":"alpha","oauth_token":"tok-a"},
		"github.com:m":{"user":"mid","oauth_token":"tok-m"}
	}`
	if err := os.WriteFile(filepath.Join(dir, "apps.json"), []byte(apps), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		app, err := getToken()
		if err != nil {
			t.Fatal(err)
		}
		if app.User != "alpha" || app.OAuthToken != "tok-a" {
			t.Fatalf("getToken() = %+v, want sorted first key alpha", app)
		}
	}

	for _, body := range []string{`{}`, `{"quota_snapshots":{"chat":{}}}`, `{"quota_snapshots":{"chat":{"percent_remaining":null}}}`} {
		httpxtest.Stub(t, func(*http.Request) (int, string) {
			return http.StatusOK, body
		})
		if _, err := Fetch(context.Background()); err == nil {
			t.Errorf("Fetch succeeded on %s, want error", body)
		}
	}

	// Out-of-range percent_remaining clamps used_percent to [0, 100].
	httpxtest.Stub(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{"quota_snapshots":{
			"premium_interactions":{"percent_remaining":130},
			"chat":{"percent_remaining":-20},"completions":{"percent_remaining":0}
		}}`
	})
	report, err := Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 3 || *report.Windows[0].UsedPercent != 0 || *report.Windows[1].UsedPercent != 100 || *report.Windows[2].UsedPercent != 100 {
		t.Fatalf("clamped windows = %+v, want 0, 100 and 100", report.Windows)
	}
}
