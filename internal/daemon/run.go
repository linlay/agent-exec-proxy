// Package daemon hosts the same authenticated execution service for the CLI and desktop.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/buildinfo"
	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/desktop"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/identity"
	"github.com/linlay/agent-exec-proxy/internal/link"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/remotebrowser"
	"github.com/linlay/agent-exec-proxy/internal/remotecomputer"
	"github.com/linlay/agent-exec-proxy/internal/remotessh"
	"github.com/linlay/agent-exec-proxy/internal/state"
	"github.com/linlay/agent-exec-proxy/internal/telemetry"
	"github.com/linlay/agent-exec-proxy/internal/transfer"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

const ExecWarning = "Remote shell commands can read and modify the entire workspace. Without an enforced sandbox they have the service account's file and network access."

type Runtime struct {
	Config   config.Config
	Client   *link.Client
	Identity *identity.Manager
	Remote   *link.RemoteServices
}

func Run(ctx context.Context, cfgPath string, logger *slog.Logger, ready func(*Runtime)) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	return run(ctx, cfgPath, cfg, logger, ready)
}

// RunPanel takes the same profile the user approved, without reloading an
// unrelated or less restrictive configuration between validation and startup.
func RunPanel(ctx context.Context, cfgPath string, cfg config.Config, logger *slog.Logger, ready func(*Runtime)) error {
	if err := cfg.CheckFolderScope(); err != nil {
		return err
	}
	if err := cfg.ApplyDefaultsAndValidate(cfgPath, config.LoadOptions{RequireAllowedDevices: true}); err != nil {
		return err
	}
	return run(ctx, cfgPath, cfg, logger, ready)
}

func run(ctx context.Context, cfgPath string, cfg config.Config, logger *slog.Logger, ready func(*Runtime)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lock, err := state.AcquireLock(cfg.StateDir)
	if err != nil {
		return err
	}
	defer lock.Close()

	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		return err
	}
	defer root.Close()

	store := identity.NewCredentialStore(cfg.StateDir)
	authMgr := identity.NewManager(cfg.Auth, store, identity.ManagerOptions{
		ExpectedSubject: cfg.ExpectedSubject,
		Logger:          logger,
	})
	if err := authMgr.Restore(ctx); err != nil {
		if errors.Is(err, identity.ErrNoCredentials) || errors.Is(err, identity.ErrSessionRevoked) {
			return fmt.Errorf("not signed in; run `agent-exec-proxy login -config %s` first", cfgPath)
		}
		logger.Warn("initial credential restore failed; waiting for background recovery", "error", err.Error())
	}
	go authMgr.RunMaintenance(ctx)

	rcpts, err := receipt.NewFileStore(cfg.StateDir, time.Duration(cfg.Receipts.TTLHours)*time.Hour, nil)
	if err != nil {
		return err
	}
	go rcpts.RunMaintenance(ctx)
	runner := execrunner.New(cfg.Exec, cfg.Workspace.Root, cfg.StateDir, cfgPath)
	remoteSvc := RemoteServices(cfg)
	if len(cfg.Workspace.Folders) > 0 {
		folders, err := workspace.OpenFolders(cfg.Workspace.Folders)
		if err != nil {
			return err
		}
		defer folders.Close()
		remoteSvc.Folders = folders
		remoteSvc.Transfer.UseFolders(folders)
	}
	if stopIPC, ipcErr := consent.StartControlServer(ctx, cfg.StateDir, remoteSvc.Consent); ipcErr != nil {
		logger.Warn("local control IPC unavailable", "error", ipcErr.Error())
	} else {
		defer stopIPC()
	}
	caps := Capabilities(cfg, runner, remoteSvc)

	client := link.NewClient(cfg, root, authMgr, rcpts, runner, link.ClientOptions{
		Logger:       logger,
		Capabilities: caps,
		Remote:       remoteSvc,
	})
	if cfg.ExecEnabled() {
		logger.Warn(ExecWarning, "enforced", runner.Facts().Sandbox.Enforced)
	}
	logger.Info("agent-exec-proxy starting",
		"version", buildinfo.Version,
		"workspaceId", cfg.Workspace.ID,
		"readEnabled", cfg.ReadEnabled(),
		"searchEnabled", cfg.SearchEnabled(),
		"editEnabled", cfg.EditEnabled(),
		"writeEnabled", cfg.WriteEnabled(),
		"execEnabled", cfg.ExecEnabled(),
		"remoteEnabled", cfg.WantsRemoteProtocol(),
	)
	if ready != nil {
		ready(&Runtime{Config: cfg, Client: client, Identity: authMgr, Remote: remoteSvc})
	}
	client.Run(ctx)
	return nil
}
func RemoteServices(cfg config.Config) *link.RemoteServices {
	grants := consent.NewGrantStore(cfg.StateDir, nil)
	audit := consent.NewAuditLogger(cfg.StateDir, nil)
	timeoutSecs := cfg.Remote.Consent.TimeoutSeconds
	if timeoutSecs <= 0 {
		timeoutSecs = config.DefaultConsentTimeoutSecs
	}
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{
		RequireExplicitGrant: cfg.ConsentRequired(),
		PromptTimeout:        time.Duration(timeoutSecs) * time.Second,
	})
	tel := telemetry.NewCollector(cfg.Workspace.ID, cfg.Workspace.Root)
	xfer := transfer.NewManager(cfg.GatewayURL, cfg.Remote.FileTransfer, cfg.Workspace.Root, ctrl, nil)
	comp := remotecomputer.NewHost(cfg.GatewayURL, cfg.Remote.ComputerUse, ctrl, nil, nil)
	desk := desktop.NewManager(cfg.GatewayURL, cfg.Remote.Desktop, ctrl, nil, func(reason string) {
		comp.HumanInterrupt(reason)
	})
	sshMgr := remotessh.NewManager(cfg.GatewayURL, cfg.Remote.SSH, ctrl, nil)
	br := remotebrowser.NewHost(cfg.GatewayURL, cfg.Remote.Browser, ctrl, nil, nil)
	return &link.RemoteServices{
		Consent:   ctrl,
		Telemetry: tel,
		Transfer:  xfer,
		Desktop:   desk,
		SSH:       sshMgr,
		Browser:   br,
		Computer:  comp,
	}
}

