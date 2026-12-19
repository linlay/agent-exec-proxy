package identity

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

type mockOIDP struct {
	t      *testing.T
	srv    *httptest.Server
	key    *rsa.PrivateKey
	kid    string
	client string

	mu                sync.Mutex
	sub               string
	userInfoSub       string
	userInfoStatus    int
	pollCount         int
	issued            int
	expectedRefresh   string
	revokedToken      string
	forceInvalidGrant bool
	lastNonce         string
	lastChallenge     string
	lastRedirect      string
}

func newMockOIDP(t *testing.T) *mockOIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockOIDP{
		t:              t,
		key:            key,
		kid:            "test-kid-1",
		client:         "zenmind-exec-proxy",
		sub:            "user-sub-1",
		userInfoSub:    "user-sub-1",
		userInfoStatus: http.StatusOK,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":   m.srv.URL,
			"jwks_uri": m.srv.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": m.kid,
				"n":   base64.RawURLEncoding.EncodeToString(m.key.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(m.key.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/device_authorization", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != m.client {
			http.Error(w, "bad client", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code":               "dev-code-1",
			"user_code":                 "ABCD-1234",
			"verification_uri":          m.srv.URL + "/verify",
			"verification_uri_complete": m.srv.URL + "/verify?code=ABCD-1234",
			"expires_in":                300,
			"interval":                  1,
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m.mu.Lock()
		defer m.mu.Unlock()
		if r.Form.Get("client_id") != m.client {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"DO_NOT_LEAK"}`))
			return
		}
		now := time.Now().Unix()
		switch r.Form.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			m.pollCount++
			if m.pollCount == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			if m.pollCount == 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"slow_down"}`))
				return
			}
			m.issued++
			m.expectedRefresh = "refresh-1"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type":    "Bearer",
				"id_token":      m.sign(map[string]any{"iss": m.srv.URL, "sub": m.sub, "aud": m.client, "iat": now, "exp": now + 300}),
				"access_token":  m.sign(map[string]any{"iss": m.srv.URL, "sub": m.sub, "aud": "zenmind-services", "iat": now, "exp": now + 3600}),
				"refresh_token": m.expectedRefresh,
			})
		case "authorization_code":
			verifier := r.Form.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != m.lastChallenge || r.Form.Get("redirect_uri") != m.lastRedirect {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			m.issued++
			m.expectedRefresh = "refresh-pkce-1"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type":    "Bearer",
				"id_token":      m.sign(map[string]any{"iss": m.srv.URL, "sub": m.sub, "aud": m.client, "iat": now, "exp": now + 300, "nonce": m.lastNonce}),
				"access_token":  m.sign(map[string]any{"iss": m.srv.URL, "sub": m.sub, "aud": "zenmind-services", "iat": now, "exp": now + 3600}),
				"refresh_token": m.expectedRefresh,
			})
		case "refresh_token":
			if m.forceInvalidGrant || r.Form.Get("refresh_token") != m.expectedRefresh {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"SECRET_LEAK_GUARD"}`))
				return
			}
			m.issued++
			m.expectedRefresh = "refresh-rotated-" + string(rune('0'+m.issued))
			// Omit id_token on refresh to verify zenmind-desktop parity.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type":    "Bearer",
				"access_token":  m.sign(map[string]any{"iss": m.srv.URL, "sub": m.sub, "aud": "zenmind-services", "iat": now, "exp": now + 3600 + int64(m.issued)}),
				"refresh_token": m.expectedRefresh,
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		status := m.userInfoStatus
		sub := m.userInfoSub
		m.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":   sub,
			"name":  "Lin",
			"email": "lin@example.com",
		})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m.mu.Lock()
		m.revokedToken = r.Form.Get("token")
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	m.srv = httptest.NewTLSServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockOIDP) sign(claims map[string]any) string {
	hb, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": m.kid})
	pb, _ := json.Marshal(claims)
	head := base64.RawURLEncoding.EncodeToString(hb)
	body := base64.RawURLEncoding.EncodeToString(pb)
	digest := sha256.Sum256([]byte(head + "." + body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.key, crypto.SHA256, digest[:])
	if err != nil {
		m.t.Fatal(err)
	}
	return head + "." + body + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (m *mockOIDP) authConfig() config.AuthConfig {
	return config.AuthConfig{
		Issuer:             m.srv.URL,
		ClientID:           m.client,
		DeviceAuthorizeURL: m.srv.URL + "/device_authorization",
		AuthorizeURL:       m.srv.URL + "/authorize",
		TokenURL:           m.srv.URL + "/token",
		WellKnownURL:       m.srv.URL + "/.well-known/openid-configuration",
		UserInfoURL:        m.srv.URL + "/userinfo",
		RevocationURL:      m.srv.URL + "/revoke",
		Scope:              config.DefaultScope,
	}
}

func TestHeadlessDeviceLoginRenewalAndRevocation(t *testing.T) {
	idp := newMockOIDP(t)
	store := NewCredentialStore(t.TempDir())
	authCfg := idp.authConfig()

	var prompted DevicePrompt
	creds, err := LoginDeviceCode(t.Context(), authCfg, store, LoginOptions{
		HTTPClient: idp.srv.Client(),
		PollUnit:   5 * time.Millisecond,
		OnDevicePrompt: func(p DevicePrompt) {
			prompted = p
		},
	})
	if err != nil {
		t.Fatalf("device login failed: %v", err)
	}
	if prompted.UserCode != "ABCD-1234" || creds.Subject != "user-sub-1" || creds.Email != "lin@example.com" || creds.RefreshToken != "refresh-1" {
		t.Fatalf("unexpected login result: prompt=%+v creds=%+v", prompted, creds)
	}

	// Simulate transient UserInfo 500 during renewal: rotated refresh token MUST be preserved!
	mgr := NewManager(authCfg, store, ManagerOptions{HTTPClient: idp.srv.Client()})
	if err := mgr.Restore(t.Context()); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	idp.mu.Lock()
	idp.userInfoStatus = http.StatusInternalServerError
	idp.mu.Unlock()
	if _, err := mgr.Refresh(t.Context()); !errors.Is(err, ErrTemporarilyDown) {
		t.Fatalf("expected ErrTemporarilyDown, got %v", err)
	}
	persisted, err := store.Read(Authority(authCfg))
	if err != nil || persisted.RefreshToken == "refresh-1" {
		t.Fatalf("rotated refresh token was lost on UserInfo failure: %+v %v", persisted, err)
	}

	// Now UserInfo recovers -> next refresh succeeds using the persisted rotated token.
	idp.mu.Lock()
	idp.userInfoStatus = http.StatusOK
	idp.mu.Unlock()
	renewed, err := mgr.Refresh(t.Context())
	if err != nil || renewed.Subject != "user-sub-1" {
		t.Fatalf("recovery refresh failed: %v", err)
	}
	tok, sub, ok := mgr.CurrentToken()
	if !ok || sub != "user-sub-1" || tok != renewed.AccessToken {
		t.Fatalf("manager token mismatch: ok=%t sub=%s", ok, sub)
	}

	// Definitive 400 invalid_grant clears local credentials without leaking upstream body.
	idp.mu.Lock()
	idp.forceInvalidGrant = true
	idp.mu.Unlock()
	_, err = mgr.Refresh(t.Context())
	if !errors.Is(err, ErrSessionRevoked) || strings.Contains(err.Error(), "SECRET_LEAK_GUARD") {
		t.Fatalf("unexpected invalid_grant error: %v", err)
	}
	if _, err := store.Read(Authority(authCfg)); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("expected credentials cleared after invalid_grant, got %v", err)
	}
	if mgr.Snapshot().Status != StatusSignedOut {
		t.Fatalf("expected signed_out, got %s", mgr.Snapshot().Status)
	}
}

func TestPKCELoopbackLoginAndLogoutRevocation(t *testing.T) {
	idp := newMockOIDP(t)
	store := NewCredentialStore(t.TempDir())
	authCfg := idp.authConfig()
	authCfg.JWKSURL = idp.srv.URL + "/jwks"
	authCfg.WellKnownURL = ""

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	creds, err := LoginPKCE(ctx, authCfg, store, LoginOptions{
		HTTPClient: idp.srv.Client(),
		OnAuthorizeURL: func(raw string) {
			u, err := url.Parse(raw)
			if err != nil {
				t.Errorf("parse authorize URL: %v", err)
				return
			}
			q := u.Query()
			idp.mu.Lock()
			idp.lastNonce = q.Get("nonce")
			idp.lastChallenge = q.Get("code_challenge")
			idp.lastRedirect = q.Get("redirect_uri")
			idp.mu.Unlock()
			go func() {
				cb, _ := url.Parse(q.Get("redirect_uri"))
				cq := cb.Query()
				cq.Set("code", "auth-code-99")
				cq.Set("state", q.Get("state"))
				cb.RawQuery = cq.Encode()
				res, err := http.Get(cb.String())
				if err == nil {
					_ = res.Body.Close()
				}
			}()
		},
	})
	if err != nil {
		t.Fatalf("PKCE login failed: %v", err)
	}
	if creds.Subject != "user-sub-1" || creds.RefreshToken != "refresh-pkce-1" {
		t.Fatalf("unexpected PKCE credentials: %+v", creds)
	}

	mgr := NewManager(authCfg, store, ManagerOptions{HTTPClient: idp.srv.Client()})
	if err := mgr.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Logout(ctx); err != nil {
		t.Fatalf("logout failed: %v", err)
	}
	idp.mu.Lock()
	revoked := idp.revokedToken
	idp.mu.Unlock()
	if revoked != "refresh-pkce-1" {
		t.Fatalf("expected revocation of refresh-pkce-1, got %q", revoked)
	}
	if _, err := store.Read(Authority(authCfg)); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("expected store cleared on logout, got %v", err)
	}
}
