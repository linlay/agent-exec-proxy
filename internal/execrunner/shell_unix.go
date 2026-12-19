//go:build unix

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
	var err error
	if explicit != "" {
		bin = explicit
	} else {
		for _, candidate := range []string{"/bin/bash", "/usr/bin/bash"} {
			if found, lookErr := exec.LookPath(candidate); lookErr == nil {
				bin = found
				break
			}
		}
		if bin == "" {
			bin, err = exec.LookPath("bash")
			if err != nil {
				bin, _ = exec.LookPath("/bin/sh")
			}
		}
	}
	if bin == "" {
		return shellSpec{facts: ShellFacts{Dialect: "unknown", Available: false}}
	}
	resolved, err := filepath.EvalSymlinks(bin)
	if err == nil {
		bin = resolved
	}
	base := filepath.Base(bin)
	dialect := "sh"
	args := []string{"-c"}
	if strings.Contains(strings.ToLower(base), "bash") {
		dialect = "bash"
		args = []string{"--noprofile", "--norc", "-o", "pipefail", "-c"}
	}
	ver := probeShellVersion(bin, dialect)
	return shellSpec{
		executable: bin,
		facts: ShellFacts{
			Dialect:          dialect,
			ExecutableName:   base,
			ExecutableSHA256: fileSHA256(bin),
			Version:          ver,
			ArgsTemplate:     args,
			Available:        true,
		},
	}
}

func probeShellVersion(bin, dialect string) string {
	if dialect != "bash" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if len(first) > 120 {
		first = first[:120]
	}
	return first
}
