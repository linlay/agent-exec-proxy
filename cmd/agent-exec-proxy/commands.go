package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/buildinfo"
	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/desktop"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/identity"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/link"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/remotebrowser"
	"github.com/linlay/agent-exec-proxy/internal/remotecomputer"
	"github.com/linlay/agent-exec-proxy/internal/remotessh"
	"github.com/linlay/agent-exec-proxy/internal/service"
	"github.com/linlay/agent-exec-proxy/internal/state"
	"github.com/linlay/agent-exec-proxy/internal/telemetry"
	"github.com/linlay/agent-exec-proxy/internal/transfer"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

func resolveConfigPath(explicit string, systemScope bool) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return filepath.Abs(explicit)
	}
	paths, err := config.DefaultPaths(systemScope)
	if err != nil {
		return "", err
	}
	return paths.ConfigFile, nil
}

func writeJSONStdout(v any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "encode JSON: %v\n", err)
		return 1
	}
	return 0
}

func cmdVersion(args []string) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	info := buildinfo.Current()
	if *asJSON {
		return writeJSONStdout(info)
	}
	fmt.Printf("agent-exec-proxy %s (%s/%s, %s, commit %s, protocols: %s)\n",
		info.Version, info.GOOS, info.GOARCH, info.GoVersion, info.Commit, strings.Join(info.Protocols, ", "))
	return 0
}

func cmdInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path (default: OS standard location)")
	systemScope := fs.Bool("system", false, "use system-wide service directories")
	gatewayURL := fs.String("gateway", "https://bot.zenmind.cc", "trusted Gateway HTTPS origin")
	issuer := fs.String("issuer", "https://www.zenmind.cc", "OIDC issuer HTTPS URL")
	clientID := fs.String("client-id", "zenmind-exec-proxy", "OIDC public client ID")
	deviceAuthURL := fs.String("device-auth-url", "", "OIDC RFC 8628 device authorization URL (default: <issuer>/oauth2/device_authorization)")
	authorizeURL := fs.String("authorize-url", "", "OIDC PKCE authorize URL (default: <issuer>/oauth2/authorize)")
	tokenURL := fs.String("token-url", "", "OIDC token URL (default: <issuer>/oauth2/token)")
	jwksURL := fs.String("jwks-url", "", "OIDC JWKS URL (default: <issuer>/.well-known/jwks.json)")
	userInfoURL := fs.String("userinfo-url", "", "OIDC UserInfo URL (default: <issuer>/api/userinfo)")
	revokeURL := fs.String("revoke-url", "", "OIDC revocation URL (default: <issuer>/oauth2/revoke)")
	workspaceID := fs.String("workspace-id", "default", "logical workspace ID")
	workspaceRoot := fs.String("workspace-root", "", "existing local project directory to export")
	stateDirFlag := fs.String("state-dir", "", "exclusive private state directory")
	deviceName := fs.String("device-name", "", "reported device name (default: detected hostname)")
	force := fs.Bool("force", false, "overwrite existing config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "init does not accept positional arguments")
		return 2
	}

	paths, err := config.DefaultPaths(*systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve default paths: %v\n", err)
		return 1
	}
	cfgPath := paths.ConfigFile
	if *cfgFlag != "" {
		cfgPath, err = filepath.Abs(*cfgFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
			return 1
		}
	}
	if !*force {
		if _, err := os.Stat(cfgPath); err == nil {
			fmt.Fprintf(os.Stderr, "config already exists at %s (pass -force to overwrite)\n", cfgPath)
			return 1
		}
	}

	stateDir := paths.StateDir
	if *stateDirFlag != "" {
		stateDir, err = filepath.Abs(*stateDirFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve stateDir: %v\n", err)
			return 1
		}
	}
	wsRoot := *workspaceRoot
	if wsRoot == "" {
		wsRoot, err = os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "determine working directory: %v\n", err)
			return 1
		}
	} else {
		wsRoot, err = filepath.Abs(wsRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve workspaceRoot: %v\n", err)
			return 1
		}
	}
	if err := state.EnsurePrivateDir(stateDir); err != nil {
		fmt.Fprintf(os.Stderr, "create stateDir: %v\n", err)
		return 1
	}
	name := *deviceName
	if name == "" {
		name = config.DetectDeviceName()
	}

	iss := strings.TrimRight(*issuer, "/")
	defaultIfEmpty := func(v, suffix string) string {
		if strings.TrimSpace(v) != "" {
			return v
		}
		return iss + suffix
	}

	readOn := true
	cfg := config.Config{
		GatewayURL:     strings.TrimRight(*gatewayURL, "/"),
		DeviceName:     name,
		AllowedDevices: []string{},
		StateDir:       stateDir,
		Auth: config.AuthConfig{
			Issuer:             iss,
			ClientID:           *clientID,
			DeviceAuthorizeURL: defaultIfEmpty(*deviceAuthURL, "/oauth2/device_authorization"),
			AuthorizeURL:       defaultIfEmpty(*authorizeURL, "/oauth2/authorize"),
			TokenURL:           defaultIfEmpty(*tokenURL, "/oauth2/token"),
			JWKSURL:            defaultIfEmpty(*jwksURL, "/.well-known/jwks.json"),
			UserInfoURL:        defaultIfEmpty(*userInfoURL, "/api/userinfo"),
			RevocationURL:      defaultIfEmpty(*revokeURL, "/oauth2/revoke"),
			Scope:              config.DefaultScope,
		},
		Workspace: config.WorkspaceConfig{
			ID:   *workspaceID,
			Root: wsRoot,
			Read: config.ReadPolicy{
				Enabled:      &readOn,
				MaxFileBytes: config.DefaultReadMaxFileBytes,
				MaxPageBytes: config.DefaultReadMaxPageBytes,
			},
			Write: config.WritePolicy{
				Enabled:      false,
				MaxFileBytes: config.DefaultWriteMaxFileBytes,
			},
		},
		Exec: config.ExecConfig{
			Enabled:           false,
			MaxTimeoutSeconds: config.DefaultExecTimeoutSeconds,
			MaxOutputBytes:    config.DefaultExecOutputBytes,
			MaxConcurrency:    config.DefaultExecConcurrency,
			Sandbox:           config.SandboxConfig{Policy: config.SandboxPolicyRequired},
		},
		Receipts: config.ReceiptConfig{TTLHours: config.DefaultReceiptTTLHours},
	}

	if err := cfg.ApplyDefaultsAndValidate(cfgPath, config.LoadOptions{RequireAllowedDevices: false}); err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration: %v\n", err)
		return 1
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "save config: %v\n", err)
		return 1
	}
	fmt.Printf("Initialized config: %s\n", cfgPath)
	fmt.Printf("  Device Name: %s\n", cfg.DeviceName)
	fmt.Printf("  State Dir:   %s\n", cfg.StateDir)
	fmt.Printf("  Workspace:   %s (%s, read-only by default)\n", cfg.Workspace.ID, cfg.Workspace.Root)
	fmt.Println("\nNext steps:")
	fmt.Printf("  1. agent-exec-proxy login -config %q\n", cfgPath)
	fmt.Printf("  2. agent-exec-proxy devices list -config %q\n", cfgPath)
	fmt.Printf("  3. agent-exec-proxy devices allow -config %q <controllerDeviceId>\n", cfgPath)
	scope := ""
	if *systemScope {
		scope = " -system"
	}
	fmt.Printf("  4. agent-exec-proxy service install%s -config %q\n", scope, cfgPath)
	return 0
}

