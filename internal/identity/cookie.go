package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

// LoginCookieExchange receives only the exchange response from the app's
// isolated login window. Browser cookies never enter the credential store.
func LoginCookieExchange(ctx context.Context, cfg config.AuthConfig, store *CredentialStore, opts LoginOptions, exchange func(context.Context, config.AuthConfig) ([]byte, error)) (Credentials, error) {
	if cfg.AuthMode != config.AuthCookieExchange || exchange == nil {
		return Credentials{}, ErrInvalidTokenResponse
	}
	body, err := exchange(ctx, cfg)
	if err != nil {
		return Credentials{}, err
	}
	return finalizeLogin(ctx, noRedirectClient(opts.HTTPClient), cfg, store, body, "", opts.ExpectedSubject, time.Now())
}

// The legacy gateway selects id_token as its business bearer. Its JWT fields
// are metadata, not proof of login. The same-origin UserInfo endpoint must
// accept the bearer and return a stable account before it can be published.
func parseExchangeResponse(cfg config.AuthConfig, body []byte, previous *Credentials, now time.Time) (Credentials, error) {
	var response struct {
		IDToken string          `json:"id_token"`
		Refresh json.RawMessage `json:"refresh_token"`
	}
	if cfg.BusinessTokenPath != "id_token" || len(body) > maxOIDCResponseBytes || json.Unmarshal(body, &response) != nil {
		return Credentials{}, ErrInvalidTokenResponse
	}
	token := strings.TrimSpace(response.IDToken)
	claims, err := ParseClaimsUnverified(token)
	if err != nil || !claims.HasExp || claims.ExpiresAt <= now.Unix() || !jsonutil.ValidText(claims.Subject, 256) ||
		!jsonutil.ValidText(claims.Issuer, 1024) || len(claims.Audiences) == 0 {
		return Credentials{}, ErrInvalidTokenResponse
	}
	creds := Credentials{
		SchemaVersion: credentialSchemaVersion, Authority: Authority(cfg), Subject: claims.Subject,
		Issuer: claims.Issuer, Audience: normalizedAudience(claims.Audiences),
		IDToken: token, AccessToken: token, ExpiresAtUnix: claims.ExpiresAt,
	}
	if previous != nil {
		if previous.Subject != creds.Subject || previous.Issuer != creds.Issuer || previous.Audience != creds.Audience {
			return Credentials{}, ErrIdentityChanged
		}
		if token == previous.RefreshToken {
			return Credentials{}, ErrInvalidTokenResponse
		}
		creds.RefreshToken, creds.AccountID = previous.RefreshToken, previous.AccountID
		creds.Name, creds.Email = previous.Name, previous.Email
	}
	if response.Refresh != nil {
		var rotated string
		if json.Unmarshal(response.Refresh, &rotated) != nil || !jsonutil.ValidText(rotated, maxJWTBytes) || rotated == token {
			return Credentials{}, ErrInvalidTokenResponse
		}
		creds.RefreshToken = rotated
	}
	return creds, nil
}

func exchangeUserInfo(body []byte, cfg config.AuthConfig) (userInfo, error) {
	var root map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if !json.Valid(body) || decoder.Decode(&root) != nil {
		return userInfo{}, ErrInvalidTokenResponse
	}
	field := func(path string) string {
		var value any = root
		for part := range strings.SplitSeq(path, ".") {
			obj, _ := value.(map[string]any)
			value = obj[part]
		}
		switch v := value.(type) {
		case string:
			return strings.TrimSpace(v)
		case json.Number:
			return string(v)
		}
		return ""
	}
	id := field(cfg.AccountIDPath)
	if !jsonutil.ValidText(id, 256) {
		return userInfo{}, ErrInvalidTokenResponse
	}
	return userInfo{Sub: id, Name: field(cfg.NamePath), Email: field(cfg.EmailPath)}, nil
}

func refreshExchange(ctx context.Context, client *http.Client, store *CredentialStore, cfg config.AuthConfig, previous *Credentials, next Credentials) (Credentials, error) {
	// Preserve a rotated refresh token without publishing an unconfirmed bearer.
	if next.RefreshToken != previous.RefreshToken && store != nil {
		updated := *previous
		updated.RefreshToken = next.RefreshToken
		if err := store.Save(updated); err != nil {
			return Credentials{}, err
		}
	}
	profile, err := fetchUserInfo(ctx, client, cfg, next.AccessToken, next.Subject)
	if err != nil {
		return Credentials{}, err
	}
	if previous.AccountID == "" || previous.AccountID != profile.Sub {
		return Credentials{}, ErrIdentityChanged
	}
	next.Name, next.Email = profile.Name, profile.Email
	if store != nil {
		if err := store.Save(next); err != nil {
			return Credentials{}, err
		}
	}
	return next, nil
}
