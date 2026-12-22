package execrunner

import (
	"strings"
	"testing"
)

func TestLinuxSandbox(t *testing.T) {
	r := Runner{workspaceRoot: "/home/dev/project", stateDir: "/home/dev/state", configPath: "/etc/proxy.json"}
	_, args, err := r.wrapWithSandbox("/bin/bash", nil, r.workspaceRoot, "/tmp/exec")
	if err != nil {
		t.Fatal(err)
	}
	cmd := strings.Join(args, " ")
	if strings.Contains(cmd, "--ro-bind / /") || strings.Contains(cmd, "--bind /home /home") {
		t.Fatal("host filesystem exposed")
	}
	for _, want := range []string{"--unshare-net", "--unshare-user", "--unshare-pid", "--cap-drop ALL", "--bind /home/dev/project /home/dev/project", "--tmpfs /home/dev/state", "--ro-bind /dev/null /etc/proxy.json"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("missing %s in %s", want, cmd)
		}
	}
}