func cmdLogin(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	useDevice := fs.Bool("device", false, "use RFC 8628 headless device authorization grant")
	useBrowser := fs.Bool("browser", false, "use PKCE loopback login in local system browser")
	useManual := fs.Bool("manual", false, "use headless PKCE with manual callback URL/code paste")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if (*useDevice && *useBrowser) || (*useDevice && *useManual) || (*useBrowser && *useManual) {
		fmt.Fprintln(os.Stderr, "specify at most one of -device, -browser, or -manual")
		return 2
	}

	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	store := identity.NewCredentialStore(cfg.StateDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mode := "device"
	switch {
	case *useDevice:
		mode = "device"
	case *useBrowser:
		mode = "browser"
	case *useManual:
		mode = "manual"
	case cfg.Auth.DeviceAuthorizeURL != "":
		mode = "device"
	case isHeadlessSession():
		mode = "manual"
	default:
		mode = "browser"
	}

	var creds identity.Credentials
	switch mode {
	case "device":
		creds, err = identity.LoginDeviceCode(ctx, cfg.Auth, store, identity.LoginOptions{
			ExpectedSubject: cfg.ExpectedSubject,
			OnDevicePrompt: func(p identity.DevicePrompt) {
				fmt.Println("Complete sign-in on any browser (phone or computer):")
				fmt.Printf("  Verification URL: %s\n", p.VerificationURI)
				fmt.Printf("  User Code:        %s\n", p.UserCode)
				if p.VerificationURIComplete != "" {
					fmt.Printf("  Direct Link:      %s\n", p.VerificationURIComplete)
				}
				fmt.Printf("Waiting for confirmation (expires in %s)...\n", p.ExpiresIn.Round(time.Second))
			},
		})
	case "manual":
		creds, err = identity.LoginPKCE(ctx, cfg.Auth, store, identity.LoginOptions{
			ExpectedSubject: cfg.ExpectedSubject,
			ManualInput:     os.Stdin,
			OnAuthorizeURL: func(raw string) {
				fmt.Println("Open the following URL in any browser to sign in:")
				fmt.Printf("  %s\n\n", raw)
				fmt.Print("Paste the final callback URL (or authorization code) and press Enter: ")
			},
		})
	case "browser":
		creds, err = identity.LoginPKCE(ctx, cfg.Auth, store, identity.LoginOptions{
			ExpectedSubject: cfg.ExpectedSubject,
			OpenBrowser:     true,
			OnAuthorizeURL: func(raw string) {
				fmt.Println("Opening system browser for ZenMind sign-in. If it does not open, visit:")
				fmt.Printf("  %s\n", raw)
			},
		})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "login failed: %v\n", err)
		return 1
	}

	fmt.Printf("Signed in successfully.\n")
	fmt.Printf("  Subject: %s\n", creds.Subject)
	if creds.Name != "" || creds.Email != "" {
		fmt.Printf("  Account: %s <%s>\n", creds.Name, creds.Email)
	}
	fmt.Printf("  Expires: %s\n", time.Unix(creds.ExpiresAtUnix, 0).Format(time.RFC3339))
	if len(cfg.AllowedDevices) == 0 {
		fmt.Printf("\nNo controller devices allowed yet. Run:\n  agent-exec-proxy devices list -config %q\n", cfgPath)
	}
	return 0
}

func isHeadlessSession() bool {
	if runtime.GOOS == "linux" {
		return os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""
	}
	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != ""
}

