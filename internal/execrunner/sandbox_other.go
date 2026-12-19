//go:build !darwin && !linux && !windows

package execrunner

import "errors"

func probeSandbox(policy string) sandboxSpec {
	return sandboxSpec{
		facts: SandboxFacts{
			Backend:   "none",
			Available: false,
			Policy:    policy,
			Enforced:  false,
			Detail:    "OS sandbox unsupported on this platform",
		},
	}
}

func (r *Runner) wrapWithSandbox(bin string, args []string, _, _ string) (string, []string, error) {
	return "", nil, errors.New("sandbox unsupported")
}
