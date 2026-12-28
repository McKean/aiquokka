package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/McKean/aiquokka/internal/credfile"
	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/usage"
)

// claudeCodeClientID is Claude Code's public OAuth client id.
const claudeCodeClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

// refreshEndpoints are tried in order; Anthropic migrated from console to platform.
var refreshEndpoints = []string{
	"https://platform.claude.com/v1/oauth/token",
	"https://console.anthropic.com/v1/oauth/token",
}

type refreshResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// refresh exchanges the refresh token for a fresh access token, updates o in
// place, and persists the result back to the file. Claude Code owns
// Keychain refreshes, including after a 401, to avoid racing token rotation.
func refresh(ctx context.Context, o *oauth) error {
	if !usage.RefreshAllowed(ctx) || o.source.isKeychain() {
		return usage.NoRefresh("Claude", "claude")
	}
	if o.RefreshToken == "" {
		return fmt.Errorf("access token expired and no refresh token available — run `claude` to re-login")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {o.RefreshToken},
		"client_id":     {claudeCodeClientID},
	}

	var errs []error
	for _, endpoint := range refreshEndpoints {
		rr, err := doRefresh(ctx, endpoint, form)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		o.AccessToken = rr.AccessToken
		if rr.RefreshToken != "" {
			o.RefreshToken = rr.RefreshToken
		}
		if rr.ExpiresIn > 0 {
			o.ExpiresAt = time.Now().Add(time.Duration(rr.ExpiresIn) * time.Second).UnixMilli()
		}
		if err := persist(ctx, o); err != nil {
			// Non-fatal: we still have a usable in-memory token.
			fmt.Fprintf(os.Stderr, "aiquokka: warning: could not persist refreshed token: %v\n", err)
		}
		return nil
	}
	return fmt.Errorf("refreshing Claude token: %w", errors.Join(errs...))
}

func doRefresh(ctx context.Context, endpoint string, form url.Values) (*refreshResponse, error) {
	var rr refreshResponse
	_, err := httpx.DoJSON(ctx, http.MethodPost, endpoint, []byte(form.Encode()), &rr, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("User-Agent", userAgent)
		r.Header.Set("Accept", "application/json")
	})
	if err != nil {
		return nil, err
	}
	if rr.AccessToken == "" {
		return nil, fmt.Errorf("%s: refresh returned no access token", endpoint)
	}
	return &rr, nil
}

// persist writes the updated oauth block back into whichever store supplied it,
// preserving any other keys already present.
func persist(ctx context.Context, o *oauth) error {
	if o.source.isKeychain() {
		data, err := readKeychainItem(ctx, o.source.keychainItem)
		if err != nil {
			return err
		}
		_, direct, err := parseCredentials(data)
		if err != nil {
			return err
		}
		data, err = mergeCredentialsCompact(data, direct, o)
		if err != nil {
			return err
		}
		return updateKeychainItem(ctx, o.source.keychainItem, data)
	}

	path, err := credentialsPath()
	if err != nil {
		return err
	}
	return credfile.UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
		env, hasEnv := raw["claudeAiOauth"]
		direct := !hasEnv || bytes.Equal(bytes.TrimSpace(env), []byte("null"))
		return applyCredentials(raw, direct, o)
	})
}
