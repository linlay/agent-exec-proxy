package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

type tokenEndpointError struct {
	Status       int
	Code         string
	Definitive   bool
	TransientErr bool
}

func (e *tokenEndpointError) Error() string {
	if e.Definitive {
		return ErrSessionRevoked.Error()
	}
	if e.Code != "" {
		return fmt.Sprintf("OIDC token request failed (%s)", e.Code)
	}
	return ErrTemporarilyDown.Error()
}

func (e *tokenEndpointError) Unwrap() error {
	if e.Definitive {
		return ErrSessionRevoked
	}
	return ErrTemporarilyDown
}

type userInfo struct {
	Sub   string
	Name  string
	Email string
}

type tokenResponse struct {
	TokenType    string `json:"token_type"`
	AccessToken  string `json:"access_token"`
	IDToken      string `json:"id_token"`
	RefreshToken string `json:"refresh_token"`
	HasRefresh   bool
}

func parseTokenResponse(ctx context.Context, client *http.Client, cfg config.AuthConfig, body []byte, previous *Credentials, expectedNonce string, now time.Time) (Credentials, error) {
	if cfg.AuthMode == config.AuthCookieExchange {
		return parseExchangeResponse(cfg, body, previous, now)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return Credentials{}, ErrInvalidTokenResponse
	}
	tokenType, _ := raw["token_type"].(string)
	if !strings.EqualFold(strings.TrimSpace(tokenType), "bearer") {
		return Credentials{}, ErrInvalidTokenResponse
	}
	accessToken, _ := raw["access_token"].(string)
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return Credentials{}, ErrInvalidTokenResponse
	}

	var refreshToken string
	if rtRaw, present := raw["refresh_token"]; present {
		rt, ok := rtRaw.(string)
		rt = strings.TrimSpace(rt)
		if !ok || rt == "" {
			return Credentials{}, ErrInvalidTokenResponse
		}
		refreshToken = rt
	} else if previous != nil {
		refreshToken = previous.RefreshToken
	}

	// Native OIDC refresh may omit id_token and reuse the previously validated identity.
	_, hasIDToken := raw["id_token"]
	reuseIdentity := previous != nil && !hasIDToken
	var idToken string
	var idClaims JWTClaims
	if reuseIdentity {
		idToken = previous.IDToken
		var err error
		idClaims, err = ParseClaimsUnverified(idToken)
		if err != nil {
			return Credentials{}, ErrInvalidTokenResponse
		}
	} else {
		idStr, _ := raw["id_token"].(string)
		idToken = strings.TrimSpace(idStr)
		if idToken == "" {
			return Credentials{}, ErrInvalidTokenResponse
		}
		var err error
		idClaims, err = validateIDToken(ctx, client, cfg, idToken, expectedNonce, now)
		if err != nil {
			return Credentials{}, fmt.Errorf("%w: %v", ErrInvalidTokenResponse, err)
		}
	}

	if accessToken == idToken || (refreshToken != "" && accessToken == refreshToken) || (previous != nil && previous.RefreshToken != "" && accessToken == previous.RefreshToken) {
		return Credentials{}, ErrInvalidTokenResponse
	}

	accessClaims, err := ParseClaimsUnverified(accessToken)
	if err != nil || !accessClaims.HasExp || accessClaims.ExpiresAt <= now.Unix() {
		return Credentials{}, ErrInvalidTokenResponse
	}

	aud := normalizedAudience(idClaims.Audiences)
	if previous != nil && (previous.Subject != idClaims.Subject || previous.Issuer != idClaims.Issuer || previous.Audience != aud) {
		return Credentials{}, ErrIdentityChanged
	}

	creds := Credentials{
		SchemaVersion: credentialSchemaVersion,
		Authority:     Authority(cfg),
		Subject:       idClaims.Subject,
		Issuer:        idClaims.Issuer,
		Audience:      aud,
		IDToken:       idToken,
		AccessToken:   accessToken,
		RefreshToken:  refreshToken,
		Name:          strings.TrimSpace(idClaims.Name),
		Email:         strings.TrimSpace(idClaims.Email),
		ExpiresAtUnix: accessClaims.ExpiresAt,
	}
	if previous != nil {
		if creds.AccountID == "" {
			creds.AccountID = previous.AccountID
		}
		if creds.Name == "" {
			creds.Name = previous.Name
		}
		if creds.Email == "" {
			creds.Email = previous.Email
		}
	}
	return creds, nil
}

