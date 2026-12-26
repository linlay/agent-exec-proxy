package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/desktop/internal/loginwindow"
	"github.com/linlay/agent-exec-proxy/internal/buildinfo"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/daemon"
	"github.com/linlay/agent-exec-proxy/internal/identity"
	"github.com/linlay/agent-exec-proxy/internal/link"
	"github.com/linlay/agent-exec-proxy/internal/state"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

// Panel is the only object bound to the webview. Never return a token, arbitrary
// config, log line or executable command through the bridge.
type Panel struct {
	path         string
	mu           sync.Mutex
	operation    sync.Mutex
	running      *daemon.Runtime
	stop         context.CancelFunc
	stopped      chan struct{}
	loginCancel  context.CancelFunc
	prompt       string
	notice       string
	candidates   []link.DeviceEntry
	directoryFor string
	pending      *config.Environment
	openURL      func(string) error
	choose       func(bool) (string, error)
	focus        func()
}

var busy = errors.New("正在处理其他操作，请稍后再试")
var pauseFirst = errors.New("请先暂停代理，再更改配置")
var locked = errors.New("代理已由其他进程托管，请先停止该进程")
var noLogin = errors.New("请先登录，再继续操作")

func newPanel(path string) *Panel {
	return &Panel{path: path}
}

func (p *Panel) load() (config.Config, error) {
	return config.LoadWithOptions(p.path, config.LoadOptions{AllowMissingFolders: true})
}

func (p *Panel) folders(cfg config.Config) []config.Folder {
	if len(cfg.Workspace.Folders) > 0 {
		return cfg.Workspace.Folders
	}
	fallback := filepath.Join(filepath.Dir(p.path), "workspace")
	real, _ := filepath.EvalSymlinks(filepath.Dir(p.path))
	if fallback == cfg.Workspace.Root || filepath.Join(real, "workspace") == cfg.Workspace.Root {
		return nil
	}
	return []config.Folder{{Root: cfg.Workspace.Root}}
}
func (p *Panel) initialize() error {
	_, err := config.LoadLoginConfig(p.path, true)
	return err
}
func (p *Panel) idle(fn func(config.Config) error) error {
	if !p.operation.TryLock() {
		return busy
	}
	defer p.operation.Unlock()
	p.mu.Lock()
	running := p.stop != nil
	p.mu.Unlock()
	if running {
		return pauseFirst
	}
	cfg, err := p.load()
	if err != nil {
		return err
	}
	guard, err := state.AcquireLock(cfg.StateDir)
	if err != nil {
		return locked
	}
	defer guard.Close()
	return fn(cfg)
}

func (p *Panel) save(cfg config.Config, event string) error {
	if err := cfg.ApplyDefaultsAndValidate(p.path, config.LoadOptions{AllowMissingFolders: event == "folder_remove"}); err != nil {
		return fmt.Errorf("配置未保存，请检查工作区和权限设置。%w", err)
	}
	if err := config.Save(p.path, cfg); err != nil {
		return err
	}
	consent.NewAuditLogger(cfg.StateDir, nil).Record(consent.AuditEntry{Event: event, Outcome: "saved"})
	return nil
}

func snapshot(cfg config.Config) identity.Snapshot {
	s := identity.Snapshot{Status: identity.StatusSignedOut}
	c, err := identity.NewCredentialStore(cfg.StateDir).Read(identity.Authority(cfg.Auth))
	if err != nil || (cfg.ExpectedSubject != "" && cfg.ExpectedSubject != c.Subject) {
		return s
	}
	s = identity.Snapshot{Status: identity.StatusAuthenticated, Name: c.Name, Email: c.Email, Subject: c.Subject, ExpiresAtUnix: c.ExpiresAtUnix, HasRefresh: c.RefreshToken != ""}
	if c.ExpiresAtUnix <= time.Now().Unix() {
		s.Status = identity.StatusTemporarilyUnavailable
	}
	return s
}

func tools(cfg config.Config) map[string]bool {
	return map[string]bool{"read": cfg.ReadEnabled(), "search": cfg.SearchEnabled(), "edit": cfg.EditEnabled(), "write": cfg.WriteEnabled(), "exec": cfg.ExecEnabled(),
		"view": cfg.Remote.Desktop.ViewEnabled, "control": cfg.Remote.Desktop.ControlEnabled, "upload": cfg.Remote.FileTransfer.UploadEnabled, "download": cfg.Remote.FileTransfer.DownloadEnabled,
		"telemetry": cfg.Remote.Telemetry.Enabled, "ssh": cfg.Remote.SSH.Enabled}
}

