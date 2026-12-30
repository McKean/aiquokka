package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/McKean/aiquokka/internal/httpx/httpxtest"
	"github.com/McKean/aiquokka/internal/usage"
)

// writeHome puts files under a temporary HOME and keeps the Keychain out.
func writeHome(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for name, body := range files {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	original := readKeychainCredentials
	t.Cleanup(func() { readKeychainCredentials = original })
	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		return nil, nil, errKeychainCredentialsNotFound
	}
	return home
}

func TestFetchWithoutRefreshLeavesExpiredTokenAlone(t *testing.T) {
	stored := `{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-refresh","expiresAt":1}}`
	home := writeHome(t, map[string]string{".claude/.credentials.json": stored})
	httpxtest.Refuse(t)

	_, err := Fetch(usage.WithoutRefresh(context.Background()))
	if !errors.Is(err, usage.ErrNoRefresh) {
		t.Fatalf("err = %v, want ErrNoRefresh", err)
	}
	after, readErr := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(after, []byte(stored)) {
		t.Fatalf("stored login was rewritten:\n%s", after)
	}
}

// An expired Keychain credential is never refreshed — including when found
// without a matching account name: with or without --no-refresh the fetch ends
// without spending a token request and without writing the Keychain.
func TestFetchExpiredKeychainCredentialIsNotRefreshed(t *testing.T) {
	writeHome(t, nil)
	originalUpdate := updateKeychainItem
	t.Cleanup(func() { updateKeychainItem = originalUpdate })
	writes := 0
	updateKeychainItem = func(context.Context, []byte, []byte) error {
		writes++
		return nil
	}
	httpxtest.Refuse(t)

	for _, item := range [][]byte{[]byte("item"), []byte("")} {
		original := readKeychainCredentials
		readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
			return []byte(`{"accessToken":"keychain-token","refreshToken":"keychain-refresh","expiresAt":1}`), item, nil
		}
		for _, ctx := range []context.Context{context.Background(), usage.WithoutRefresh(context.Background())} {
			_, err := Fetch(ctx)
			if !errors.Is(err, usage.ErrNoRefresh) {
				readKeychainCredentials = original
				t.Fatalf("item=%q: err = %v, want ErrNoRefresh", item, err)
			}
		}
		readKeychainCredentials = original
	}
	if writes != 0 {
		t.Fatalf("Keychain writes = %d, want 0", writes)
	}
}

func TestLoadAccount(t *testing.T) {
	writeHome(t, map[string]string{
		".claude.json": `{"oauthAccount":{"accountUuid":"uuid-1","emailAddress":"a@example.com","organizationName":"x"},"other":1}`,
	})
	got := loadAccount()
	if got == nil || got.ID != "uuid-1" || got.Email != "a@example.com" {
		t.Fatalf("loadAccount() = %+v", got)
	}
}

func TestLoadAccountMissing(t *testing.T) {
	writeHome(t, nil)
	if got := loadAccount(); got != nil {
		t.Fatalf("no ~/.claude.json: loadAccount() = %+v, want nil", got)
	}
	writeHome(t, map[string]string{".claude.json": `{"numStartups":3}`})
	if got := loadAccount(); got != nil {
		t.Fatalf("no oauthAccount: loadAccount() = %+v, want nil", got)
	}
}

func TestClaudeConfigDirIsHonoured(t *testing.T) {
	home := writeHome(t, map[string]string{
		".claude/.credentials.json": `{"claudeAiOauth":{"accessToken":"home-token"}}`,
		".claude.json":              `{"oauthAccount":{"accountUuid":"home-uuid","emailAddress":"home@example.com"}}`,
	})
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"dir-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"dir-uuid","emailAddress":"dir@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	o, err := loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.AccessToken != "dir-token" {
		t.Fatalf("AccessToken = %q, want dir-token", o.AccessToken)
	}
	got := loadAccount()
	if got == nil || got.ID != "dir-uuid" || got.Email != "dir@example.com" {
		t.Fatalf("loadAccount() = %+v, want the account in CLAUDE_CONFIG_DIR", got)
	}

	t.Setenv("CLAUDE_CONFIG_DIR", "")
	o, err = loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.AccessToken != "home-token" {
		t.Fatalf("empty CLAUDE_CONFIG_DIR: AccessToken = %q, want home-token", o.AccessToken)
	}
	got = loadAccount()
	if got == nil || got.Email != "home@example.com" {
		t.Fatalf("empty CLAUDE_CONFIG_DIR: loadAccount() = %+v, want the account in %s", got, home)
	}
}

