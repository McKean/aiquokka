package grok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/McKean/aiquokka/internal/credfile"
	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/usage"
)

// tokenEndpoint derives the OIDC token endpoint from the issuer (auth.x.ai for
// the default xAI login; enterprise SSO issuers work the same way).
func (a *account) tokenEndpoint() string {
	issuer := a.OIDCIssuer
	if issuer == "" {
		issuer = "https://auth.x.ai"
	}
	return strings.TrimRight(issuer, "/") + "/oauth2/token"
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
}

// refresh exchanges the refresh token for a fresh access token, updates the
// account in place, and persists it back to auth.json under storeKey.
func refresh(ctx context.Context, a *account, storeKey string) error {
	if !usage.RefreshAllowed(ctx) {
		return usage.NoRefresh("Grok", "grok")
	}
	if a.RefreshToken == "" || a.OIDCClientID == "" {
		return fmt.Errorf("Grok token expired and cannot be refreshed (missing refresh token) — run `grok` to re-login")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {a.RefreshToken},
		"client_id":     {a.OIDCClientID},
	}

	var tr tokenResponse
	_, err := httpx.DoJSON(ctx, http.MethodPost, a.tokenEndpoint(), []byte(form.Encode()), &tr, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", "application/json")
	})
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.ErrorCode == "invalid_grant" {
			return fmt.Errorf("Grok refresh token is no longer valid — run `grok` to re-login")
		}
		return fmt.Errorf("refreshing Grok token: %w", err)
	}
	if tr.AccessToken == "" {
		return fmt.Errorf("Grok refresh returned no access token")
	}

	a.Key = tr.AccessToken
	if tr.RefreshToken != "" {
		a.RefreshToken = tr.RefreshToken
	}
	if tr.ExpiresIn > 0 {
		a.ExpiresAt = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second).UTC().Format(time.RFC3339Nano)
	}
	if err := persist(a, storeKey); err != nil {
		fmt.Fprintf(os.Stderr, "aiquokka: warning: could not persist refreshed Grok token: %v\n", err)
	}
	return nil
}

// persist writes the refreshed token fields back into the account entry,
// preserving every other field and account in auth.json.
func persist(a *account, storeKey string) error {
	path, err := authPath()
	if err != nil {
		return err
	}
	return credfile.UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
		entryRaw, ok := raw[storeKey]
		if !ok {
			return fmt.Errorf("account key %q vanished from auth.json", storeKey)
		}
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(entryRaw, &entry); err != nil {
			return err
		}
		if entry == nil {
			return fmt.Errorf("account key %q is not a JSON object", storeKey)
		}
		if err := credfile.SetJSON(entry, "key", a.Key); err != nil {
			return err
		}
		if err := credfile.SetJSON(entry, "refresh_token", a.RefreshToken); err != nil {
			return err
		}
		if err := credfile.SetJSON(entry, "expires_at", a.ExpiresAt); err != nil {
			return err
		}
		updated, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		raw[storeKey] = updated
		return nil
	})
}