func cmdLogout(args []string) int {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	mgr := identity.NewManager(cfg.Auth, identity.NewCredentialStore(cfg.StateDir), identity.ManagerOptions{
		ExpectedSubject: cfg.ExpectedSubject,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := mgr.Logout(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "local credentials cleared (remote revocation warning: %v)\n", err)
		return 0
	}
	fmt.Println("Signed out and cleared local credentials.")
	return 0
}

func cmdWhoami(args []string) int {
	fs := flag.NewFlagSet("whoami", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	mgr := identity.NewManager(cfg.Auth, identity.NewCredentialStore(cfg.StateDir), identity.ManagerOptions{
		ExpectedSubject: cfg.ExpectedSubject,
	})
	_ = mgr.Restore(context.Background())
	snap := mgr.Snapshot()
	if *asJSON {
		return writeJSONStdout(snap)
	}
	fmt.Printf("Status:  %s\n", snap.Status)
	if snap.Subject != "" {
		fmt.Printf("Subject: %s\n", snap.Subject)
	}
	if snap.Name != "" || snap.Email != "" {
		fmt.Printf("Account: %s <%s>\n", snap.Name, snap.Email)
	}
	if snap.ExpiresAtUnix > 0 {
		fmt.Printf("Expires: %s (refreshToken=%t)\n", time.Unix(snap.ExpiresAtUnix, 0).Format(time.RFC3339), snap.HasRefresh)
	}
	if snap.Status != identity.StatusAuthenticated {
		return 1
	}
	return 0
}

func cmdDevices(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: agent-exec-proxy devices <list|allow|revoke> [flags]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("devices "+sub, flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}

	switch sub {
	case "list":
		// The gateway replaces an existing connection with the same device
		// ID. Do not disconnect a live daemon for a directory query.
		lock, err := state.AcquireLock(cfg.StateDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cannot query directory: %v. Use access show for offline permissions.\n", err)
			return 1
		}
		defer lock.Close()
		mgr := identity.NewManager(cfg.Auth, identity.NewCredentialStore(cfg.StateDir), identity.ManagerOptions{
			ExpectedSubject: cfg.ExpectedSubject,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := mgr.Restore(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "authentication required: %v\n", err)
			return 1
		}
		rows, selfID, err := link.FetchDevices(ctx, cfg, mgr, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fetch devices: %v\n", err)
			return 1
		}
		if *asJSON {
			return writeJSONStdout(map[string]any{
				"selfDeviceId":   selfID,
				"allowedDevices": cfg.AllowedDevices,
				"devices":        rows,
			})
		}
		for _, row := range rows {
			mark := " "
			if slices.Contains(cfg.AllowedDevices, row.DeviceID) {
				mark = "*"
			}
			selfTag := ""
			if row.DeviceID == selfID {
				selfTag = " (this device)"
			}
			fmt.Printf("[%s] %-10s %-24s %-8s %s%s\n", mark, row.DeviceID, row.DeviceName, row.Status, row.ToolProtocol, selfTag)
		}
		return 0

	case "allow", "revoke":
		if fs.NArg() != 1 {
			fmt.Fprintf(os.Stderr, "usage: agent-exec-proxy devices %s [-config ...] <deviceId>\n", sub)
			return 2
		}
		id := fs.Arg(0)
		if !jsonutil.ValidDeviceID(id) {
			fmt.Fprintf(os.Stderr, "invalid device ID %q\n", id)
			return 2
		}
		if sub == "allow" {
			if !slices.Contains(cfg.AllowedDevices, id) {
				cfg.AllowedDevices = append(cfg.AllowedDevices, id)
			}
		} else {
			cfg.AllowedDevices = slices.DeleteFunc(cfg.AllowedDevices, func(x string) bool { return x == id })
		}
		if err := config.Save(cfgPath, cfg); err != nil {
			fmt.Fprintf(os.Stderr, "save config: %v\n", err)
			return 1
		}
		fmt.Fprintln(os.Stderr, restartNotice)
		fmt.Printf("Updated allowedDevices in %s: %v\n", cfgPath, cfg.AllowedDevices)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "unknown devices subcommand %q\n", sub)
		return 2
	}
}

const execWarning = "Remote shell commands can read and modify the entire workspace. Without an enforced sandbox they have the service account's file and network access."

func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration check failed: %v\n", err)
		return 1
	}
	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open workspace root failed: %v\n", err)
		return 1
	}
	_ = root.Close()
	if cfg.SearchEnabled() && workspace.NewSearcher(cfg.Workspace.Search, cfg.Workspace.Root) == nil {
		fmt.Fprintln(os.Stderr, "workspace.search is enabled but no compatible rg is available outside this workspace. Set workspace.search.ripgrepPath or disable search.")
		return 1
	}
	fmt.Printf("Workspace tools (configured) read=%t search=%t write=%t edit=%t exec=%t\n", cfg.ReadEnabled(), cfg.SearchEnabled(), cfg.WriteEnabled(), cfg.EditEnabled(), cfg.ExecEnabled())
	mode := "read-only"
	if cfg.WantsRemoteProtocol() {
		mode = "remote-v2-enabled"
	} else if cfg.WantsExecProtocol() {
		mode = "workspace-exec-v1"
	}
	if cfg.ExecEnabled() {
		fmt.Fprintln(os.Stderr, execWarning)
	}
	fmt.Printf("configuration OK (workspace %s, %s, offline)\n", cfg.Workspace.ID, mode)
	return 0
}

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, cfgErr := config.LoadForManagement(cfgPath)
	svcInfo, _ := service.Status(*systemScope)

	report := map[string]any{
		"build":      buildinfo.Current(),
		"configPath": cfgPath,
		"service":    svcInfo,
	}
	if cfgErr != nil {
		report["configValid"] = false
		report["configError"] = cfgErr.Error()
		if *asJSON {
			return writeJSONStdout(report)
		}
		fmt.Printf("Config:  INVALID (%v)\n", cfgErr)
		fmt.Printf("Service: %s (%s)\n", svcInfo.Backend, svcInfo.Detail)
		return 1
	}

	runner := execrunner.New(cfg.Exec, cfg.Workspace.Root, cfg.StateDir, cfgPath)
	remoteSvc := buildRemoteServices(cfg)
	caps := buildCapabilities(cfg, runner, remoteSvc)
	mgr := identity.NewManager(cfg.Auth, identity.NewCredentialStore(cfg.StateDir), identity.ManagerOptions{
		ExpectedSubject: cfg.ExpectedSubject,
	})
	_ = mgr.Restore(context.Background())
	activeGrants, _ := remoteSvc.Consent.Grants().List(false)

	report["configValid"] = true
	report["allowedDevicesCount"] = len(cfg.AllowedDevices)
	report["activeGrantsCount"] = len(activeGrants)
	report["identity"] = mgr.Snapshot()
	report["runtime"] = runner.Facts()
	if cfg.ExecEnabled() {
		report["execWarning"] = execWarning
	}
	report["capabilities"] = caps.Report()
	report["telemetry"] = remoteSvc.Telemetry.Snapshot("", remoteSvc.Consent, caps)
	report["remote"] = map[string]any{
		"desktop":  remoteSvc.Desktop.Describe(),
		"transfer": remoteSvc.Transfer.Describe(),
		"ssh":      remoteSvc.SSH.Describe(),
		"browser":  remoteSvc.Browser.Describe(),
		"computer": remoteSvc.Computer.Describe(),
	}

	if *asJSON {
		return writeJSONStdout(report)
	}
	snap := mgr.Snapshot()
	facts := runner.Facts()
	fmt.Printf("Config:   OK (%s)\n", cfgPath)
	fmt.Printf("Identity: %s (subject=%s)\n", snap.Status, snap.Subject)
	fmt.Printf("Workspace %s read=%t search=%t write=%t edit=%t exec=%t\n", cfg.Workspace.ID, cfg.ReadEnabled(), cfg.SearchEnabled(), cfg.WriteEnabled(), cfg.EditEnabled(), cfg.ExecEnabled())
	for _, health := range caps.Report() {
		if health.Enabled && !health.Available && (health.Name == "workspace.search" || health.Name == "exec.shell") {
			fmt.Printf("%s unavailable (%s)\n", health.Name, health.Detail)
		}
	}
	fmt.Printf("Devices:  %d authorized controllers, %d active remote grants\n", len(cfg.AllowedDevices), len(activeGrants))
	if cfg.ExecEnabled() {
		fmt.Fprintln(os.Stderr, execWarning)
	}
	fmt.Printf("Shell:    %s (available=%t)\n", facts.Shell.Dialect, facts.Shell.Available)
	fmt.Printf("Sandbox:  %s (policy=%s, available=%t, enforced=%t)\n", facts.Sandbox.Backend, facts.Sandbox.Policy, facts.Sandbox.Available, facts.Sandbox.Enforced)
	fmt.Printf("Remote:   telemetry=%t desktop=%t transfer=%t ssh=%t browser=%t computer=%t\n",
		cfg.Remote.Telemetry.Enabled, cfg.DesktopEnabled(), cfg.TransferEnabled(),
		cfg.Remote.SSH.Enabled, cfg.Remote.Browser.Enabled, cfg.Remote.ComputerUse.Enabled)
	fmt.Printf("Service:  %s (installed=%t, running=%t, %s)\n", svcInfo.Backend, svcInfo.Installed, svcInfo.Running, svcInfo.Detail)
	return 0
}