func Capabilities(cfg config.Config, runner *execrunner.Runner, remote *link.RemoteServices) *capability.Registry {
	reg := capability.NewRegistry()
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "workspace.read",
		Phase:     1,
		Enabled:   cfg.ReadEnabled(),
		Available: cfg.ReadEnabled(),
	}))
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "workspace.write",
		Phase:     1,
		Enabled:   cfg.WriteEnabled(),
		Available: cfg.WriteEnabled(),
	}))
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name: "workspace.edit", Phase: 1, Enabled: cfg.EditEnabled(), Available: cfg.EditEnabled(),
	}))
	search := capability.Health{Name: "workspace.search", Phase: 1, Enabled: cfg.SearchEnabled(), Available: workspace.NewWorkspaceSearcher(cfg.Workspace) != nil}
	if search.Enabled && !search.Available {
		search.Detail = "ripgrep_unavailable"
	}
	reg.Register(capability.NewStaticProvider(search))
	execOK, execReason := runner.Available()
	if execOK && !runner.RemoteAvailable() {
		execOK, execReason = false, "isolated_shell_unavailable"
	}
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "exec.shell",
		Phase:     1,
		Enabled:   cfg.ExecEnabled(),
		Available: execOK,
		Detail:    execReason,
	}))

	// Phase 2: Telemetry, Desktop, File Transfer, Linux SSH.
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "remote.telemetry",
		Phase:     2,
		Enabled:   cfg.Remote.Telemetry.Enabled,
		Available: cfg.Remote.Telemetry.Enabled,
	}))

	deskAvail := false
	deskDetail := "disabled"
	if remote != nil && remote.Desktop != nil {
		d := remote.Desktop.Describe()
		if cfg.DesktopEnabled() {
			deskAvail = d.Platform.RFBReachable
			if deskAvail {
				deskDetail = "rfb-loopback ready (" + d.Platform.DisplaySession + ")"
			} else if d.Platform.PermissionHint != "" {
				deskDetail = d.Platform.PermissionHint
			} else {
				deskDetail = "rfbAddress unreachable or unconfigured"
			}
		}
	}
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "remote.desktop",
		Phase:     2,
		Enabled:   cfg.DesktopEnabled(),
		Available: deskAvail,
		Detail:    deskDetail,
	}))

	xferDetail := "disabled"
	if cfg.TransferEnabled() {
		xferDetail = "scope=" + cfg.Remote.FileTransfer.Scope
	}
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "remote.fileTransfer",
		Phase:     2,
		Enabled:   cfg.TransferEnabled(),
		Available: cfg.TransferEnabled(),
		Detail:    xferDetail,
	}))

	sshAvail := false
	sshDetail := "disabled"
	if remote != nil && remote.SSH != nil {
		s := remote.SSH.Describe()
		if !s.Supported {
			sshDetail = "supported on Linux only (current OS: " + s.OS + ")"
		} else if cfg.Remote.SSH.Enabled {
			sshAvail = true
			sshDetail = "mode=" + s.Mode
		}
	}
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "remote.ssh",
		Phase:     2,
		Enabled:   cfg.Remote.SSH.Enabled,
		Available: sshAvail,
		Detail:    sshDetail,
	}))

	// Phase 3: Remote Browser Use.
	brAvail := false
	brDetail := "disabled"
	if remote != nil && remote.Browser != nil && cfg.Remote.Browser.Enabled {
		b := remote.Browser.Describe()
		brAvail = b.HeadlessReady
		if brAvail {
			brDetail = "protocol=1 ready"
		} else if b.HeadlessDetail != "" {
			brDetail = b.HeadlessDetail
		} else {
			brDetail = "headless bundle unavailable"
		}
	}
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "remote.browser",
		Phase:     3,
		Enabled:   cfg.Remote.Browser.Enabled,
		Available: brAvail,
		Detail:    brDetail,
	}))

	// Phase 4: Remote Computer Use.
	compAvail := false
	compDetail := "disabled"
	if remote != nil && remote.Computer != nil && cfg.Remote.ComputerUse.Enabled {
		c := remote.Computer.Describe()
		compAvail = c.Driver.DriverAttached
		compDetail = c.Driver.Detail
	}
	reg.Register(capability.NewStaticProvider(capability.Health{
		Name:      "remote.computerUse",
		Phase:     4,
		Enabled:   cfg.Remote.ComputerUse.Enabled,
		Available: compAvail,
		Detail:    compDetail,
	}))
	return reg
}
