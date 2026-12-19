//go:build windows

package execrunner

import (
	"errors"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func probeSandbox(policy string) sandboxSpec {
	// Windows Job Objects enforce process-tree termination but do not enforce
	// full filesystem sandboxing, so policy=required fails closed by design.
	return sandboxSpec{
		facts: SandboxFacts{
			Backend:   "job_object",
			Available: false,
			Policy:    policy,
			Enforced:  false,
			Detail:    "Win32 Job Object provides process-tree cleanup only; set exec.sandbox.policy to best_effort or off to allow unsandboxed Windows commands",
		},
	}
}

func (r *Runner) wrapWithSandbox(bin string, args []string, _, _ string) (string, []string, error) {
	if r.cfg.Sandbox.Policy == config.SandboxPolicyRequired {
		return "", nil, errors.New("filesystem sandbox unavailable on Windows")
	}
	return bin, args, nil
}
