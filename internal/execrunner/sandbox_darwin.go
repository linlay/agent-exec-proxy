//go:build darwin

package execrunner

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func probeSandbox(policy string) sandboxSpec {
	bin, err := exec.LookPath("/usr/bin/sandbox-exec")
	if err != nil {
		return sandboxSpec{
			facts: SandboxFacts{
				Backend:   "seatbelt",
				Available: false,
				Policy:    policy,
				Enforced:  false,
				Detail:    "sandbox-exec not found",
			},
		}
	}
	return sandboxSpec{
		binary: bin,
		facts: SandboxFacts{
			Backend:   "seatbelt",
			Available: true,
			Policy:    policy,
			Enforced:  policy != config.SandboxPolicyOff,
		},
	}
}

func (r *Runner) wrapWithSandbox(bin string, args []string, _, tempDir string) (string, []string, error) {
	ws := resolveRealPath(r.workspaceRoot)
	tmp := resolveRealPath(tempDir)
	st := resolveRealPath(r.stateDir)
	cfg := ""
	if r.configPath != "" {
		cfg = resolveRealPath(r.configPath)
	}

	var sb strings.Builder
	sb.WriteString("(version 1)\n")
	sb.WriteString("(allow default)\n")
	sb.WriteString("(deny network*)\n")
	sb.WriteString("(deny file-read*)\n")
	sb.WriteString("(import \"dyld-support.sb\")\n")
	sb.WriteString("(allow file-read-metadata)\n")
	sb.WriteString("(allow file-read* (subpath \"/bin\") (subpath \"/sbin\") (subpath \"/usr\") (subpath \"/System/Library\") (subpath \"/private/var/db/timezone\") (subpath \"/dev\") (literal \"/private/etc/localtime\"))\n")
	fmt.Fprintf(&sb, "(allow file-read* (literal %s) (subpath %s) (subpath %s))\n", sbplQuote(bin), sbplQuote(ws), sbplQuote(tmp))
	sb.WriteString("(deny file-write*)\n")
	sb.WriteString("(allow file-write*\n")
	sb.WriteString("  (literal \"/dev/null\")\n")
	sb.WriteString("  (literal \"/dev/zero\")\n")
	sb.WriteString("  (literal \"/dev/tty\")\n")
	sb.WriteString("  (literal \"/dev/dtracehelper\")\n")
	sb.WriteString("  (literal \"/dev/stdout\")\n")
	sb.WriteString("  (literal \"/dev/stderr\")\n")
	sb.WriteString("  (regex #\"^/dev/fd/\"))\n")
	if ws != "" {
		fmt.Fprintf(&sb, "(allow file-write* (subpath %s))\n", sbplQuote(ws))
	}
	if tmp != "" {
		fmt.Fprintf(&sb, "(allow file-write* (subpath %s))\n", sbplQuote(tmp))
	}
	if st != "" {
		fmt.Fprintf(&sb, "(deny file-write* (subpath %s))\n", sbplQuote(st))
		fmt.Fprintf(&sb, "(deny file-read* (subpath %s))\n", sbplQuote(st))
	}
	if cfg != "" {
		fmt.Fprintf(&sb, "(deny file-write* (literal %s))\n", sbplQuote(cfg))
		fmt.Fprintf(&sb, "(deny file-read* (literal %s))\n", sbplQuote(cfg))
	}

	wrapped := make([]string, 0, len(args)+4)
	wrapped = append(wrapped, "-p", sb.String(), "--", bin)
	wrapped = append(wrapped, args...)
	return r.sandbox.binary, wrapped, nil
}

func resolveRealPath(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

func sbplQuote(s string) string {
	repl := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + repl.Replace(s) + `"`
}
