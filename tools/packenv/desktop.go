package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

// Read only the public fields the controller consumes. Never bundle desktop-init,
// its service settings or arbitrary files from the Desktop environment.
func desktopEnvironment(dir, brands, gateway string) (config.Environment, error) {
	var env config.Environment
	dir = filepath.Clean(dir)
	env.ID = strings.TrimPrefix(filepath.Base(dir), "env.")
	switch env.ID {
	case "zenmind", "cutej-dev", "cutej-prod":
	default:
		return env, fmt.Errorf("unsupported Desktop environment %q", env.ID)
	}
	brandID, _, _ := strings.Cut(env.ID, "-")
	var brand struct {
		ProductName string
		Environment struct {
			Packages []string
			AuthMode string
		}
	}
	if err := readJSON(filepath.Join(brands, brandID, "brand.json"), &brand); err != nil {
		return env, err
	}
	env.Brand = brand.ProductName
	var init struct {
		SSO struct {
			AuthMode, BrowserMode, Issuer, ClientID, AuthorizeURL, TokenURL, JWKSURL, RevocationURL string
			BrowserOrigin, LoginURL, LogoutURL                                                      string
			LoginCompletionURLs                                                                     []string
			AppendLoginState                                                                        bool
			BrowserSession, TokenRefresh                                                            struct{ URL string }
			TokenExchange                                                                           struct{ URL, BusinessTokenPath string }
			UserInfo                                                                                struct{ URL, AccountIDPath, NamePath, EmailPath string }
		}
	}
	if err := readJSON(filepath.Join(dir, "desktop-init.json"), &init); err != nil {
		return env, err
	}
	s := init.SSO
	if env.Brand == "" || !slices.Contains(brand.Environment.Packages, env.ID) || brand.Environment.AuthMode != s.AuthMode {
		return env, errors.New("environment does not match Desktop brand or login mode")
	}
	switch s.AuthMode {
	case config.AuthOIDC:
		if s.BrowserMode != "system" || s.UserInfo.AccountIDPath != "sub" {
			return env, errors.New("unsupported native OIDC browser or account mapping")
		}
		env.Auth = config.AuthConfig{
			AuthMode: s.AuthMode, Issuer: s.Issuer, ClientID: s.ClientID,
			AuthorizeURL: s.AuthorizeURL, TokenURL: s.TokenURL, JWKSURL: s.JWKSURL,
			RevocationURL: s.RevocationURL, UserInfoURL: s.UserInfo.URL,
			Scope: "openid email profile", RedirectURI: "http://127.0.0.1:39000/api/auth/oidc/callback",
		}
	case config.AuthCookieExchange:
		if s.BrowserMode != "embedded" || len(s.LoginCompletionURLs) != 1 || s.AppendLoginState {
			return env, errors.New("unsupported embedded login configuration")
		}
		endpoint := func(raw string) string {
			if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
				return s.BrowserOrigin + raw
			}
			return raw
		}
		env.Auth = config.AuthConfig{
			AuthMode: s.AuthMode, BrowserOrigin: s.BrowserOrigin, LoginURL: endpoint(s.LoginURL),
			CompletionURL: endpoint(s.LoginCompletionURLs[0]), SessionURL: endpoint(s.BrowserSession.URL),
			TokenURL: endpoint(s.TokenExchange.URL), BusinessTokenPath: s.TokenExchange.BusinessTokenPath,
			RefreshURL: endpoint(s.TokenRefresh.URL), LogoutURL: endpoint(s.LogoutURL),
			UserInfoURL: endpoint(s.UserInfo.URL), AccountIDPath: s.UserInfo.AccountIDPath,
			NamePath: s.UserInfo.NamePath, EmailPath: s.UserInfo.EmailPath,
		}
	default:
		return env, errors.New("unsupported Desktop login mode")
	}
	// Device gateways are deployed separately from Desktop sign-in. Require
	// the release target explicitly, even when Desktop has a legacy gateway.
	env.GatewayURL = gateway
	err := env.Validate()
	return env, err
}

func readJSON(path string, target any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}
