package config

import (
	"os"
	"path/filepath"
	"runtime"
)

// DefaultPaths returns the OS-standard config file, state directory, and log directory.
// When systemScope is true, returns system service directories (/etc, /var/lib, ProgramData, /Library).
type Paths struct {
	ConfigFile string
	StateDir   string
	LogDir     string
}

func DefaultPaths(systemScope bool) (Paths, error) {
	paths, err := defaultPathsForOS(runtime.GOOS, systemScope)
	if err != nil {
		return Paths{}, err
	}
	// Only a build-time deployment ID selects a separate profile. Display names
	// and imported profiles must never redirect an existing installation.
	env, err := LoadEnvironment("")
	if err != nil {
		return Paths{}, err
	}
	suffix := localSuffix
	if env.ID != "" && env.ID != "zenmind" {
		suffix = "-" + env.ID + suffix
	}
	if !systemScope && suffix != "" {
		paths.ConfigFile = filepath.Join(filepath.Dir(paths.ConfigFile)+suffix, "proxy.json")
		paths.StateDir = filepath.Join(filepath.Dir(paths.StateDir)+suffix, "state")
		if filepath.Base(paths.LogDir) == "logs" {
			paths.LogDir = filepath.Join(filepath.Dir(paths.LogDir)+suffix, "logs")
		} else {
			paths.LogDir += suffix
		}
	}
	return paths, nil
}

func defaultPathsForOS(goos string, systemScope bool) (Paths, error) {
	switch goos {
	case "darwin":
		if systemScope {
			base := "/Library/Application Support/ZenMind/ExecProxy"
			return Paths{
				ConfigFile: filepath.Join(base, "proxy.json"),
				StateDir:   filepath.Join(base, "state"),
				LogDir:     "/Library/Logs/ZenMind/ExecProxy",
			}, nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}
		base := filepath.Join(home, "Library", "Application Support", "ZenMind", "ExecProxy")
		return Paths{
			ConfigFile: filepath.Join(base, "proxy.json"),
			StateDir:   filepath.Join(base, "state"),
			LogDir:     filepath.Join(home, "Library", "Logs", "ZenMind", "ExecProxy"),
		}, nil

	case "windows":
		if systemScope {
			programData := os.Getenv("ProgramData")
			if programData == "" {
				programData = `C:\ProgramData`
			}
			base := filepath.Join(programData, "ZenMind", "ExecProxy")
			return Paths{
				ConfigFile: filepath.Join(base, "proxy.json"),
				StateDir:   filepath.Join(base, "state"),
				LogDir:     filepath.Join(base, "logs"),
			}, nil
		}
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return Paths{}, err
			}
			localAppData = filepath.Join(home, "AppData", "Local")
		}
		base := filepath.Join(localAppData, "ZenMind", "ExecProxy")
		return Paths{
			ConfigFile: filepath.Join(base, "proxy.json"),
			StateDir:   filepath.Join(base, "state"),
			LogDir:     filepath.Join(base, "logs"),
		}, nil

	default: // linux and other unix
		if systemScope {
			return Paths{
				ConfigFile: "/etc/agent-exec-proxy/proxy.json",
				StateDir:   "/var/lib/agent-exec-proxy",
				LogDir:     "/var/log/agent-exec-proxy",
			}, nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}
		cfgRoot := os.Getenv("XDG_CONFIG_HOME")
		if cfgRoot == "" {
			cfgRoot = filepath.Join(home, ".config")
		}
		stateRoot := os.Getenv("XDG_STATE_HOME")
		if stateRoot == "" {
			stateRoot = filepath.Join(home, ".local", "state")
		}
		return Paths{
			ConfigFile: filepath.Join(cfgRoot, "agent-exec-proxy", "proxy.json"),
			StateDir:   filepath.Join(stateRoot, "agent-exec-proxy"),
			LogDir:     filepath.Join(stateRoot, "agent-exec-proxy", "logs"),
		}, nil
	}
}