func TestFetchWithoutRefreshLeavesConfigDirTokenAlone(t *testing.T) {
	writeHome(t, nil)
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	stored := `{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-refresh","expiresAt":1}}`
	path := filepath.Join(dir, ".credentials.json")
	if err := os.WriteFile(path, []byte(stored), 0o600); err != nil {
		t.Fatal(err)
	}
	httpxtest.Refuse(t)

	_, err := Fetch(usage.WithoutRefresh(context.Background()))
	if !errors.Is(err, usage.ErrNoRefresh) {
		t.Fatalf("err = %v, want ErrNoRefresh", err)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(after, []byte(stored)) {
		t.Fatalf("stored login was rewritten:\n%s", after)
	}
}

func TestWindowIDIsTheLimitKind(t *testing.T) {
	pct := 67.0
	resp := usageResponse{Limits: []limit{{Kind: "weekly_scoped", Percent: &pct}}}
	w := resp.window("weekly_scoped", "Weekly Fable", week)
	if w == nil || w.ID != "weekly_scoped" || w.Label != "Weekly Fable" || w.Duration != week {
		t.Fatalf("window = %+v", w)
	}
	if w.Model != "Fable" {
		t.Fatalf("weekly_scoped Model = %q, want Fable", w.Model)
	}
	// The other windows count for every model, so they name none.
	for _, kind := range []string{"session", "weekly_all"} {
		shared := usageResponse{Limits: []limit{{Kind: kind, Percent: &pct}}}
		w := shared.window(kind, kind, week)
		if w == nil {
			t.Fatalf("%s window is nil", kind)
		}
		if w.Model != "" {
			t.Fatalf("%s Model = %q, want none", kind, w.Model)
		}
	}
}

func TestExpiredApplies60sMargin(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	if !(oauth{ExpiresAt: now.Add(30 * time.Second).UnixMilli()}).expired(now) {
		t.Fatal("token expiring in 30s should be treated as expired (60s margin)")
	}
	if (oauth{ExpiresAt: now.Add(90 * time.Second).UnixMilli()}).expired(now) {
		t.Fatal("token expiring in 90s should not be treated as expired")
	}
}

func TestFetchRefreshesOnceOn401AndPersistsTight0600(t *testing.T) {
	future := time.Now().Add(time.Hour).UnixMilli()
	home := writeHome(t, map[string]string{
		".claude/.credentials.json": `{"claudeAiOauth":{"accessToken":"stale","refreshToken":"old-ref","expiresAt":` + jsonInt(future) + `,"keep":"yes"}}`,
	})
	credPath := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.Chmod(credPath, 0o644); err != nil {
		t.Fatal(err)
	}

	var usageCalls, refreshCalls int
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			refreshCalls++
			return http.StatusOK, `{"access_token":"fresh","refresh_token":"new-ref","expires_in":3600}`
		}
		usageCalls++
		if usageCalls == 1 {
			if r.Header.Get("Authorization") != "Bearer stale" {
				t.Errorf("first usage auth = %q", r.Header.Get("Authorization"))
			}
			return http.StatusUnauthorized, `{"error":"unauthorized"}`
		}
		if r.Header.Get("Authorization") != "Bearer fresh" {
			t.Errorf("retry usage auth = %q", r.Header.Get("Authorization"))
		}
		return http.StatusOK, `{"limits":[{"kind":"session","percent":42}]}`
	})

	report, err := Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if refreshCalls != 1 || usageCalls != 2 {
		t.Fatalf("refreshCalls=%d usageCalls=%d, want 1 and 2", refreshCalls, usageCalls)
	}
	if len(report.Windows) != 1 || *report.Windows[0].UsedPercent != 42 {
		t.Fatalf("windows = %+v", report.Windows)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(credPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %04o, want 0600", info.Mode().Perm())
		}
	}
	saved, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(saved), `"fresh"`) || !strings.Contains(string(saved), `"keep": "yes"`) {
		t.Fatalf("persisted file unexpected:\n%s", saved)
	}
}