func cmdStatus(args []string) int {
	return cmdDoctor(args)
}

func cmdService(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: agent-exec-proxy service <install|uninstall|start|stop|restart|status> [-config ...] [-system]")
		return 2
	}
	action := args[0]
	fs := flag.NewFlagSet("service "+action, flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "manage system-level service")
	asJSON := fs.Bool("json", false, "output JSON (status only)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	switch action {
	case "install":
		cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
			return 1
		}
		if _, err := config.Load(cfgPath); err != nil {
			fmt.Fprintf(os.Stderr, "config validation failed before service install: %v\n", err)
			return 1
		}
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve executable: %v\n", err)
			return 1
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		paths, _ := config.DefaultPaths(*systemScope)
		if err := service.Install(service.Spec{
			BinaryPath:  exe,
			ConfigPath:  cfgPath,
			LogDir:      paths.LogDir,
			SystemScope: *systemScope,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "service install failed: %v\n", err)
			return 1
		}
		fmt.Println("Service installed and started.")
		return 0

	case "uninstall":
		if err := service.Uninstall(*systemScope); err != nil {
			fmt.Fprintf(os.Stderr, "service uninstall failed: %v\n", err)
			return 1
		}
		fmt.Println("Service uninstalled.")
		return 0

	case "start":
		if err := service.Start(*systemScope); err != nil {
			fmt.Fprintf(os.Stderr, "service start failed: %v\n", err)
			return 1
		}
		fmt.Println("Service started.")
		return 0

	case "stop":
		if err := service.Stop(*systemScope); err != nil {
			fmt.Fprintf(os.Stderr, "service stop failed: %v\n", err)
			return 1
		}
		fmt.Println("Service stopped.")
		return 0

	case "restart":
		if err := service.Restart(*systemScope); err != nil {
			fmt.Fprintf(os.Stderr, "service restart failed: %v\n", err)
			return 1
		}
		fmt.Println("Service restarted.")
		return 0

	case "status":
		info, err := service.Status(*systemScope)
		if err != nil {
			fmt.Fprintf(os.Stderr, "service status failed: %v\n", err)
			return 1
		}
		if *asJSON {
			return writeJSONStdout(info)
		}
		fmt.Printf("Backend:   %s\nInstalled: %t\nRunning:   %t\nDetail:    %s\n", info.Backend, info.Installed, info.Running, info.Detail)
		if info.UnitPath != "" {
			fmt.Printf("Unit:      %s\n", info.UnitPath)
		}
		return 0

	default:
		fmt.Fprintf(os.Stderr, "unknown service action %q\n", action)
		return 2
	}
}

func cmdServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	logJSON := fs.Bool("log-json", false, "emit structured JSON logs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected positional arguments")
		return 2
	}

	var handler slog.Handler
	if *logJSON {
		handler = slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})
	} else {
		handler = slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})
	}
	logger := slog.New(handler)

	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		logger.Error("resolve config path failed", "error", err.Error())
		return 1
	}

	runServe := func(ctx context.Context) error {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return err
		}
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
		remoteSvc := buildRemoteServices(cfg)
		if stopIPC, ipcErr := consent.StartControlServer(ctx, cfg.StateDir, remoteSvc.Consent); ipcErr != nil {
			logger.Warn("local control IPC unavailable", "error", ipcErr.Error())
		} else {
			defer stopIPC()
		}
		caps := buildCapabilities(cfg, runner, remoteSvc)

		client := link.NewClient(cfg, root, authMgr, rcpts, runner, link.ClientOptions{
			Logger:       logger,
			Capabilities: caps,
			Remote:       remoteSvc,
		})
		if cfg.ExecEnabled() {
			logger.Warn(execWarning, "enforced", runner.Facts().Sandbox.Enforced)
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
		client.Run(ctx)
		return nil
	}

	handled, svcErr := service.RunIfWindowsService(runServe)
	if handled {
		if svcErr != nil {
			logger.Error("Windows service exited with error", "error", svcErr.Error())
			return 1
		}
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runServe(ctx); err != nil {
		logger.Error("serve exited with error", "error", err.Error())
		return 1
	}
	return 0
}

