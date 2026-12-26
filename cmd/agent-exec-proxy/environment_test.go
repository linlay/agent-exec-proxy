package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func isolatedUser(t *testing.T) config.Paths {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, home)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	paths, err := config.DefaultPaths(false)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestLoginInitializesOnlyFreshUserProfile(t *testing.T) {
	paths := isolatedUser(t)
	if _, err := config.LoadLoginConfig(paths.ConfigFile, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing explicit profile: %v", err)
	}
	cfg, err := config.LoadLoginConfig(paths.ConfigFile, true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Brand != "ZenMind" || cfg.GatewayURL != "https://bot-gateway.zenmind.cc" || cfg.Auth.ClientID != "zenmind-desktop" ||
		cfg.Auth.Issuer != "https://www.zenmind.cc" || cfg.Auth.AuthorizeURL != cfg.Auth.Issuer+"/oauth2/authorize" ||
		cfg.Auth.JWKSURL != cfg.Auth.Issuer+"/oauth2/jwks" || cfg.Auth.DeviceAuthorizeURL != "" ||
		cfg.Auth.Scope != "openid email profile" {
		t.Fatal("unexpected built-in ZenMind connection settings")
	}
	callback, err := url.Parse(cfg.Auth.RedirectURI)
	if err != nil || callback.Hostname() != "127.0.0.1" || callback.Port() == "" || callback.Path != "/api/auth/oidc/callback" {
		t.Fatalf("manual login needs a loopback callback with an explicit port: %q", cfg.Auth.RedirectURI)
	}
	entries, err := os.ReadDir(cfg.Workspace.Root)
	if err != nil || len(entries) != 0 || len(cfg.AllowedDevices) != 0 || !cfg.ReadEnabled() ||
		cfg.WantsExecProtocol() || cfg.WantsRemoteProtocol() {
		t.Fatalf("fresh workspace must be empty, read-only and unpaired: %v", err)
	}
	if _, err := config.Load(paths.ConfigFile); err == nil {
		t.Fatal("unpaired proxy can serve")
	}
	cfg.DeviceName = "preserve me"
	if err := config.Save(paths.ConfigFile, cfg); err != nil {
		t.Fatal(err)
	}
	if got, err := config.LoadLoginConfig(paths.ConfigFile, true); err != nil || got.DeviceName != cfg.DeviceName {
		t.Fatalf("existing config replaced on login: %v", err)
	}
}

func TestLoginDoesNotAdoptOrOverwriteLocalData(t *testing.T) {
	for _, item := range []string{"state", "workspace", "config"} {
		t.Run(item, func(t *testing.T) {
			paths := isolatedUser(t)
			path := paths.ConfigFile
			switch item {
			case "state":
				path = filepath.Join(paths.StateDir, "existing")
			case "workspace":
				path = filepath.Join(filepath.Dir(path), "workspace", "existing")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("preserve me"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.LoadLoginConfig(paths.ConfigFile, true); err == nil {
				t.Fatal("login unexpectedly created a profile")
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "preserve me" {
				t.Fatal("existing data changed")
			}
			if item == "workspace" {
				if _, err := os.Stat(paths.StateDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed login left a partial state directory")
				}
			}
		})
	}
}

func TestInitEnvironmentAndCustomIssuer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.json")
	args := []string{"init", "-config", path, "-state-dir", t.TempDir(), "-workspace-root", t.TempDir(), "-device-name", "test"}
	envFile := filepath.Join(t.TempDir(), "env.json")
	env := config.Environment{
		Brand:      "团队 A",
		GatewayURL: "https://gateway.example.test",
		Auth: config.AuthConfig{
			Issuer: "https://id.example.test", ClientID: "native-test", Scope: "openid",
			DeviceAuthorizeURL: "https://id.example.test/device", TokenURL: "https://id.example.test/token",
			WellKnownURL: "https://id.example.test/discovery", UserInfoURL: "https://id.example.test/me",
		},
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{`"allowedDevices":["1a"]`, `"stateDir":"/tmp"`, `"auth":{"clientSecret":"secret"}`} {
		invalid := []byte("{" + extra + "," + string(raw[1:]))
		if err := os.WriteFile(envFile, invalid, 0o600); err != nil {
			t.Fatal(err)
		}
		if run(append(args, "-env", envFile)) == 0 {
			t.Fatal("environment accepted private or device-specific settings")
		}
	}
	if err := os.WriteFile(envFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if run(append(args, "-env", envFile, "-issuer", "https://other.example.test")) == 0 {
		t.Fatal("accepted mismatched issuer and endpoints")
	}
	if run(append(args, "-env", envFile)) != 0 {
		t.Fatal("init from environment")
	}
	if err := os.Remove(envFile); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForManagement(path)
	if err != nil || cfg.Brand != env.Brand || cfg.GatewayURL != env.GatewayURL || cfg.Auth.Scope != "openid" || cfg.Auth.ClientID != env.Auth.ClientID ||
		cfg.Auth.DeviceAuthorizeURL != env.Auth.DeviceAuthorizeURL || cfg.Auth.AuthorizeURL != "" || cfg.Auth.JWKSURL != "" {
		t.Fatalf("custom environment should be self-contained: %v", err)
	}
	if run(append(args, "-force", "-issuer", "https://custom.test/", "-client-id", "my-client", "-scope", "openid")) != 0 {
		t.Fatal("explicit issuer")
	}
	cfg, err = config.LoadForManagement(path)
	if err != nil || cfg.Auth.TokenURL != "https://custom.test/oauth2/token" ||
		cfg.Auth.DeviceAuthorizeURL != "https://custom.test/oauth2/device_authorization" ||
		cfg.Auth.ClientID != "my-client" || cfg.Auth.Scope != "openid" {
		t.Fatalf("standalone issuer configuration: %v", err)
	}
}
