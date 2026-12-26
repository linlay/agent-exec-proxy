package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

func TestCLIInitDevicesAndCheckFlow(t *testing.T) {
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "proxy.json")
	stateDir := t.TempDir()
	wsDir := t.TempDir()

	if code := run([]string{
		"init",
		"-config", cfgPath,
		"-state-dir", stateDir,
		"-workspace-id", "demo",
		"-workspace-root", wsDir,
		"-device-name", "test-dev-box",
	}); code != 0 {
		t.Fatalf("init failed with code %d", code)
	}

	lock, err := state.AcquireLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"devices", "list", "-config", cfgPath}); code == 0 {
		t.Error("directory query should not replace a running registration")
	}
	if code := run([]string{"access", "show", "-config", cfgPath}); code != 0 {
		t.Error("offline access should still work")
	}
	lock.Close()

	// check fails before authorizing at least one controller device.
	if code := run([]string{"check", "-config", cfgPath}); code == 0 {
		t.Fatalf("expected check to fail with empty allowedDevices")
	}

	// Allow a controller device, then check succeeds.
	if code := run([]string{"devices", "allow", "-config", cfgPath, "1a"}); code != 0 {
		t.Fatalf("devices allow failed with code %d", code)
	}
	if code := run([]string{"check", "-config", cfgPath}); code != 0 {
		t.Fatalf("check failed after devices allow with code %d", code)
	}
	if code := run([]string{"doctor", "-config", cfgPath, "-json"}); code != 0 {
		t.Fatalf("doctor failed with code %d", code)
	}
	if code := run([]string{"version", "-json"}); code != 0 {
		t.Fatalf("version failed with code %d", code)
	}

	// Phase 2-4 CLI commands: grant add / list / revoke + audit + IPC sessions / kick.
	if code := run([]string{
		"grant", "add",
		"-config", cfgPath,
		"-kind", "desktop",
		"-device", "1a",
		"-mode", "control",
		"-ttl", "2h",
		"-note", "pairing",
	}); code != 0 {
		t.Fatalf("grant add failed with code %d", code)
	}
	if code := run([]string{"grant", "list", "-config", cfgPath, "-json"}); code != 0 {
		t.Fatalf("grant list failed with code %d", code)
	}
	grants, err := consent.NewGrantStore(stateDir, nil).List(false)
	if err != nil || len(grants) != 1 {
		t.Fatalf("expected 1 persisted grant, got %+v err=%v", grants, err)
	}
	if code := run([]string{"grant", "revoke", "-config", cfgPath, grants[0].ID}); code != 0 {
		t.Fatalf("grant revoke failed with code %d", code)
	}
	if code := run([]string{"audit", "-config", cfgPath, "-json"}); code != 0 {
		t.Fatalf("audit failed with code %d", code)
	}

	// Start local control IPC and exercise `sessions` and `kick`.
	ctrl := consent.NewController(consent.NewGrantStore(stateDir, nil), consent.NewAuditLogger(stateDir, nil), consent.ControllerOptions{RequireExplicitGrant: false})
	stopIPC, err := consent.StartControlServer(t.Context(), stateDir, ctrl)
	if err != nil {
		t.Fatalf("StartControlServer failed: %v", err)
	}
	defer stopIPC()

	_, _, finish := ctrl.StartSession(t.Context(), consent.AuthRequest{
		Kind: consent.KindDesktop, Subject: "sub-1", DeviceID: "1a", Mode: "control", Duration: time.Minute,
	}, "policy", nil)
	defer finish("done")

	if code := run([]string{"sessions", "-config", cfgPath, "-json"}); code != 0 {
		t.Fatalf("sessions failed with code %d", code)
	}
	if code := run([]string{"kick", "-config", cfgPath, "-all", "-reason", "test_cli_kick"}); code != 0 {
		t.Fatalf("kick failed with code %d", code)
	}
	if len(ctrl.ActiveSessions()) != 0 {
		t.Fatalf("expected 0 active sessions after kick, got %d", len(ctrl.ActiveSessions()))
	}

	// Revoking the only controller causes check to fail again.
	if code := run([]string{"devices", "revoke", "-config", cfgPath, "1a"}); code != 0 {
		t.Fatalf("devices revoke failed with code %d", code)
	}
	if code := run([]string{"check", "-config", cfgPath}); code == 0 {
		t.Fatalf("expected check to fail after revoking last controller")
	}
}

func TestAccessReplacesLocalPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.json")
	if run([]string{"init", "-config", path, "-state-dir", t.TempDir(), "-workspace-root", t.TempDir()}) != 0 {
		t.Fatal("init")
	}
	if run([]string{"access", "show", "-config", path}) != 0 {
		t.Fatal("show before login")
	}
	if run([]string{"devices", "allow", "-config", path, "1a"}) != 0 {
		t.Fatal("allow")
	}
	set := func(list string) int { return run([]string{"access", "set", "-config", path, "-tools", list}) }
	for _, name := range []string{"exec", "edit", "write", "search", "read", "none"} {
		if set(name) != 0 || set("read,unknown") == 0 || set("") == 0 {
			t.Fatal("invalid argument handling")
		}
		cfg, err := config.Load(path)
		if err != nil || len(cfg.AllowedDevices) != 1 || cfg.AllowedDevices[0] != "1a" ||
			cfg.ReadEnabled() != (name == "read") || cfg.SearchEnabled() != (name == "search") ||
			cfg.WriteEnabled() != (name == "write") || cfg.EditEnabled() != (name == "edit") ||
			cfg.ExecEnabled() != (name == "exec") || cfg.WantsExecProtocol() != (name != "read" && name != "none") {
			t.Fatalf("permission mismatch %s %v %+v", name, err, cfg.Workspace)
		}
	}
}