func buildRemoteServices(cfg config.Config) *link.RemoteServices {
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

func buildCapabilities(cfg config.Config, runner *execrunner.Runner, remote *link.RemoteServices) *capability.Registry {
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
	search := capability.Health{Name: "workspace.search", Phase: 1, Enabled: cfg.SearchEnabled(), Available: workspace.NewSearcher(cfg.Workspace.Search, cfg.Workspace.Root) != nil}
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

func cmdGrant(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: agent-exec-proxy grant <list|add|revoke> [flags]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("grant "+sub, flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	asJSON := fs.Bool("json", false, "output JSON")
	includeExpired := fs.Bool("all", false, "include expired grants (list only)")
	kindFlag := fs.String("kind", "", "grant kind: desktop | transfer | ssh | browser | computer")
	deviceFlag := fs.String("device", "", "authorized controller device ID")
	modeFlag := fs.String("mode", "", "optional mode scope (e.g. view_only, control, both, upload, download, pty, headless)")
	userFlag := fs.String("user", "", "required OS username for ssh grants")
	appFlag := fs.String("app", "", "optional app scope for computer grants")
	ttlFlag := fs.Duration("ttl", 4*time.Hour, "grant lifetime (e.g. 30m, 4h, 24h; max 168h)")
	noteFlag := fs.String("note", "", "optional operator note")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	store := consent.NewGrantStore(cfg.StateDir, nil)
	audit := consent.NewAuditLogger(cfg.StateDir, nil)

	switch sub {
	case "list":
		grants, err := store.List(*includeExpired)
		if err != nil {
			fmt.Fprintf(os.Stderr, "list grants: %v\n", err)
			return 1
		}
		if *asJSON {
			return writeJSONStdout(grants)
		}
		if len(grants) == 0 {
			fmt.Println("No remote grants found.")
			return 0
		}
		for _, g := range grants {
			fmt.Printf("%s  kind=%-8s device=%-8s mode=%-10s user=%-10s expires=%s\n",
				g.ID, g.Kind, g.DeviceID, g.Mode, g.User, time.Unix(g.ExpiresAtUnix, 0).Format(time.RFC3339))
		}
		return 0

	case "add":
		k := consent.Kind(strings.TrimSpace(*kindFlag))
		if !consent.ValidKind(k) || !jsonutil.ValidDeviceID(*deviceFlag) {
			fmt.Fprintln(os.Stderr, "grant add requires valid -kind (desktop|transfer|ssh|browser|computer) and -device <deviceId>")
			return 2
		}
		if k == consent.KindSSH && strings.TrimSpace(*userFlag) == "" {
			fmt.Fprintln(os.Stderr, "ssh grant requires -user <non-root-username>")
			return 2
		}
		added, err := store.Add(consent.Grant{
			Kind:     k,
			DeviceID: *deviceFlag,
			Mode:     strings.TrimSpace(*modeFlag),
			User:     strings.TrimSpace(*userFlag),
			App:      strings.TrimSpace(*appFlag),
			Note:     strings.TrimSpace(*noteFlag),
		}, *ttlFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "add grant: %v\n", err)
			return 1
		}
		audit.Record(consent.AuditEntry{
			Event: "grant_add", Kind: added.Kind, GrantID: added.ID,
			DeviceID: added.DeviceID, Mode: added.Mode, Target: added.User, Outcome: "added",
		})
		if *asJSON {
			return writeJSONStdout(added)
		}
		fmt.Printf("Granted %s (%s for device %s, expires %s)\n",
			added.ID, added.Kind, added.DeviceID, time.Unix(added.ExpiresAtUnix, 0).Format(time.RFC3339))
		return 0

	case "revoke":
		if fs.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: agent-exec-proxy grant revoke [-config ...] <grantId>")
			return 2
		}
		id := fs.Arg(0)
		removed, err := store.Revoke(id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "revoke grant: %v\n", err)
			return 1
		}
		if !removed {
			fmt.Fprintf(os.Stderr, "grant %q not found\n", id)
			return 1
		}
		audit.Record(consent.AuditEntry{Event: "grant_revoke", GrantID: id, Outcome: "revoked"})
		fmt.Printf("Revoked grant %s\n", id)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "unknown grant subcommand %q\n", sub)
		return 2
	}
}

