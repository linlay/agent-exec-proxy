package config

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestControllerDeployments(t *testing.T) {
	before := bundledOverride
	t.Cleanup(func() { bundledOverride = before })
	paths := map[string]bool{}
	bundles := map[string]bool{}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	for _, tc := range []struct{ id, brand, gateway, mode, login string }{
		{"zenmind", "ZenMind", "https://bot-gateway.zenmind.cc", AuthOIDC, "https://www.zenmind.cc"},
		{"cutej-dev", "CuteJ", "https://bot-gateway-dev.cutej.cc", AuthCookieExchange, "https://ai.qiuer.net"},
		{"cutej-prod", "CuteJ", "https://bot-gateway.cutej.cc", AuthCookieExchange, "https://ai.gtjaqh.net"},
	} {
		env, err := LoadEnvironment("env." + tc.id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if env.ID != tc.id || env.ProductName() != tc.brand+" 执行控制器" || env.GatewayURL != tc.gateway || env.Auth.AuthMode != tc.mode ||
			env.Auth.Issuer+env.Auth.BrowserOrigin != tc.login || bundles[env.BundleID()] {
			t.Fatalf("unexpected package identity for %s", tc.id)
		}
		bundles[env.BundleID()] = true
		data, _ := json.Marshal(env)
		bundledOverride = base64.RawStdEncoding.EncodeToString(data)
		p, err := DefaultPaths(false)
		if err != nil {
			t.Fatal(err)
		}
		if paths[p.ConfigFile] || paths[p.StateDir] || paths[p.LogDir] {
			t.Fatal("deployments share profile paths")
		}
		paths[p.ConfigFile], paths[p.StateDir], paths[p.LogDir] = true, true, true
		cfg, err := LoadLoginConfig(p.ConfigFile, true)
		if err != nil {
			t.Fatalf("%s initial login: %v", tc.id, err)
		}
		// macOS temporary homes under /var resolve to /private/var.
		wantState, err := filepath.EvalSymlinks(p.StateDir)
		if err != nil || cfg.Auth != env.Auth || cfg.GatewayURL != tc.gateway || cfg.Brand != tc.brand || cfg.StateDir != wantState {
			t.Fatalf("%s initial login: %v", tc.id, err)
		}
	}
}

func TestCookieProfileBoundaries(t *testing.T) {
	env, err := LoadEnvironment("env.cutej-dev.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Environment){
		func(e *Environment) { e.Auth.TokenURL = "https://elsewhere.test/exchange" },
		func(e *Environment) { e.Auth.RefreshURL = "https://elsewhere.test/refresh" },
		func(e *Environment) { e.Auth.SessionURL += "?token=private" },
		func(e *Environment) { e.Auth.UserInfoURL = "https://ai.qiuer.net.evil.test/account" },
		func(e *Environment) { e.Auth.BusinessTokenPath = "refresh_token" },
		func(e *Environment) { e.Auth.AuthMode = "" },
		func(e *Environment) { e.Auth.ClientID = "mixed" },
		func(e *Environment) { e.ID = "../other" },
	} {
		bad := env
		change(&bad)
		if err := bad.Validate(); err == nil {
			t.Fatalf("accepted invalid deployment %+v", bad)
		}
	}
}

func TestLocalBuildIsolatesControllerData(t *testing.T) {
	before, suffix := bundledOverride, localSuffix
	t.Cleanup(func() { bundledOverride, localSuffix = before, suffix })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	for _, name := range []string{"zenmind", "cutej-dev", "cutej-prod"} {
		env, err := LoadEnvironment("env." + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		bundledOverride = base64.RawStdEncoding.EncodeToString(data)
		localSuffix = ""
		id := env.BundleID()
		installed, err := DefaultPaths(false)
		if err != nil {
			t.Fatal(err)
		}
		localSuffix = ".local"
		local, err := DefaultPaths(false)
		if err != nil {
			t.Fatal(err)
		}
		if env.BundleID() != id+".local" || installed.ConfigFile == local.ConfigFile ||
			installed.StateDir == local.StateDir || installed.LogDir == local.LogDir {
			t.Fatalf("local %s shares an identifier or directory with the installed app", name)
		}
	}
}
