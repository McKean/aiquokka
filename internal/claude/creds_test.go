package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMergeCredentialsPreservesEnvelopeAndOAuthFields(t *testing.T) {
	raw := []byte(`{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-refresh","expiresAt":1,"futureOAuthField":"keep"},"futureTopLevelField":"keep"}`)
	merged, err := mergeCredentials(raw, false, &oauth{AccessToken: "new", RefreshToken: "new-refresh", ExpiresAt: 2})
	if err != nil {
		t.Fatal(err)
	}
	assertJSONField(t, merged, "futureTopLevelField", "keep")
	assertJSONField(t, mustObject(t, merged, "claudeAiOauth"), "futureOAuthField", "keep")
	assertJSONField(t, mustObject(t, merged, "claudeAiOauth"), "accessToken", "new")
}

func TestMergeCredentialsPreservesBareOAuthFields(t *testing.T) {
	raw := []byte(`{"accessToken":"old","refreshToken":"old-refresh","expiresAt":1,"futureOAuthField":"keep"}`)
	merged, err := mergeCredentials(raw, true, &oauth{AccessToken: "new", RefreshToken: "new-refresh", ExpiresAt: 2})
	if err != nil {
		t.Fatal(err)
	}
	assertJSONField(t, merged, "futureOAuthField", "keep")
	assertJSONField(t, merged, "accessToken", "new")
}

func TestLoadCredentialsPrefersFileOverKeychain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"claudeAiOauth":{"accessToken":"file-token","refreshToken":"file-refresh"}}`)
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	original := readKeychainCredentials
	t.Cleanup(func() { readKeychainCredentials = original })
	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		return []byte(`{"accessToken":"keychain-token"}`), []byte("item"), nil
	}

	o, err := loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.AccessToken != "file-token" {
		t.Fatalf("AccessToken = %q, want file-token", o.AccessToken)
	}
	if len(o.source.keychainItem) != 0 {
		t.Fatal("expected file credentials, not a Keychain source")
	}
}

func TestLoadCredentialsPrefersLiveKeychainOverExpiredFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"claudeAiOauth":{"accessToken":"file-token","refreshToken":"file-refresh","expiresAt":1}}`)
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	original := readKeychainCredentials
	t.Cleanup(func() { readKeychainCredentials = original })
	future := time.Now().Add(time.Hour).UnixMilli()
	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		return []byte(fmt.Sprintf(`{"accessToken":"keychain-token","expiresAt":%d}`, future)), []byte("item"), nil
	}

	o, err := loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.AccessToken != "keychain-token" {
		t.Fatalf("AccessToken = %q, want keychain-token", o.AccessToken)
	}
	if !o.source.isKeychain() || string(o.source.keychainItem) != "item" {
		t.Fatalf("source = %+v, want keychain item", o.source)
	}
}

