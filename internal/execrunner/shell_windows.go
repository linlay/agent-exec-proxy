//go:build windows

package execrunner

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func probeShell(explicit string) shellSpec {
	var bin string
	if explicit != "" {
		bin = explicit
	} else {
		if found, err := exec.LookPath("pwsh.exe"); err == nil {
			bin = found
		} else if found, err := exec.LookPath("powershell.exe"); err == nil {
			bin = found
		}
	}
	if bin == "" {
		return shellSpec{facts: ShellFacts{Dialect: "unknown", Available: false}}
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	base := filepath.Base(bin)
	lower := strings.ToLower(base)
	dialect := "powershell"
	args := []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command"}
	if strings.Contains(lower, "pwsh") {
		dialect = "pwsh"
	} else if strings.Contains(lower, "bash") {
		dialect = "bash"
		args = []string{"--noprofile", "--norc", "-o", "pipefail", "-c"}
	}
	return shellSpec{
		executable: bin,
		facts: ShellFacts{
			Dialect:          dialect,
			ExecutableName:   base,
			ExecutableSHA256: fileSHA256(bin),
			Version:          probeWindowsShellVersion(bin, dialect),
			ArgsTemplate:     args,
			Available:        true,
		},
	}
}

func probeWindowsShellVersion(bin, dialect string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch dialect {
	case "pwsh":
		cmd = exec.CommandContext(ctx, bin, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$PSVersionTable.PSVersion.ToString()")
	case "powershell":
		cmd = exec.CommandContext(ctx, bin, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$PSVersionTable.PSVersion.ToString()")
	default:
		cmd = exec.CommandContext(ctx, bin, "--version")
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if len(first) > 120 {
		first = first[:120]
	}
	return first
}
