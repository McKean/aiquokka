package kimi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/McKean/aiquokka/internal/credfile"
	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/usage"
)

// Kimi Code's OAuth device-flow token endpoint and public client id (extracted
// from the kimi-code CLI). Overridable via env for other builds.
const (
	kimiTokenEndpoint = "https://auth.kimi.com/api/oauth/token"
	kimiClientID      = "17e5f671-d194-4dfb-9706-5516cb48c098"
)

func tokenEndpoint() string {
	if v := os.Getenv("KIMI_OAUTH_TOKEN_URL"); v != "" {
		return v
	}
	return kimiTokenEndpoint
}

func clientID() string {
	if v := os.Getenv("KIMI_OAUTH_CLIENT_ID"); v != "" {
		return v
	}
	return kimiClientID
}

// refresh exchanges the refresh token for a fresh access token, updates c in
// place, and writes the result back to the credentials file.
func refresh(ctx context.Context, c *credentials) error {
	if !usage.RefreshAllowed(ctx) {
		return usage.NoRefresh("Kimi", "kimi")
	}
	if c.refreshToken == "" {
		return fmt.Errorf("Kimi token expired and no refresh token available — run `kimi` to re-login")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.refreshToken},
		"client_id":     {clientID()},
	}

	var out oauthFile
	_, err := httpx.DoJSON(ctx, http.MethodPost, tokenEndpoint(), []byte(form.Encode()), &out, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", "application/json")
	})
	if err != nil {
		return fmt.Errorf("refreshing Kimi token: %w", err)
	}
	if out.AccessToken == "" {
		return fmt.Errorf("Kimi refresh returned no access token")
	}

	c.bearer = out.AccessToken
	if out.RefreshToken != "" {
		c.refreshToken = out.RefreshToken
	}
	if out.ExpiresIn > 0 {
		c.expiresAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).Unix()
	}
	if err := c.persist(out); err != nil {
		fmt.Fprintf(os.Stderr, "aiquokka: warning: could not persist refreshed Kimi token: %v\n", err)
	}
	return nil
}

// persist writes the refreshed token fields back to the credentials file,
// preserving any other keys already present.
func (c *credentials) persist(out oauthFile) error {
	if c.file == "" {
		return nil
	}
	return credfile.UpdateJSONLocked(c.file, func(raw map[string]json.RawMessage) error {
		if err := credfile.SetJSON(raw, "access_token", c.bearer); err != nil {
			return err
		}
		if err := credfile.SetJSON(raw, "refresh_token", c.refreshToken); err != nil {
			return err
		}
		if err := credfile.SetJSON(raw, "expires_at", c.expiresAt); err != nil {
			return err
		}
		if out.ExpiresIn > 0 {
			if err := credfile.SetJSON(raw, "expires_in", out.ExpiresIn); err != nil {
				return err
			}
		}
		if out.TokenType != "" {
			if err := credfile.SetJSON(raw, "token_type", out.TokenType); err != nil {
				return err
			}
		}
		if out.Scope != "" {
			if err := credfile.SetJSON(raw, "scope", out.Scope); err != nil {
				return err
			}
		}
		return nil
	})
}