func (p *Panel) State() (map[string]any, error) {
	p.mu.Lock()
	live, active := p.running, p.stop != nil
	prompt, notice := p.prompt, p.notice
	login := p.loginCancel != nil
	p.mu.Unlock()
	var cfg config.Config
	var auth identity.Snapshot
	var conn link.ConnectionStatus
	var sessions []consent.SessionSnapshot
	var external bool
	if live != nil {
		cfg = live.Config
		auth = live.Identity.Snapshot()
		conn = live.Client.Status()
		sessions = live.Remote.Consent.ActiveSessions()
	} else {
		var err error
		cfg, err = p.load()
		if err != nil {
			return nil, err
		}
		auth = snapshot(cfg)
		if !active && p.operation.TryLock() {
			guard, e := state.AcquireLock(cfg.StateDir)
			external = errors.Is(e, state.ErrAlreadyRunning)
			if e == nil {
				guard.Close()
			}
			p.operation.Unlock()
		}
	}
	grants, err := consent.NewGrantStore(cfg.StateDir, nil).List(false)
	if err != nil {
		return nil, err
	}
	return map[string]any{"brand": cfg.Brand, "version": buildinfo.Version, "os": runtime.GOOS, "arch": runtime.GOARCH,
		"device": cfg.DeviceName, "deviceId": conn.DeviceID, "running": active, "online": conn.Connected, "external": external, "protocol": conn.NegotiatedProto,
		"auth": auth, "login": login, "prompt": prompt, "notice": notice, "gateway": cfg.GatewayURL, "issuer": cmp.Or(cfg.Auth.Issuer, cfg.Auth.BrowserOrigin), "authMode": cfg.Auth.AuthMode,
		"folders": p.folders(cfg), "scopeConflict": cfg.CheckFolderScope() != nil, "workspace": cfg.Workspace.ID, "tools": tools(cfg), "allowed": cfg.AllowedDevices,
		"sessions": sessions, "grants": grants, "autoLaunch": launchEnabled(), "transferScope": cfg.Remote.FileTransfer.Scope,
		"rfb": cfg.Remote.Desktop.RFBAddress, "explicitGrant": cfg.ConsentRequired(), "sshUsers": cfg.Remote.SSH.AllowedUsers}, nil
}

func (p *Panel) Login() error {
	return p.idle(func(cfg config.Config) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		p.mu.Lock()
		p.loginCancel = cancel
		p.notice = ""
		p.mu.Unlock()
		defer func() { cancel(); p.mu.Lock(); p.loginCancel = nil; p.prompt = ""; p.mu.Unlock() }()
		opts := identity.LoginOptions{ExpectedSubject: cfg.ExpectedSubject}
		store := identity.NewCredentialStore(cfg.StateDir)
		var err, browserErr error
		if cfg.Auth.AuthMode == config.AuthCookieExchange {
			_, err = identity.LoginCookieExchange(ctx, cfg.Auth, store, opts, loginwindow.Exchange)
		} else if cfg.Auth.DeviceAuthorizeURL != "" {
			opts.OnDevicePrompt = func(d identity.DevicePrompt) {
				p.mu.Lock()
				p.prompt = d.UserCode
				p.mu.Unlock()
				browserErr = p.openURL(d.VerificationURI)
				if browserErr != nil {
					cancel()
				}
			}
			_, err = identity.LoginDeviceCode(ctx, cfg.Auth, store, opts)
		} else {
			opts.OnAuthorizeURL = func(url string) {
				browserErr = p.openURL(url)
				if browserErr != nil {
					cancel()
				}
			}
			_, err = identity.LoginPKCE(ctx, cfg.Auth, store, opts)
		}
		if browserErr != nil {
			return errors.New("无法打开系统浏览器，请检查默认浏览器设置")
		}
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("登录已超时，请重试")
		}
		if err != nil {
			return fmt.Errorf("登录未完成，请检查网络、账号或环境设置。%w", err)
		}
		p.clearDirectory()
		if p.focus != nil {
			p.focus()
		}
		return nil
	})
}
func (p *Panel) CancelLogin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loginCancel != nil {
		p.loginCancel()
	}
}
func (p *Panel) clearDirectory() {
	p.mu.Lock()
	p.candidates = nil
	p.directoryFor = ""
	p.mu.Unlock()
}
func (p *Panel) Logout() error {
	return p.idle(func(cfg config.Config) error {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		store := identity.NewCredentialStore(cfg.StateDir)
		mgr := identity.NewManager(cfg.Auth, store, identity.ManagerOptions{ExpectedSubject: cfg.ExpectedSubject})
		err := mgr.Logout(ctx)
		if cfg.Auth.AuthMode == config.AuthCookieExchange {
			err = errors.Join(err, loginwindow.Logout(ctx, cfg.Auth))
		}
		p.clearDirectory()
		if _, e := os.Stat(store.Path()); !errors.Is(e, os.ErrNotExist) {
			return errors.New("本地凭据未能清除，请检查目录权限")
		}
		if err != nil {
			return errors.New("本机已退出，服务器撤销未确认")
		}
		return nil
	})
}

