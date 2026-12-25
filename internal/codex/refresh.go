package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/McKean/aiquokka/internal/credfile"
	"github.com/McKean/aiquokka/internal/httpx"
	"github.com/McKean/aiquokka/internal/usage"
)

// refreshEndpoint and codexClientID are Codex CLI's OAuth values.
const (
	refreshEndpoint = "https://auth.openai.com/oauth/token"
	codexClientID   = "app_EMoamEEZ73f0CkXaXp7hrann"
)

type refreshRequest struct {
	ClientID     string `json:"client_id"`
	GrantType    string `json:"grant_type"`
	RefreshToken string `json:"refresh_token"`
}

type refreshResponse struct {
	IDToken      string `json:"id_token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

// refresh exchanges the refresh token, updates auth in place, and persists it.
func refresh(ctx context.Context, auth *authFile) error {
	if !usage.RefreshAllowed(ctx) {
		return usage.NoRefresh("Codex", "codex")
	}
	reqBody, err := json.Marshal(refreshRequest{
		ClientID:     codexClientID,
		GrantType:    "refresh_token",
		RefreshToken: auth.Tokens.RefreshToken,
	})
	if err != nil {
		return err
	}

	var rr refreshResponse
	_, err = httpx.DoJSON(ctx, http.MethodPost, refreshEndpoint, reqBody, &rr, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json")
		r.Header.Set("User-Agent", "aiquokka")
	})
	if err != nil {
		return err
	}
	if rr.AccessToken == "" {
		return fmt.Errorf("refresh returned no access token")
	}

	auth.Tokens.AccessToken = rr.AccessToken
	if rr.IDToken != "" {
		auth.Tokens.IDToken = rr.IDToken
	}
	if rr.RefreshToken != "" {
		auth.Tokens.RefreshToken = rr.RefreshToken
	}
	auth.LastRefresh = time.Now().UTC().Format(time.RFC3339)

	if err := persist(auth); err != nil {
		fmt.Fprintf(os.Stderr, "aiquokka: warning: could not persist refreshed Codex token: %v\n", err)
	}
	return nil
}

// persist writes updated token fields back to auth.json, preserving unknown
// top-level and nested token keys.
func persist(auth *authFile) error {
	path, err := authPath()
	if err != nil {
		return err
	}
	return credfile.UpdateJSONLocked(path, func(raw map[string]json.RawMessage) error {
		tokMap := make(map[string]json.RawMessage)
		if prev, ok := raw["tokens"]; ok {
			_ = json.Unmarshal(prev, &tokMap)
			if tokMap == nil {
				tokMap = make(map[string]json.RawMessage)
			}
		}
		if err := credfile.SetJSON(tokMap, "access_token", auth.Tokens.AccessToken); err != nil {
			return err
		}
		if auth.Tokens.IDToken != "" {
			if err := credfile.SetJSON(tokMap, "id_token", auth.Tokens.IDToken); err != nil {
				return err
			}
		}
		if auth.Tokens.RefreshToken != "" {
			if err := credfile.SetJSON(tokMap, "refresh_token", auth.Tokens.RefreshToken); err != nil {
				return err
			}
		}
		if auth.Tokens.AccountID != "" {
			if err := credfile.SetJSON(tokMap, "account_id", auth.Tokens.AccountID); err != nil {
				return err
			}
		}
		tokBytes, err := json.Marshal(tokMap)
		if err != nil {
			return err
		}
		raw["tokens"] = tokBytes
		return credfile.SetJSON(raw, "last_refresh", auth.LastRefresh)
	})
}
