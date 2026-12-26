package identity

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func TestCookieLoginAndRefresh(t *testing.T) {
	ctx := context.Background()
	provider := newMockOIDP(t)
	now := time.Now()
	token := func(exp time.Time) string {
		return provider.sign(map[string]any{"sub": "gateway-user", "iss": "https://id.test", "aud": "controller", "exp": exp.Unix()})
	}
	first, renewed := token(now.Add(time.Hour)), token(now.Add(2*time.Hour))
	account := 987654
	unavailable := false
	mock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("browser cookies leaked")
		}
		switch r.URL.Path {
		case "/profile":
			bearer := r.Header.Get("Authorization")
			if bearer != "Bearer "+first && bearer != "Bearer "+renewed {
				t.Error("wrong business token")
			}
			if unavailable {
				w.WriteHeader(503)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"staffno": account, "name": "测试账号", "staffemail": "a@test.invalid"}})
		case "/refresh":
			if r.Method != "POST" || r.Header.Get("Authorization") != "" || r.FormValue("client_id") != "" || r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") == "" {
				t.Error("invalid refresh request")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id_token": renewed, "refresh_token": "new-refresh"})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer mock.Close()
	cfg := config.AuthConfig{AuthMode: config.AuthCookieExchange, BrowserOrigin: mock.URL, TokenURL: mock.URL + "/exchange", RefreshURL: mock.URL + "/refresh", UserInfoURL: mock.URL + "/profile",
		BusinessTokenPath: "id_token", AccountIDPath: "data.staffno", NamePath: "data.name", EmailPath: "data.staffemail"}
	store := NewCredentialStore(t.TempDir())
	opts := LoginOptions{HTTPClient: mock.Client(), ExpectedSubject: "gateway-user"}
	login := func(ctx context.Context, c config.AuthConfig) ([]byte, error) {
		return json.Marshal(map[string]string{"id_token": first, "access_token": "not-the-business-token", "refresh_token": "initial"})
	}
	unavailable = true
	if _, err := LoginCookieExchange(ctx, cfg, store, opts, login); !errors.Is(err, ErrTemporarilyDown) {
		t.Fatal("accepted unconfirmed account", err)
	}
	if _, err := store.Read(Authority(cfg)); !errors.Is(err, ErrNoCredentials) {
		t.Fatal("premature credential publication")
	}
	unavailable = false
	c, err := LoginCookieExchange(ctx, cfg, store, opts, login)
	if err != nil || c.AccessToken != first || c.AccountID != "987654" || c.Subject != "gateway-user" || c.Name != "测试账号" || c.Email != "a@test.invalid" {
		t.Fatal("bad initial exchange", err)
	}
	m := NewManager(cfg, store, ManagerOptions{HTTPClient: mock.Client()})
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	unavailable = true
	if _, err := m.Refresh(ctx); !errors.Is(err, ErrTemporarilyDown) {
		t.Fatal(err)
	}
	saved, err := store.Read(Authority(cfg))
	if err != nil || saved.RefreshToken != "new-refresh" || saved.AccessToken != first {
		t.Fatal("rotation must survive UserInfo failure without publishing unverified bearer")
	}
	unavailable = false
	if _, err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if business, sub, ok := m.CurrentToken(); !ok || sub != "gateway-user" || business != renewed {
		t.Fatal("wrong token after refresh")
	}
	account++
	if _, err := m.Refresh(ctx); !errors.Is(err, ErrIdentityChanged) {
		t.Fatal("accepted another account", err)
	}
	if _, _, ok := m.CurrentToken(); ok {
		t.Fatal("retained changed identity")
	}
	if _, err := store.Read(Authority(cfg)); !errors.Is(err, ErrNoCredentials) {
		t.Fatal("disk credentials retained")
	}
}
