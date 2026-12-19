package main

import (
	"path/filepath"
	"testing"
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

	// Revoking the only controller causes check to fail again.
	if code := run([]string{"devices", "revoke", "-config", cfgPath, "1a"}); code != 0 {
		t.Fatalf("devices revoke failed with code %d", code)
	}
	if code := run([]string{"check", "-config", cfgPath}); code == 0 {
		t.Fatalf("expected check to fail after revoking last controller")
	}
}