func (p *Panel) Directory() ([]link.DeviceEntry, error) {
	var rows []link.DeviceEntry
	err := p.idle(func(cfg config.Config) error {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		mgr := identity.NewManager(cfg.Auth, identity.NewCredentialStore(cfg.StateDir), identity.ManagerOptions{ExpectedSubject: cfg.ExpectedSubject})
		if err := mgr.Restore(ctx); err != nil {
			return noLogin
		}
		list, self, err := link.FetchDevices(ctx, cfg, mgr, nil)
		if err != nil {
			return errors.New("无法获取设备列表，请检查设备网关或重新登录")
		}
		for _, d := range list {
			if d.DeviceID != self {
				rows = append(rows, d)
			}
		}
		p.mu.Lock()
		p.candidates = rows
		p.directoryFor = directoryKey(cfg, mgr.Snapshot().Subject)
		p.mu.Unlock()
		return nil
	})
	return rows, err
}
func directoryKey(cfg config.Config, sub string) string {
	return cfg.GatewayURL + "\x00" + identity.Authority(cfg.Auth) + "\x00" + sub
}

func (p *Panel) Authorize(id string, allow bool) error {
	return p.idle(func(cfg config.Config) error {
		if allow {
			auth := snapshot(cfg)
			if auth.Status != identity.StatusAuthenticated {
				return noLogin
			}
			p.mu.Lock()
			found := p.directoryFor == directoryKey(cfg, auth.Subject) && slices.ContainsFunc(p.candidates, func(d link.DeviceEntry) bool { return d.DeviceID == id })
			p.mu.Unlock()
			if !found {
				return errors.New("请刷新设备列表并核对主控设备")
			}
			if !slices.Contains(cfg.AllowedDevices, id) {
				cfg.AllowedDevices = append(cfg.AllowedDevices, id)
			}
			// Controller IDs are scoped to the account that approved them.
			if cfg.ExpectedSubject == "" {
				cfg.ExpectedSubject = auth.Subject
				cfg.ControllerPin = true
			}
			return p.save(cfg, "device_allow")
		}
		cfg.AllowedDevices = slices.DeleteFunc(cfg.AllowedDevices, func(v string) bool { return v == id })
		if err := revokeGrants(&cfg, id); err != nil {
			return err
		}
		return p.save(cfg, "device_revoke")
	})
}

func revokeGrants(cfg *config.Config, id string) error {
	grants := consent.NewGrantStore(cfg.StateDir, nil)
	items, err := grants.List(false)
	if err != nil {
		return err
	}
	for _, g := range items {
		if id == "" || g.DeviceID == id {
			if _, err := grants.Revoke(g.ID); err != nil {
				return err
			}
		}
	}

	if len(cfg.AllowedDevices) == 0 && cfg.ControllerPin {
		cfg.ExpectedSubject = ""
		cfg.ControllerPin = false
	}
	return nil
}

func (p *Panel) Rename(name string) error {
	return p.idle(func(cfg config.Config) error {
		cfg.DeviceName = strings.TrimSpace(name)
		return p.save(cfg, "device_rename")
	})
}
func (p *Panel) AddFolder() error {
	root, err := p.choose(true)
	if err != nil || root == "" {
		return err
	}
	return p.idle(func(cfg config.Config) error {
		if len(cfg.Workspace.Folders) == 0 && len(p.folders(cfg)) > 0 {
			if err := cfg.Workspace.AddFolder(cfg.Workspace.Root); err != nil {
				return err
			}
		}
		if err := cfg.Workspace.AddFolder(root); err != nil {
			return err
		}
		return p.save(cfg, "folder_add")
	})
}

