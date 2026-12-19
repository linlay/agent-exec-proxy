package service

import (
	"strings"
	"testing"
)

func TestRenderDefinitions(t *testing.T) {
	plist, err := RenderLaunchdPlist(Spec{
		BinaryPath: "/Library/ZenMind/ExecProxy/bin/agent-exec-proxy",
		ConfigPath: "/Users/lin/Library/Application Support/ZenMind/ExecProxy/proxy.json",
		LogDir:     "/Users/lin/Library/Logs/ZenMind/ExecProxy",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{DarwinLabel, "<string>serve</string>", "Application Support/ZenMind/ExecProxy/proxy.json", "stdout.log"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}

	unit, err := RenderSystemdUnit(Spec{
		BinaryPath:  "/usr/bin/agent-exec-proxy",
		ConfigPath:  "/etc/agent-exec-proxy/proxy.json",
		SystemScope: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ExecStart="/usr/bin/agent-exec-proxy" serve -config "/etc/agent-exec-proxy/proxy.json"`, "WantedBy=multi-user.target", "NoNewPrivileges=yes"} {
		if !strings.Contains(unit, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, unit)
		}
	}
}
