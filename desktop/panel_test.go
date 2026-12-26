package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/identity"
	"github.com/linlay/agent-exec-proxy/internal/link"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

func freshPanel(t *testing.T) *Panel {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "XDG_STATE_HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(v, dir)
	}
	paths, err := config.DefaultPaths(false)
	if err != nil {
		t.Fatal(err)
	}
	p := newPanel(paths.ConfigFile)
	if err := p.initialize(); err != nil {
		t.Fatal(err)
	}
	return p
}

func panelConfig(t *testing.T, p *Panel) config.Config {
	t.Helper()
	cfg, err := p.load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func addProject(t *testing.T, p *Panel) config.Folder {
	t.Helper()
	root := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	p.choose = func(bool) (string, error) { return root, nil }
	if err := p.AddFolder(); err != nil {
		t.Fatal(err)
	}
	dirs := panelConfig(t, p).Workspace.Folders
	return dirs[len(dirs)-1]
}
func TestPanelFolders(t *testing.T) {
	p := freshPanel(t)
	if len(p.folders(panelConfig(t, p))) != 0 {
		t.Fatal("implicitly shared a directory")
	}
	a, b := addProject(t, p), addProject(t, p)
	if a.Name == b.Name || a.Root == b.Root {
		t.Fatal("duplicate basename collision")
	}
	if err := p.AddFolder(); err == nil {
		t.Fatal("accepted duplicate")
	}
	for _, invalid := range []string{filepath.Dir(a.Root), filepath.Dir(p.path), panelConfig(t, p).StateDir, os.Getenv("HOME")} {
		p.choose = func(bool) (string, error) { return invalid, nil }
		if err := p.AddFolder(); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if err := p.Permission("exec", true); err == nil {
		t.Fatal("accepted shell")
	}
	if err := p.Permission("control", true); err == nil {
		t.Fatal("accepted desktop")
	}
	if err := os.Rename(a.Root, a.Root+".moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadForManagement(p.path); err == nil {
		t.Fatal("missing folder accepted")
	}
	if err := p.RemoveFolder(a.Name, a.Root); err != nil {
		t.Fatal(err)
	}
	if got := panelConfig(t, p).Workspace.Folders; len(got) != 1 || got[0] != b {
		t.Fatal(got)
	}
	if err := p.RemoveFolder(b.Name, b.Root); err != nil {
		t.Fatal(err)
	}
	if len(p.folders(panelConfig(t, p))) != 0 {
		t.Fatal("folders not removed")
	}
	if _, err := os.Stat(b.Root); err != nil {
		t.Fatal("local directory removed")
	}
}
func TestPanelDeviceEnvironmentAndService(t *testing.T) {
	p := freshPanel(t)
	addProject(t, p)
	addProject(t, p)
	cfg := panelConfig(t, p)
	cfg.GatewayURL = "https://127.0.0.1:1"
	if err := config.Save(p.path, cfg); err != nil {
		t.Fatal(err)
	}
	store := identity.NewCredentialStore(cfg.StateDir)
	if err := store.Save(identity.Credentials{Authority: identity.Authority(cfg.Auth), Subject: "user", Issuer: cfg.Auth.Issuer, Audience: cfg.Auth.ClientID, IDToken: "private-id-token", AccessToken: "private-access-token", ExpiresAtUnix: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	if err := p.Authorize("2b", true); err == nil {
		t.Fatal("allowed unverified controller")
	}
	p.candidates = []link.DeviceEntry{{DeviceID: "2b"}}
	p.directoryFor = directoryKey(cfg, "user")
	if err := p.Authorize("2b", true); err != nil {
		t.Fatal(err)
	}
	if err := p.Permission("download", true); err != nil {
		t.Fatal(err)
	}
	if err := p.Grant("2b", "download", 60); err != nil {
		t.Fatal(err)
	}
	if err := p.Grant("2b", "control", 60); err == nil {
		t.Fatal("unscoped grant")
	}
	info, err := p.State()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(info)
	if strings.Contains(string(data), "private-") {
		t.Fatal("exposed credentials")
	}
	p.pending = &config.Environment{Brand: "品牌二", GatewayURL: cfg.GatewayURL, Auth: cfg.Auth}
	if err := p.ApplyEnvironment(); err != nil {
		t.Fatal(err)
	}
	c := panelConfig(t, p)
	if c.Brand != "品牌二" || c.StateDir != cfg.StateDir || len(c.AllowedDevices) != 1 || !c.TransferEnabled() || snapshot(c).Subject != "user" {
		t.Fatal("brand changed access")
	}
	guard, err := state.AcquireLock(c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Rename("busy")
	guard.Close()
	if !errors.Is(err, locked) {
		t.Fatal("external lock", err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Stop() })
	wait := time.Now().Add(5 * time.Second)
	for {
		p.mu.Lock()
		live := p.running
		p.mu.Unlock()
		if live != nil {
			if len(live.Remote.Folders.Roots) != 2 {
				t.Fatal("roots not pinned")
			}
			break
		}
		if time.Now().After(wait) {
			t.Fatal("service did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := p.Rename("busy"); !errors.Is(err, pauseFirst) {
		t.Fatal("edited live configuration", err)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := p.Authorize("2b", false); err != nil {
		t.Fatal(err)
	}
	if grants, err := consent.NewGrantStore(c.StateDir, nil).List(false); err != nil || len(grants) > 0 {
		t.Fatal("stale grants", err)
	}
	if _, err := p.SelectEnvironment(true); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyEnvironment(); err == nil {
		t.Fatal("changed endpoints while authenticated")
	}
	if err := store.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SelectEnvironment(true); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyEnvironment(); err != nil {
		t.Fatal(err)
	}
	c = panelConfig(t, p)
	if c.StateDir == cfg.StateDir || len(c.Workspace.Folders) != 2 || len(c.AllowedDevices) > 0 || c.TransferEnabled() {
		t.Fatal("environment isolation failed")
	}
}
