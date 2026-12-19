//go:build darwin

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/state"
)

func plistPath(systemScope bool) (string, error) {
	if systemScope {
		return filepath.Join("/Library/LaunchDaemons", DarwinLabel+".plist"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", DarwinLabel+".plist"), nil
}

func launchdDomain(systemScope bool) string {
	if systemScope {
		return "system"
	}
	return "gui/" + strconv.Itoa(os.Getuid())
}

func Install(spec Spec) error {
	path, err := plistPath(spec.SystemScope)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if spec.LogDir != "" {
		if err := os.MkdirAll(spec.LogDir, 0o700); err != nil {
			return err
		}
	}
	content, err := RenderLaunchdPlist(spec)
	if err != nil {
		return err
	}
	if err := state.AtomicWriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	domain := launchdDomain(spec.SystemScope)
	_ = exec.Command("launchctl", "bootout", domain, path).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain, path).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func Uninstall(systemScope bool) error {
	path, err := plistPath(systemScope)
	if err != nil {
		return err
	}
	domain := launchdDomain(systemScope)
	_ = exec.Command("launchctl", "bootout", domain, path).Run()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func Start(systemScope bool) error {
	path, err := plistPath(systemScope)
	if err != nil {
		return err
	}
	domain := launchdDomain(systemScope)
	target := domain + "/" + DarwinLabel
	if err := exec.Command("launchctl", "kickstart", "-k", target).Run(); err == nil {
		return nil
	}
	if out, err := exec.Command("launchctl", "bootstrap", domain, path).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl start: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func Stop(systemScope bool) error {
	path, err := plistPath(systemScope)
	if err != nil {
		return err
	}
	domain := launchdDomain(systemScope)
	if out, err := exec.Command("launchctl", "bootout", domain, path).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl stop: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func Restart(systemScope bool) error {
	target := launchdDomain(systemScope) + "/" + DarwinLabel
	if err := exec.Command("launchctl", "kickstart", "-k", target).Run(); err == nil {
		return nil
	}
	_ = Stop(systemScope)
	return Start(systemScope)
}

func Status(systemScope bool) (StatusInfo, error) {
	path, err := plistPath(systemScope)
	if err != nil {
		return StatusInfo{}, err
	}
	info := StatusInfo{Backend: "launchd", UnitPath: path}
	if _, err := os.Stat(path); err == nil {
		info.Installed = true
	}
	target := launchdDomain(systemScope) + "/" + DarwinLabel
	out, err := exec.Command("launchctl", "print", target).CombinedOutput()
	if err == nil {
		text := string(out)
		info.Running = strings.Contains(text, "state = running")
		if info.Running {
			info.Detail = "running"
		} else {
			info.Detail = "loaded"
		}
	} else if info.Installed {
		info.Detail = "stopped"
	} else {
		info.Detail = "not installed"
	}
	return info, nil
}

func runIfWindowsService(_ func(context.Context) error) (bool, error) {
	return false, nil
}