func cmdSessions(args []string) int {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	resp, err := consent.SendControlRequest(cfg.StateDir, consent.ControlRequest{Action: "sessions"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "sessions query failed: %s\n", resp.Error)
		return 1
	}
	if *asJSON {
		return writeJSONStdout(resp.Sessions)
	}
	if len(resp.Sessions) == 0 {
		fmt.Println("No active remote sessions.")
		return 0
	}
	for _, s := range resp.Sessions {
		fmt.Printf("%s  kind=%-8s device=%-8s mode=%-10s target=%s expires=%s\n",
			s.ID, s.Kind, s.DeviceID, s.Mode, s.Target, time.Unix(s.ExpiresAtUnix, 0).Format(time.RFC3339))
	}
	return 0
}

func cmdKick(args []string) int {
	fs := flag.NewFlagSet("kick", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	sessionID := fs.String("session", "", "specific sessionId to terminate (omit or pass -all to kick all)")
	all := fs.Bool("all", false, "terminate all active remote sessions")
	reason := fs.String("reason", "local_operator_kick", "reason recorded in audit log")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	resp, err := consent.SendControlRequest(cfg.StateDir, consent.ControlRequest{
		Action:    "kick",
		SessionID: strings.TrimSpace(*sessionID),
		All:       *all || strings.TrimSpace(*sessionID) == "",
		Reason:    strings.TrimSpace(*reason),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "kick failed: %s\n", resp.Error)
		return 1
	}
	if *asJSON {
		return writeJSONStdout(resp)
	}
	fmt.Printf("Terminated %d active remote session(s).\n", resp.Kicked)
	return 0
}

func cmdAudit(args []string) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	limit := fs.Int("limit", 50, "maximum recent audit entries to display")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		return 1
	}
	entries, err := consent.NewAuditLogger(cfg.StateDir, nil).Tail(*limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read audit log: %v\n", err)
		return 1
	}
	if *asJSON {
		return writeJSONStdout(entries)
	}
	if len(entries) == 0 {
		fmt.Println("No remote audit entries recorded.")
		return 0
	}
	for _, e := range entries {
		fmt.Printf("%s  event=%-14s kind=%-8s device=%-8s outcome=%s %s\n",
			e.Timestamp, e.Event, e.Kind, e.DeviceID, e.Outcome, e.Detail)
	}
	return 0
}