func fetchUserInfo(ctx context.Context, client *http.Client, cfg config.AuthConfig, accessToken, expectedSub string) (userInfo, error) {
	body, status, err := doJSONGet(ctx, client, cfg.UserInfoURL, accessToken)
	if err != nil {
		return userInfo{}, ErrTemporarilyDown
	}
	if cfg.AuthMode == config.AuthCookieExchange {
		if status != http.StatusOK {
			return userInfo{}, ErrTemporarilyDown
		}
		return exchangeUserInfo(body, cfg)
	}
	if status == http.StatusUnauthorized {
		return userInfo{}, ErrSessionRevoked
	}
	if status != http.StatusOK {
		return userInfo{}, ErrTemporarilyDown
	}
	var payload struct {
		Sub   string `json:"sub"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if json.Unmarshal(body, &payload) != nil || !jsonutil.ValidText(payload.Sub, 256) {
		return userInfo{}, ErrInvalidTokenResponse
	}
	if payload.Sub != expectedSub {
		return userInfo{}, ErrIdentityChanged
	}
	return userInfo{
		Sub:   payload.Sub,
		Name:  strings.TrimSpace(payload.Name),
		Email: strings.TrimSpace(payload.Email),
	}, nil
}

func classifyTokenError(status int, body []byte) *tokenEndpointError {
	var detail struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &detail)
	code := strings.TrimSpace(detail.Error)
	if status == http.StatusUnauthorized || (status == http.StatusBadRequest && code == "invalid_grant") {
		return &tokenEndpointError{Status: status, Code: code, Definitive: true}
	}
	return &tokenEndpointError{Status: status, Code: code, TransientErr: true}
}

func refreshTokens(ctx context.Context, client *http.Client, store *CredentialStore, cfg config.AuthConfig, expectedSubject string, previous *Credentials, now time.Time) (Credentials, error) {
	if previous == nil || previous.RefreshToken == "" {
		return Credentials{}, ErrSessionRevoked
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {previous.RefreshToken},
	}
	endpoint := cfg.TokenURL
	if cfg.AuthMode == config.AuthCookieExchange {
		endpoint = cfg.RefreshURL
	} else {
		form.Set("client_id", cfg.ClientID)
	}
	body, status, err := doFormPost(ctx, client, endpoint, form)
	if err != nil {
		return Credentials{}, ErrTemporarilyDown
	}
	if status != http.StatusOK {
		return Credentials{}, classifyTokenError(status, body)
	}
	next, err := parseTokenResponse(ctx, client, cfg, body, previous, "", now)
	if err != nil {
		return Credentials{}, err
	}
	if expectedSubject != "" && next.Subject != expectedSubject {
		return Credentials{}, ErrSubjectMismatch
	}
	if cfg.AuthMode == config.AuthCookieExchange {
		return refreshExchange(ctx, client, store, cfg, previous, next)
	}
	// Persist a rotated refresh token before UserInfo verification so a transient
	// UserInfo failure cannot strand the single-use refresh token.
	if store != nil {
		_ = store.Save(next)
	}
	profile, err := fetchUserInfo(ctx, client, cfg, next.AccessToken, next.Subject)
	if err != nil {
		return Credentials{}, err
	}
	if previous.AccountID != "" && previous.AccountID != profile.Sub {
		return Credentials{}, ErrIdentityChanged
	}
	next.AccountID = profile.Sub
	if profile.Name != "" {
		next.Name = profile.Name
	}
	if profile.Email != "" {
		next.Email = profile.Email
	}
	if store != nil {
		if err := store.Save(next); err != nil {
			return next, err
		}
	}
	return next, nil
}

func revokeRefreshToken(ctx context.Context, client *http.Client, cfg config.AuthConfig, refreshToken string) error {
	if cfg.RevocationURL == "" || refreshToken == "" {
		return nil
	}
	form := url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {cfg.ClientID},
	}
	_, status, err := doFormPost(ctx, client, cfg.RevocationURL, form)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return errors.New("token revocation rejected")
	}
	return nil
}
