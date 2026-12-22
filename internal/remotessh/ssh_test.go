package remotessh

import (
	"runtime"
	"testing"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

func TestSSHAuthorizationAndPlatformGuard(t *testing.T) {
	stateDir := t.TempDir()
	grants := consent.NewGrantStore(stateDir, nil)
	audit := consent.NewAuditLogger(stateDir, nil)
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{RequireExplicitGrant: true})

	mgr := NewManager("https://gateway.example.com", config.SSHConfig{
		Enabled:      true,
		AllowedUsers: []string{"dev"},
	}, ctrl, nil)

	desc := mgr.Describe()
	if desc.Supported != (runtime.GOOS == "linux") || desc.Mode != config.SSHModePTY {
		t.Fatalf("unexpected describe: %+v", desc)
	}

	_, err := mgr.Open(t.Context(), Actor{Subject: "sub-1", DeviceID: "1a"}, OpenRequest{
		TicketURL: "https://gateway.example.com/stream?ticket=1",
		Mode:      config.SSHModePTY,
		User:      "root",
	})
	if err == nil {
		t.Fatal("expected error for root or unsupported platform")
	}
	if runtime.GOOS == "linux" && err.Error() != "ssh_user_forbidden" {
		t.Fatalf("expected ssh_user_forbidden on linux, got %v", err)
	}
	if runtime.GOOS == "linux" {
		if _, err := mgr.Open(t.Context(), Actor{}, OpenRequest{Mode: "tunnel", User: "dev"}); err == nil || err.Error() != "invalid_ssh_mode" {
			t.Fatalf("unexpected mode accepted: %v", err)
		}
	}
	if runtime.GOOS != "linux" && err.Error() != "ssh_unsupported_platform" {
		t.Fatalf("expected ssh_unsupported_platform on %s, got %v", runtime.GOOS, err)
	}
}