func (p *Panel) RemoveFolder(name, root string) error {
	return p.idle(func(cfg config.Config) error {
		folders := p.folders(cfg)
		i := slices.IndexFunc(folders, func(d config.Folder) bool { return d.Name == name && d.Root == root })
		if i < 0 {
			return errors.New("工作区已变更，请刷新后重试")
		}
		cfg.Workspace.Folders = slices.Delete(folders, i, i+1)
		if len(cfg.Workspace.Folders) == 0 {
			// No selected folder. Retain a private location for legacy CLI management.
			fallback := filepath.Join(filepath.Dir(p.path), "workspace")
			if err := os.MkdirAll(fallback, 0700); err != nil {
				return err
			}
			real, err := filepath.EvalSymlinks(fallback)
			if err != nil || real != fallback {
				return errors.New("默认目录不可用")
			}
			cfg.Workspace = config.WorkspaceConfig{ID: cfg.Workspace.ID, Root: fallback, Read: config.ReadPolicy{Enabled: new(false)}}
			cfg.AllowedDevices = []string{}
			if err := revokeGrants(&cfg, ""); err != nil {
				return err
			}
			cfg.Remote = config.RemoteConfig{}
			cfg.Exec = config.ExecConfig{}
		} else {
			cfg.Workspace.Root = cfg.Workspace.Folders[0].Root
		}
		return p.save(cfg, "folder_remove")
	})
}

// Switching an existing CLI profile to the panel must never grant extra access.
func (p *Panel) RestrictToFolders() error {
	return p.idle(func(cfg config.Config) error {
		if err := revokeGrants(&cfg, ""); err != nil {
			return err
		}
		cfg.Exec.Enabled = false
		cfg.Remote = config.RemoteConfig{}
		return p.save(cfg, "scope_restrict")
	})
}
func (p *Panel) Permission(key string, on bool) error {
	return p.idle(func(cfg config.Config) error {
		switch key {
		case "read":
			cfg.Workspace.Read.Enabled = &on
		case "write":
			cfg.Workspace.Write.Enabled = on
		case "edit":
			cfg.Workspace.Edit.Enabled = on
		case "search":
			cfg.Workspace.Search.Enabled = on
			if on && workspace.NewWorkspaceSearcher(cfg.Workspace) == nil {
				return errors.New("未找到可用的 ripgrep，请检查应用是否完整")
			}
		case "upload":
			cfg.Remote.FileTransfer.UploadEnabled = on
		case "download":
			cfg.Remote.FileTransfer.DownloadEnabled = on
		default:
			return errors.New("未知权限")
		}
		return p.save(cfg, "permission_"+key)
	})
}

func (p *Panel) Grant(device, mode string, minutes int) error {
	return p.idle(func(cfg config.Config) error {
		if !slices.Contains(cfg.AllowedDevices, device) || minutes < 1 || minutes > 7*24*60 {
			return errors.New("请选择已授权设备与有效期限")
		}
		g := consent.Grant{DeviceID: device, Mode: mode}
		switch mode {
		case "upload", "download", "both":
			if mode != "upload" && !cfg.Remote.FileTransfer.DownloadEnabled || mode != "download" && !cfg.Remote.FileTransfer.UploadEnabled {
				return errors.New("请先开启对应的传输权限")
			}
			g.Kind = consent.KindTransfer
		default:
			return errors.New("不支持的授权范围")
		}
		added, err := consent.NewGrantStore(cfg.StateDir, nil).Add(g, time.Duration(minutes)*time.Minute)
		if err == nil {
			consent.NewAuditLogger(cfg.StateDir, nil).Record(consent.AuditEntry{Event: "grant_add", DeviceID: device, GrantID: added.ID, Kind: g.Kind, Mode: mode, Outcome: "added"})
		}
		return err
	})
}
func (p *Panel) Revoke(id string) error {
	return p.idle(func(cfg config.Config) error {
		ok, err := consent.NewGrantStore(cfg.StateDir, nil).Revoke(id)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("授权已失效")
		}
		consent.NewAuditLogger(cfg.StateDir, nil).Record(consent.AuditEntry{Event: "grant_revoke", GrantID: id, Outcome: "revoked"})
		return nil
	})
}
func (p *Panel) Kick() int {
	p.mu.Lock()
	live := p.running
	p.mu.Unlock()
	if live == nil {
		return 0
	}
	return live.Remote.Consent.KickAll("local_desktop_kick")
}

