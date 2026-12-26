package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/linlay/agent-exec-proxy/internal/state"
)

func InitializeProfile(cfgPath, stateDir, deviceName, workspaceID, root string, env Environment, folders ...Folder) (Config, error) {
	if err := state.EnsurePrivateDir(stateDir); err != nil {
		return Config{}, fmt.Errorf("create stateDir: %w", err)
	}
	if deviceName == "" {
		deviceName = DetectDeviceName()
	}
	cfg := Config{
		Brand:          env.Brand,
		GatewayURL:     env.GatewayURL,
		Auth:           env.Auth,
		DeviceName:     deviceName,
		AllowedDevices: []string{},
		StateDir:       stateDir,
		Workspace: WorkspaceConfig{
			ID:      workspaceID,
			Root:    root,
			Folders: folders,
			Read:    ReadPolicy{Enabled: new(true)},
		},
	}
	if err := cfg.ApplyDefaultsAndValidate(cfgPath, LoadOptions{}); err != nil {
		return Config{}, err
	}
	if err := Save(cfgPath, cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// A first login must never make the current directory or home a workspace.
// Explicit profiles and system services always require a prior init.
func LoadLoginConfig(path string, allowInit bool) (cfg Config, err error) {
	cfg, err = LoadForManagement(path)
	if !allowInit || !errors.Is(err, os.ErrNotExist) {
		return cfg, err
	}
	// Do not replace a broken link to a user-managed profile.
	if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
		return Config{}, err
	}
	paths, err := DefaultPaths(false)
	if err != nil {
		return Config{}, err
	}
	env, err := LoadEnvironment("")
	if err != nil {
		return Config{}, err
	}
	root := filepath.Join(filepath.Dir(path), "workspace")
	for _, dir := range []string{paths.StateDir, root} {
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return Config{}, err
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return Config{}, fmt.Errorf("cannot create fresh profile (%w), run agent-exec-proxy init with your workspace", err)
		}
		// Only remove empty directories that this attempt created.
		defer func() {
			if err != nil {
				_ = os.Remove(dir)
			}
		}()
	}
	cfg, err = InitializeProfile(path, paths.StateDir, "", "default", root, env)
	return cfg, err
}