// When the file is expired and the Keychain cannot supply a live credential
// (expired, unparseable, or unavailable), the file keeps its place so its own
// refresh path still works — except on context cancellation.
func TestLoadCredentialsExpiredFileFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"claudeAiOauth":{"accessToken":"file-token","refreshToken":"file-refresh","expiresAt":1}}`)
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		data    []byte
		err     error
		wantErr error
	}{
		{name: "expired keychain", data: []byte(`{"accessToken":"keychain-token","refreshToken":"keychain-refresh","expiresAt":1}`)},
		{name: "unparseable keychain", data: []byte(`not-json`)},
		{name: "keychain locked or timed out", err: errKeychainTimeout},
		{name: "keychain canceled", err: context.Canceled, wantErr: context.Canceled},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := readKeychainCredentials
			t.Cleanup(func() { readKeychainCredentials = original })
			readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
				if tc.err != nil {
					return nil, nil, tc.err
				}
				return tc.data, []byte("item"), nil
			}

			o, err := loadCredentials(context.Background())
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if o.AccessToken != "file-token" {
				t.Fatalf("AccessToken = %q, want file-token", o.AccessToken)
			}
			if o.source.isKeychain() {
				t.Fatal("expected file credentials, not a Keychain source")
			}
		})
	}
}

func TestLoadCredentialsFallsBackToKeychainWhenFileHasNoToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	original := readKeychainCredentials
	t.Cleanup(func() { readKeychainCredentials = original })
	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		return []byte(`{"accessToken":"keychain-token"}`), []byte("item"), nil
	}

	o, err := loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.AccessToken != "keychain-token" {
		t.Fatalf("AccessToken = %q, want keychain-token", o.AccessToken)
	}
	if string(o.source.keychainItem) != "item" {
		t.Fatalf("keychainItem = %q, want item", o.source.keychainItem)
	}
}

func TestLoadCredentialsFallsBackToKeychain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	original := readKeychainCredentials
	t.Cleanup(func() { readKeychainCredentials = original })
	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		return []byte(`{"accessToken":"keychain-token"}`), []byte("item"), nil
	}

	o, err := loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.AccessToken != "keychain-token" {
		t.Fatalf("AccessToken = %q, want keychain-token", o.AccessToken)
	}
	if string(o.source.keychainItem) != "item" {
		t.Fatalf("keychainItem = %q, want item", o.source.keychainItem)
	}
}

func TestPersistKeychainMergesIntoFreshCredential(t *testing.T) {
	originalRead := readKeychainItem
	originalUpdate := updateKeychainItem
	t.Cleanup(func() {
		readKeychainItem = originalRead
		updateKeychainItem = originalUpdate
	})

	readKeychainItem = func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-refresh","expiresAt":1,"claudeChangedThis":"keep"}}`), nil
	}
	var written []byte
	updateKeychainItem = func(_ context.Context, _ []byte, data []byte) error {
		written = data
		return nil
	}

	err := persist(context.Background(), &oauth{
		AccessToken:  "new",
		RefreshToken: "new-refresh",
		ExpiresAt:    2,
		source:       credentialSource{keychainItem: []byte("exact-item")},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertJSONField(t, mustObject(t, written, "claudeAiOauth"), "claudeChangedThis", "keep")
	assertJSONField(t, mustObject(t, written, "claudeAiOauth"), "accessToken", "new")
}

func TestEmptyAccountKeychainSourcePersistsToKeychainNotFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	origReadAll := readKeychainCredentials
	origReadItem := readKeychainItem
	origUpdate := updateKeychainItem
	t.Cleanup(func() {
		readKeychainCredentials = origReadAll
		readKeychainItem = origReadItem
		updateKeychainItem = origUpdate
	})

	readKeychainCredentials = func(context.Context) ([]byte, []byte, error) {
		// Service-only match returns empty account item []byte("").
		return []byte(`{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-ref"}}`), nil, nil
	}
	readKeychainItem = func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"claudeAiOauth":{"accessToken":"old","refreshToken":"old-ref"}}`), nil
	}
	var updated bool
	var written []byte
	updateKeychainItem = func(_ context.Context, _ []byte, data []byte) error {
		updated = true
		written = append([]byte(nil), data...)
		return nil
	}

	o, err := loadCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !o.source.isKeychain() {
		t.Fatal("isKeychain() = false, want true even when account item is empty")
	}
	o.AccessToken = "new"
	if err := persist(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if !updated {
		t.Fatal("persist did not write back to Keychain")
	}
	if len(written) == 0 || string(written[0:1]) != "{" || containsNewline(written) {
		t.Fatalf("expected compact single-line JSON for Keychain, got %q", written)
	}
	assertJSONField(t, mustObject(t, written, "claudeAiOauth"), "accessToken", "new")
}

func containsNewline(b []byte) bool {
	for _, c := range b {
		if c == '\n' || c == '\r' {
			return true
		}
	}
	return false
}

func mustObject(t *testing.T, data []byte, field string) []byte {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	return object[field]
}

func assertJSONField(t *testing.T, data []byte, field, want string) {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.Unmarshal(object[field], &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", field, got, want)
	}
}