func (p *Panel) Activity() (map[string]any, error) {
	p.mu.Lock()
	live := p.running
	p.mu.Unlock()
	cfg, err := p.load()
	if err != nil {
		return nil, err
	}
	audit := consent.NewAuditLogger(cfg.StateDir, nil)
	result := map[string]any{}
	if live != nil {
		audit = live.Remote.Consent.Audit()
		result["tools"] = live.Remote.Telemetry.Recent()
	}
	entries, err := audit.Tail(80)
	result["events"] = entries
	return result, err
}

// Hand the engine an independent lifetime, including when the panel is hidden.
func (p *Panel) Start() error {
	if !p.operation.TryLock() {
		return busy
	}
	defer p.operation.Unlock()
	cfg, err := config.Load(p.path)
	if err != nil {
		return fmt.Errorf("请先选择工作区并授权主控设备。%w", err)
	}
	if err := cfg.CheckFolderScope(); err != nil {
		return err
	}
	if len(p.folders(cfg)) == 0 {
		return errors.New("请先添加工作区文件夹")
	}
	auth := snapshot(cfg)
	if auth.Status == identity.StatusSignedOut || auth.Status != identity.StatusAuthenticated && !auth.HasRefresh {
		return noLogin
	}
	p.mu.Lock()
	if p.stop != nil {
		p.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.stop = cancel
	p.stopped = done
	p.notice = ""
	p.mu.Unlock()
	go func() {
		err := daemon.RunPanel(ctx, p.path, cfg, slog.Default(), func(live *daemon.Runtime) { p.mu.Lock(); p.running = live; p.mu.Unlock() })
		p.mu.Lock()
		if err != nil && ctx.Err() == nil {
			p.notice = "启动失败，请检查工作区与登录状态"
			if errors.Is(err, state.ErrAlreadyRunning) {
				p.notice = locked.Error()
			}
		}
		cancel()
		p.running = nil
		p.stop = nil
		close(done)
		p.mu.Unlock()
	}()
	return nil
}
func (p *Panel) Stop() error {
	p.mu.Lock()
	cancel, done := p.stop, p.stopped
	p.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-time.After(12 * time.Second):
		return errors.New("正在等待任务退出，请稍后确认状态")
	}
}

// Selection and confirmation are separate: the user sees the actual hosts,
// and applying uses the validated in-memory copy, not a second file read.
func (p *Panel) SelectEnvironment(builtin bool) (*config.Environment, error) {
	var file string
	if !builtin {
		selected, err := p.choose(false)
		if err != nil || selected == "" {
			return nil, err
		}
		file = selected
	}
	env, err := config.LoadEnvironment(file)
	if err != nil {
		return nil, fmt.Errorf("无法导入。请选择执行控制器专用的 ZIP 或 JSON。%w", err)
	}
	p.mu.Lock()
	p.pending = &env
	p.mu.Unlock()
	return &env, nil
}
func (p *Panel) ApplyEnvironment() error {
	return p.idle(func(cfg config.Config) error {
		p.mu.Lock()
		env := p.pending
		p.pending = nil
		p.mu.Unlock()
		if env == nil {
			return errors.New("请先选择环境文件")
		}
		cfg.Brand = env.Brand
		if cfg.Auth == env.Auth && cfg.GatewayURL == env.GatewayURL {
			return p.save(cfg, "brand_change")
		}
		if _, err := os.Stat(identity.NewCredentialStore(cfg.StateDir).Path()); !errors.Is(err, os.ErrNotExist) {
			return errors.New("切换登录服务或网关前请先退出账号")
		}
		// Never carry controller IDs, credentials, grants or registration across environments.
		dir, err := os.MkdirTemp(filepath.Dir(cfg.StateDir), "state-")
		if err != nil {
			return err
		}
		_, err = config.InitializeProfile(p.path, dir, cfg.DeviceName, cfg.Workspace.ID, cfg.Workspace.Root, *env, cfg.Workspace.Folders...)
		if err != nil {
			_ = os.Remove(dir)
			return err
		}
		p.clearDirectory()
		return nil
	})
}
