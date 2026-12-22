//go:build linux

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/state"
)

func unitPath(systemScope bool) (string, error) {
	if systemScope {
		return filepath.Join("/etc/systemd/system", LinuxUnitName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	cfgRoot := os.Getenv("XDG_CONFIG_HOME")
	if cfgRoot == "" {
		cfgRoot = filepath.Join(home, ".config")
	}
	return filepath.Join(cfgRoot, "systemd", "user", LinuxUnitName), nil
}

func systemctlArgs(systemScope bool, args ...string) []string {
	if systemScope {
		return args
	}
	return append([]string{"--user"}, args...)
}

func runSystemctl(systemScope bool, args ...string) (string, error) {
	out, err := exec.Command("systemctl", systemctlArgs(systemScope, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func Install(spec Spec) error {
	if spec.SystemScope {
		u, err := user.Lookup("agent-exec-proxy")
		if err != nil || u.Uid == "0" {
			return fmt.Errorf("system service requires a non-root agent-exec-proxy account (created by the Linux package)")
		}
	}
	path, err := unitPath(spec.SystemScope)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	content, err := RenderSystemdUnit(spec)
	if err != nil {
		return err
	}
	if err := state.AtomicWriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	if out, err := runSystemctl(spec.SystemScope, "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, out)
	}
	if out, err := runSystemctl(spec.SystemScope, "enable", "--now", LinuxUnitName); err != nil {
		return fmt.Errorf("systemctl enable --now: %w (%s)", err, out)
	}
	return nil
}

func Uninstall(systemScope bool) error {
	path, err := unitPath(systemScope)
	if err != nil {
		return err
	}
	_, _ = runSystemctl(systemScope, "disable", "--now", LinuxUnitName)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	_, _ = runSystemctl(systemScope, "daemon-reload")
	return nil
}

func Start(systemScope bool) error {
	if out, err := runSystemctl(systemScope, "start", LinuxUnitName); err != nil {
		return fmt.Errorf("systemctl start: %w (%s)", err, out)
	}
	return nil
}

func Stop(systemScope bool) error {
	if out, err := runSystemctl(systemScope, "stop", LinuxUnitName); err != nil {
		return fmt.Errorf("systemctl stop: %w (%s)", err, out)
	}
	return nil
}

func Restart(systemScope bool) error {
	if out, err := runSystemctl(systemScope, "restart", LinuxUnitName); err != nil {
		return fmt.Errorf("systemctl restart: %w (%s)", err, out)
	}
	return nil
}

func Status(systemScope bool) (StatusInfo, error) {
	path, err := unitPath(systemScope)
	if err != nil {
		return StatusInfo{}, err
	}
	info := StatusInfo{Backend: "systemd", UnitPath: path}
	if _, err := os.Stat(path); err == nil {
		info.Installed = true
	}
	out, err := runSystemctl(systemScope, "is-active", LinuxUnitName)
	if err == nil && out == "active" {
		info.Running = true
		info.Detail = "active"
	} else if out != "" {
		info.Detail = out
	} else if info.Installed {
		info.Detail = "inactive"
	} else {
		info.Detail = "not installed"
	}
	return info, nil
}

func runIfWindowsService(_ func(context.Context) error) (bool, error) {
	return false, nil
}
