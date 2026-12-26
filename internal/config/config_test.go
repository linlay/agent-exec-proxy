package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		GatewayURL:     "https://gateway.example.com",
		DeviceName:     "dev-box-b",
		AllowedDevices: []string{"1a"},
		StateDir:       t.TempDir(),
		Auth: AuthConfig{
			Issuer:             "https://www.zenmind.cc",
			ClientID:           "zenmind-exec-proxy",
			DeviceAuthorizeURL: "https://www.zenmind.cc/oauth2/device_authorization",
			AuthorizeURL:       "https://www.zenmind.cc/oauth2/authorize",
			TokenURL:           "https://www.zenmind.cc/oauth2/token",
			JWKSURL:            "https://www.zenmind.cc/.well-known/jwks.json",
			UserInfoURL:        "https://www.zenmind.cc/api/userinfo",
			RevocationURL:      "https://www.zenmind.cc/oauth2/revoke",
		},
		Workspace: WorkspaceConfig{
			ID:   "demo",
			Root: t.TempDir(),
		},
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultsAndStrictValidation(t *testing.T) {
	base := sampleConfig(t)
	cfgPath := filepath.Join(t.TempDir(), "proxy.json")
	writeJSON(t, cfgPath, base)

	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("unexpected load error: %v", err)
	}
	if !loaded.ReadEnabled() || loaded.SearchEnabled() || loaded.EditEnabled() || loaded.WantsExecProtocol() || loaded.WriteEnabled() || loaded.ExecEnabled() || loaded.WantsRemoteProtocol() {
		t.Fatalf("unexpected default permissions: read=%t write=%t exec=%t remote=%t",
			loaded.ReadEnabled(), loaded.WriteEnabled(), loaded.ExecEnabled(), loaded.WantsRemoteProtocol())
	}
	if loaded.Exec.Sandbox.Policy != SandboxPolicyRequired || loaded.Receipts.TTLHours != DefaultReceiptTTLHours || loaded.Auth.Scope != DefaultScope {
		t.Fatalf("unexpected defaults: %+v", loaded)
	}
	if !loaded.ConsentRequired() || loaded.Remote.FileTransfer.Scope != TransferScopeWorkspaceOnly {
		t.Fatalf("unexpected remote defaults: %+v", loaded.Remote)
	}

	// Reject legacy tokenFile field explicitly.
	legacy := map[string]any{
		"gatewayUrl":     base.GatewayURL,
		"deviceName":     base.DeviceName,
		"allowedDevices": base.AllowedDevices,
		"stateDir":       base.StateDir,
		"tokenFile":      filepath.Join(t.TempDir(), "token"),
		"auth":           base.Auth,
		"workspace":      base.Workspace,
	}
	writeJSON(t, cfgPath, legacy)
	if _, err := Load(cfgPath); err == nil || !strings.Contains(err.Error(), "tokenFile") {
		t.Fatalf("expected legacy tokenFile rejection, got %v", err)
	}

	// Empty allowedDevices allowed only for management commands, rejected for serve.
	unpaired := base
	unpaired.AllowedDevices = []string{}
	writeJSON(t, cfgPath, unpaired)
	if _, err := Load(cfgPath); err == nil {
		t.Fatal("expected serve load to reject empty allowedDevices")
	}
	if _, err := LoadForManagement(cfgPath); err != nil {
		t.Fatalf("expected management load to accept empty allowedDevices: %v", err)
	}

	// Valid Phase 2-4 remote configuration passes strict validation.
	transferBox := t.TempDir()
	headlessDir := t.TempDir()
	full := base
	full.Remote.Telemetry.Enabled = true
	full.Remote.Desktop = DesktopConfig{ViewEnabled: true, ControlEnabled: true, RFBAddress: "127.0.0.1:5900", MaxSessionMinutes: 20}
	full.Remote.FileTransfer = FileTransferConfig{UploadEnabled: true, DownloadEnabled: true, Scope: TransferScopeTransferBox, TransferBoxDir: transferBox}
	full.Remote.SSH = SSHConfig{Enabled: true, AllowedUsers: []string{"dev"}, MaxSessionMinutes: 30}
	full.Remote.Browser = BrowserConfig{Enabled: true, HeadlessDir: headlessDir}
	full.Remote.ComputerUse = ComputerUseConfig{Enabled: true, AllowedApps: []string{"Visual Studio Code"}}
	writeJSON(t, cfgPath, full)
	if got, err := Load(cfgPath); err != nil || !got.WantsRemoteProtocol() {
		t.Fatalf("expected valid Phase 2-4 remote config, got err=%v", err)
	}

	// Invalid variations.
	badCases := []func(*Config){
		func(c *Config) { c.GatewayURL = "http://gateway.example.com" },
		func(c *Config) { c.GatewayURL = "https://gateway.example.com/path" },
		func(c *Config) { c.GatewayURL = "https://u:p@gateway.example.com" },
		func(c *Config) { c.AllowedDevices = []string{"*"} },
		func(c *Config) { c.AllowedDevices = []string{"1a", "1a"} },
		func(c *Config) { c.Auth.Issuer = "http://www.zenmind.cc" },
		func(c *Config) { c.Auth.ClientID = "" },
		func(c *Config) { c.Auth.DeviceAuthorizeURL = ""; c.Auth.AuthorizeURL = "" },
		func(c *Config) { c.Auth.JWKSURL = ""; c.Auth.WellKnownURL = "" },
		func(c *Config) { c.Auth.TokenURL = "https://www.zenmind.cc/token?x=1" },
		func(c *Config) { c.Workspace.ID = "../bad" },
		func(c *Config) { c.Workspace.Root = string(filepath.Separator) },
		func(c *Config) { c.Workspace.Root = `\\server\share` },
		func(c *Config) { c.StateDir = c.Workspace.Root },
		func(c *Config) { c.Workspace.Root = filepath.Dir(cfgPath) },
		func(c *Config) { c.StateDir = filepath.Dir(cfgPath) },
		func(c *Config) { c.Workspace.Search.RipgrepPath = "relative/rg" },
		func(c *Config) { c.Workspace.Write.DenyGlobs = []string{"["} },
		func(c *Config) { c.Exec.MaxTimeoutSeconds = 121 },
		func(c *Config) { c.Exec.Sandbox.Policy = "invalid" },
		// Remote Phase 2-4 invalid policies:
		func(c *Config) { c.Remote.Desktop.RFBAddress = "10.0.0.5:5900" },
		func(c *Config) {
			c.Remote.FileTransfer.UploadEnabled = true
			c.Remote.FileTransfer.Scope = TransferScopeTransferBox
		},
		func(c *Config) { c.Remote.FileTransfer.TransferBoxDir = c.StateDir },
		func(c *Config) { c.Remote.SSH.Enabled = true; c.Remote.SSH.AllowedUsers = nil },
		func(c *Config) { c.Remote.SSH.Enabled = true; c.Remote.SSH.AllowedUsers = []string{"root"} },
		func(c *Config) { c.Remote.Browser.Enabled = true },
	}
	for i, mutate := range badCases {
		cfg := base
		mutate(&cfg)
		writeJSON(t, cfgPath, cfg)
		if _, err := Load(cfgPath); err == nil {
			t.Errorf("case %d accepted invalid config: %+v", i, cfg)
		}
	}
}

func TestDefaultPathsAllPlatforms(t *testing.T) {
	for _, goos := range []string{"darwin", "linux", "windows"} {
		for _, sys := range []bool{false, true} {
			p, err := defaultPathsForOS(goos, sys)
			if err != nil {
				t.Fatalf("%s sys=%t: %v", goos, sys, err)
			}
			if p.ConfigFile == "" || p.StateDir == "" || p.LogDir == "" {
				t.Fatalf("%s sys=%t: incomplete paths %+v", goos, sys, p)
			}
		}
	}
}