func TestFetchDoesNotDoubleRefreshOn401AfterProactiveRefresh(t *testing.T) {
	soon := time.Now().Add(30 * time.Second).UnixMilli()
	writeHome(t, map[string]string{
		".claude/.credentials.json": `{"claudeAiOauth":{"accessToken":"expiring","refreshToken":"old-ref","expiresAt":` + jsonInt(soon) + `}}`,
	})

	var refreshCalls int
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			refreshCalls++
			return http.StatusOK, `{"access_token":"fresh","refresh_token":"new-ref","expires_in":3600}`
		}
		return http.StatusUnauthorized, `{"error":"still_rejected"}`
	})

	if _, err := Fetch(context.Background()); err == nil {
		t.Fatal("Fetch succeeded on 401, want error")
	}
	if refreshCalls != 1 {
		t.Fatalf("refreshCalls = %d, want 1 (must not refresh twice)", refreshCalls)
	}
}

func TestFetchWithoutRefreshDoesNotRefreshOn401(t *testing.T) {
	future := time.Now().Add(time.Hour).UnixMilli()
	stored := `{"claudeAiOauth":{"accessToken":"stale","refreshToken":"old-ref","expiresAt":` + jsonInt(future) + `}}`
	home := writeHome(t, map[string]string{".claude/.credentials.json": stored})
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected request under --no-refresh: %s %s", r.Method, r.URL)
		}
		return http.StatusUnauthorized, `{}`
	})

	_, err := Fetch(usage.WithoutRefresh(context.Background()))
	if !errors.Is(err, usage.ErrNoRefresh) {
		t.Fatalf("err = %v, want ErrNoRefresh", err)
	}
	after, _ := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json"))
	if !bytes.Equal(after, []byte(stored)) {
		t.Fatalf("stored login was rewritten:\n%s", after)
	}
}

func TestPersistBareFilePreservesBareFormat(t *testing.T) {
	home := writeHome(t, map[string]string{
		".claude/.credentials.json": `{"accessToken":"old","refreshToken":"old-ref","expiresAt":1,"extra":"keep"}`,
	})
	o := &oauth{AccessToken: "new", RefreshToken: "new-ref", ExpiresAt: 2}
	if err := persist(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["accessToken"] != "new" || m["extra"] != "keep" {
		t.Fatalf("bare file persist = %s", raw)
	}
	if _, wrapped := m["claudeAiOauth"]; wrapped {
		t.Fatalf("bare file was unexpectedly wrapped in claudeAiOauth: %s", raw)
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestFetchNearExpiryFileUsesReadOnlyKeychainOn401(t *testing.T) {
	soon := time.Now().Add(30 * time.Second).UnixMilli()
	stored := `{"accessToken":"file","refreshToken":"old","expiresAt":` + jsonInt(soon) + `}`
	home := writeHome(t, map[string]string{".claude/.credentials.json": stored})
	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		return []byte(`{"accessToken":"live","refreshToken":"keychain-refresh"}`), nil, nil
	}
	calls := 0
	httpxtest.Stub(t, func(r *http.Request) (int, string) {
		calls++
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer live" {
			t.Fatal("expected only a usage request with the Keychain token")
		}
		return http.StatusUnauthorized, `{}`
	})
	_, err := Fetch(context.Background())
	if !errors.Is(err, usage.ErrNoRefresh) || calls != 1 {
		t.Fatalf("err = %v, calls = %d, want ErrNoRefresh after one request", err, calls)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".claude/.credentials.json")); err != nil || string(data) != stored {
		t.Fatal("credentials file changed")
	}
}

func TestFetchRejectsMalformedEnvelopeAndClampsPercent(t *testing.T) {
	future := time.Now().Add(time.Hour).UnixMilli()
	writeHome(t, map[string]string{
		".claude/.credentials.json": `{"claudeAiOauth":{"accessToken":"tok","expiresAt":` + jsonInt(future) + `}}`,
	})
	for _, body := range []string{`{}`, `{"limits":[]}`, `{"limits":[{"kind":"unknown_kind","percent":50}]}`} {
		httpxtest.Stub(t, func(*http.Request) (int, string) {
			return http.StatusOK, body
		})
		if _, err := Fetch(context.Background()); err == nil {
			t.Errorf("Fetch succeeded on %s, want error", body)
		}
	}

	httpxtest.Stub(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{"limits":[{"kind":"session","percent":-5},{"kind":"weekly_all","percent":125}]}`
	})
	report, err := Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 2 || *report.Windows[0].UsedPercent != 0 || *report.Windows[1].UsedPercent != 100 {
		t.Fatalf("clamped windows = %+v, want 0 and 100", report.Windows)
	}
}
