//go:build linux

package execrunner

import (
	"os/exec"
	"path/filepath"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func probeSandbox(policy string) sandboxSpec {
	bin, err := exec.LookPath("bwrap")
	if err != nil {
		return sandboxSpec{
			facts: SandboxFacts{
				Backend:   "bwrap",
				Available: false,
				Policy:    policy,
				Enforced:  false,
				Detail:    "bubblewrap (bwrap) not installed",
			},
		}
	}
	return sandboxSpec{
		binary: bin,
		facts: SandboxFacts{
			Backend:   "bwrap",
			Available: true,
			Policy:    policy,
			Enforced:  policy != config.SandboxPolicyOff,
		},
	}
}

func (r *Runner) wrapWithSandbox(bin string, args []string, cwd, tempDir string) (string, []string, error) {
	ws := filepath.Clean(r.workspaceRoot)
	st := filepath.Clean(r.stateDir)
	wrapped := []string{
		"--die-with-parent",
		"--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net",
		"--cap-drop", "ALL",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/bin", "/bin",
		"--ro-bind-try", "/sbin", "/sbin",
		"--ro-bind-try", "/lib", "/lib",
		"--ro-bind-try", "/lib64", "/lib64",
		"--ro-bind-try", "/etc/ld.so.cache", "/etc/ld.so.cache",
		"--ro-bind", bin, bin,
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--bind", tempDir, tempDir,
		"--bind", ws, ws,
	}
	// Mask state and config even when placed inside a runtime directory.
	if st != "" && st != "/" {
		wrapped = append(wrapped, "--tmpfs", st)
	}
	if r.configPath != "" {
		wrapped = append(wrapped, "--ro-bind", "/dev/null", filepath.Clean(r.configPath))
	}
	wrapped = append(wrapped, "--chdir", cwd, "--", bin)
	wrapped = append(wrapped, args...)
	return r.sandbox.binary, wrapped, nil
}
