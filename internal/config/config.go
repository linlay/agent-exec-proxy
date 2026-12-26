// Package config loads, validates, and persists agent-exec-proxy configuration
// using platform-native defaults and strict path containment rules.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

const (
	DefaultScope              = "openid email profile offline_access"
	DefaultRedirectURI        = "http://127.0.0.1/api/auth/oidc/callback"
	DefaultReadMaxFileBytes   = 1 << 20
	DefaultReadMaxPageBytes   = 64 << 10
	DefaultWriteMaxFileBytes  = 1 << 20
	DefaultExecTimeoutSeconds = 60
	MaxExecTimeoutSeconds     = 120
	DefaultExecOutputBytes    = 256 << 10
	MaxExecOutputBytes        = 1 << 20
	DefaultExecConcurrency    = 4
	MaxExecConcurrency        = 16
	DefaultReceiptTTLHours    = 24
	MaxReceiptTTLHours        = 168
	SandboxPolicyRequired     = "required"
	SandboxPolicyBestEffort   = "best_effort"
	SandboxPolicyOff          = "off"

	TransferScopeWorkspaceOnly = "workspace_only"
	TransferScopeTransferBox   = "transfer_box"
	TransferScopeCustomRoots   = "custom_roots"

	DefaultTransferMaxFileBytes int64 = 2 << 30 // 2 GiB
	MaxTransferMaxFileBytes     int64 = 10 << 30
	DefaultDesktopSessionMins         = 30
	MaxDesktopSessionMins             = 120
	DefaultSSHSessionMins             = 30
	MaxSSHSessionMins                 = 120
	DefaultSSHConcurrency             = 2
	MaxSSHConcurrency                 = 8
	DefaultComputerSessionMins        = 30
	MaxComputerSessionMins            = 120
	DefaultConsentTimeoutSecs         = 30
	MaxConsentTimeoutSecs             = 120

	SSHModePTY = "pty"
)

var unixUsernamePattern = regexp.MustCompile(`^[a-z_][a-z0-9._-]{0,31}$`)

type Config struct {
	Brand           string          `json:"brand,omitempty"`
	GatewayURL      string          `json:"gatewayUrl"`
	DeviceName      string          `json:"deviceName"`
	ExpectedSubject string          `json:"expectedSubject,omitempty"`
	ControllerPin   bool            `json:"controllerPin,omitempty"`
	AllowedDevices  []string        `json:"allowedDevices"`
	StateDir        string          `json:"stateDir"`
	Auth            AuthConfig      `json:"auth"`
	Workspace       WorkspaceConfig `json:"workspace"`
	Exec            ExecConfig      `json:"exec,omitempty"`
	Receipts        ReceiptConfig   `json:"receipts,omitempty"`
	Remote          RemoteConfig    `json:"remote,omitempty"`
}

const (
	AuthOIDC           = "oidc"
	AuthCookieExchange = "cookie-exchange"
)

// AuthConfig is a public profile. Cookie exchange and native OIDC are disjoint.
type AuthConfig struct {
	AuthMode           string `json:"authMode,omitempty"`
	Issuer             string `json:"issuer,omitempty"`
	ClientID           string `json:"clientId,omitempty"`
	DeviceAuthorizeURL string `json:"deviceAuthorizeUrl,omitempty"`
	AuthorizeURL       string `json:"authorizeUrl,omitempty"`
	TokenURL           string `json:"tokenUrl"`
	JWKSURL            string `json:"jwksUrl,omitempty"`
	WellKnownURL       string `json:"wellKnownUrl,omitempty"`
	UserInfoURL        string `json:"userInfoUrl"`
	RevocationURL      string `json:"revocationUrl,omitempty"`
	Scope              string `json:"scope,omitempty"`
	RedirectURI        string `json:"redirectUri,omitempty"`
	BrowserOrigin      string `json:"browserOrigin,omitempty"`
	LoginURL           string `json:"loginUrl,omitempty"`
	CompletionURL      string `json:"loginCompletionUrl,omitempty"`
	SessionURL         string `json:"browserSessionUrl,omitempty"`
	RefreshURL         string `json:"tokenRefreshUrl,omitempty"`
	LogoutURL          string `json:"logoutUrl,omitempty"`
	BusinessTokenPath  string `json:"businessTokenPath,omitempty"`
	AccountIDPath      string `json:"accountIdPath,omitempty"`
	NamePath           string `json:"namePath,omitempty"`
	EmailPath          string `json:"emailPath,omitempty"`
}

type WorkspaceConfig struct {
	ID      string       `json:"id"`
	Root    string       `json:"root,omitempty"`
	Folders []Folder     `json:"folders,omitempty"`
	Read    ReadPolicy   `json:"read,omitempty"`
	Search  SearchPolicy `json:"search,omitempty"`
	Edit    EditPolicy   `json:"edit,omitempty"`
	Write   WritePolicy  `json:"write,omitempty"`
}

type SearchPolicy struct {
	Enabled     bool   `json:"enabled"`
	RipgrepPath string `json:"ripgrepPath,omitempty"`
}

type EditPolicy struct {
	Enabled bool `json:"enabled"`
}

type ReadPolicy struct {
	Enabled      *bool `json:"enabled,omitempty"`
	MaxFileBytes int   `json:"maxFileBytes,omitempty"`
	MaxPageBytes int   `json:"maxPageBytes,omitempty"`
}

type WritePolicy struct {
	Enabled            bool     `json:"enabled"`
	MaxFileBytes       int      `json:"maxFileBytes,omitempty"`
	AllowCreateParents bool     `json:"allowCreateParents,omitempty"`
	DenyGlobs          []string `json:"denyGlobs,omitempty"`
}

type ExecConfig struct {
	Enabled           bool          `json:"enabled"`
	Shell             string        `json:"shell,omitempty"`
	MaxTimeoutSeconds int           `json:"maxTimeoutSeconds,omitempty"`
	MaxOutputBytes    int           `json:"maxOutputBytes,omitempty"`
	MaxConcurrency    int           `json:"maxConcurrency,omitempty"`
	Sandbox           SandboxConfig `json:"sandbox,omitempty"`
}

type SandboxConfig struct {
	Policy string `json:"policy,omitempty"`
}

type ReceiptConfig struct {
	TTLHours int `json:"ttlHours,omitempty"`
}

// RemoteConfig holds Phase 2-4 capability policies. Every capability defaults to disabled
// and requires explicit opt-in plus session-level user consent or a time-bounded grant.
type RemoteConfig struct {
	Consent      ConsentConfig      `json:"consent,omitempty"`
	Telemetry    TelemetryConfig    `json:"telemetry,omitempty"`
	Desktop      DesktopConfig      `json:"desktop,omitempty"`
	FileTransfer FileTransferConfig `json:"fileTransfer,omitempty"`
	SSH          SSHConfig          `json:"ssh,omitempty"`
	Browser      BrowserConfig      `json:"browser,omitempty"`
	ComputerUse  ComputerUseConfig  `json:"computerUse,omitempty"`
}

type ConsentConfig struct {
	RequireExplicitGrant *bool `json:"requireExplicitGrant,omitempty"`
	TimeoutSeconds       int   `json:"timeoutSeconds,omitempty"`
}

type TelemetryConfig struct {
	Enabled bool `json:"enabled"`
}

type DesktopConfig struct {
	ViewEnabled       bool   `json:"viewEnabled"`
	ControlEnabled    bool   `json:"controlEnabled"`
	ClipboardEnabled  bool   `json:"clipboardEnabled"`
	RFBAddress        string `json:"rfbAddress,omitempty"`
	MaxSessionMinutes int    `json:"maxSessionMinutes,omitempty"`
}

type FileTransferConfig struct {
	UploadEnabled   bool     `json:"uploadEnabled"`
	DownloadEnabled bool     `json:"downloadEnabled"`
	Scope           string   `json:"scope,omitempty"`
	TransferBoxDir  string   `json:"transferBoxDir,omitempty"`
	CustomRoots     []string `json:"customRoots,omitempty"`
	MaxFileBytes    int64    `json:"maxFileBytes,omitempty"`
}

type SSHConfig struct {
	Enabled           bool     `json:"enabled"`
	AllowedUsers      []string `json:"allowedUsers,omitempty"`
	MaxSessionMinutes int      `json:"maxSessionMinutes,omitempty"`
	MaxConcurrency    int      `json:"maxConcurrency,omitempty"`
}

type BrowserConfig struct {
	Enabled           bool   `json:"enabled"`
	HeadlessDir       string `json:"headlessDir,omitempty"`
	MaxSessionMinutes int    `json:"maxSessionMinutes,omitempty"`
}

type ComputerUseConfig struct {
	Enabled           bool     `json:"enabled"`
	AllowedApps       []string `json:"allowedApps,omitempty"`
	BlockedApps       []string `json:"blockedApps,omitempty"`
	MaxSessionMinutes int      `json:"maxSessionMinutes,omitempty"`
}

// LoadOptions controls strictness for serve/check vs onboarding management commands.
type LoadOptions struct {
	RequireAllowedDevices bool
	AllowMissingFolders   bool
}

func Load(path string) (Config, error) {
	return LoadWithOptions(path, LoadOptions{RequireAllowedDevices: true})
}

func LoadForManagement(path string) (Config, error) {
	return LoadWithOptions(path, LoadOptions{RequireAllowedDevices: false})
}

func LoadWithOptions(path string, opts LoadOptions) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := jsonutil.StrictDecode(data, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid config: %w", err)
	}
	if err := cfg.ApplyDefaultsAndValidate(path, opts); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Save writes config atomically with 0600 permissions.
func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if len(cfg.Workspace.Folders) > 0 {
		cfg.Workspace.Root = ""
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return state.AtomicWriteFile(path, data, 0o600)
}

func (c Config) ReadEnabled() bool {
	return c.Workspace.Read.Enabled == nil || *c.Workspace.Read.Enabled
}

func (c Config) SearchEnabled() bool { return c.Workspace.Search.Enabled }

func (c Config) EditEnabled() bool { return c.Workspace.Edit.Enabled }

func (c Config) WriteEnabled() bool {
	return c.Workspace.Write.Enabled
}

func (c Config) ExecEnabled() bool {
	return c.Exec.Enabled
}

func (c Config) DesktopEnabled() bool {
	return c.Remote.Desktop.ViewEnabled || c.Remote.Desktop.ControlEnabled
}

func (c Config) TransferEnabled() bool {
	return c.Remote.FileTransfer.UploadEnabled || c.Remote.FileTransfer.DownloadEnabled
}

func (c Config) WantsRemoteProtocol() bool {
	return c.Remote.Telemetry.Enabled ||
		c.DesktopEnabled() ||
		c.TransferEnabled() ||
		c.Remote.SSH.Enabled ||
		c.Remote.Browser.Enabled ||
		c.Remote.ComputerUse.Enabled
}

func (c Config) WantsExecProtocol() bool {
	return c.SearchEnabled() || c.EditEnabled() || c.WriteEnabled() || c.ExecEnabled() || c.WantsRemoteProtocol()
}

func (c Config) ConsentRequired() bool {
	return c.Remote.Consent.RequireExplicitGrant == nil || *c.Remote.Consent.RequireExplicitGrant
}

func (c *Config) ApplyDefaultsAndValidate(configPath string, opts LoadOptions) error {
	if err := validateBrand(c.Brand); err != nil {
		return err
	}
	if err := validateHTTPSOrigin(c.GatewayURL, "gatewayUrl"); err != nil {
		return err
	}
	if !jsonutil.ValidText(c.DeviceName, 128) {
		return errors.New("deviceName must be 1..128 trimmed non-control characters")
	}
	if c.ExpectedSubject != "" && !jsonutil.ValidText(c.ExpectedSubject, 256) {
		return errors.New("invalid expectedSubject")
	}
	if opts.RequireAllowedDevices && len(c.AllowedDevices) == 0 {
		return errors.New("allowedDevices must name at least one controller device ID")
	}
	seen := make(map[string]struct{}, len(c.AllowedDevices))
	for _, id := range c.AllowedDevices {
		if !jsonutil.ValidDeviceID(id) {
			return fmt.Errorf("invalid controller device ID %q", id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("duplicate controller device ID %q", id)
		}
		seen[id] = struct{}{}
	}
	if err := c.Auth.applyDefaultsAndValidate(); err != nil {
		return err
	}
	if !jsonutil.ValidWorkspaceID(c.Workspace.ID) {
		return errors.New("invalid workspace.id")
	}
	if err := validateCleanLocalAbsolutePath(c.StateDir, "stateDir"); err != nil {
		return err
	}
	stateDir, err := filepath.EvalSymlinks(c.StateDir)
	if err != nil || isFilesystemRoot(stateDir) {
		return errors.New("stateDir must resolve to an existing non-root directory")
	}
	if info, err := os.Stat(stateDir); err != nil || !info.IsDir() {
		return errors.New("stateDir must be a directory")
	}
	c.StateDir = stateDir

	if c.Workspace.Folders != nil {
		if err := c.validateFolders(configPath, opts.AllowMissingFolders); err != nil {
			return err
		}
		if configPath != "" && pathInside(c.StateDir, configPath) {
			return errors.New("config file must be outside stateDir")
		}
	} else {
		if err := validateCleanLocalAbsolutePath(c.Workspace.Root, "workspace.root"); err != nil {
			return err
		}
		wsRoot, err := filepath.EvalSymlinks(c.Workspace.Root)
		if err != nil || isFilesystemRoot(wsRoot) {
			return errors.New("workspace.root must resolve to an existing non-root directory")
		}
		if info, err := os.Stat(wsRoot); err != nil || !info.IsDir() {
			return errors.New("workspace.root must be a directory")
		}
		c.Workspace.Root = wsRoot

		if configPath != "" {
			absCfg, err := filepath.Abs(configPath)
			if err != nil {
				return err
			}
			resolvedCfg, err := filepath.EvalSymlinks(absCfg)
			if err != nil {
				resolvedCfg = absCfg
			}
			if pathInside(c.Workspace.Root, resolvedCfg) || pathInside(c.StateDir, resolvedCfg) {
				return errors.New("config file must be outside workspace.root and stateDir")
			}
		}
		if pathInside(c.Workspace.Root, c.StateDir) || pathInside(c.StateDir, c.Workspace.Root) {
			return errors.New("workspace.root and stateDir must not contain each other")
		}
	}
	if err := c.applyToolDefaultsAndValidate(); err != nil {
		return err
	}
	return c.applyRemoteDefaultsAndValidate()
}

func (a *AuthConfig) applyDefaultsAndValidate() error {
	if a.AuthMode == AuthCookieExchange {
		return a.validateCookieExchange()
	}
	if a.AuthMode != "" && a.AuthMode != AuthOIDC {
		return errors.New("unsupported auth.authMode")
	}
	a.AuthMode = AuthOIDC
	if a.BrowserOrigin != "" || a.LoginURL != "" || a.CompletionURL != "" || a.SessionURL != "" ||
		a.RefreshURL != "" || a.LogoutURL != "" || a.BusinessTokenPath != "" || a.AccountIDPath != "" || a.NamePath != "" || a.EmailPath != "" {
		return errors.New("cookie exchange settings require authMode cookie-exchange")
	}
	if err := validateHTTPSURL(a.Issuer, "auth.issuer", false); err != nil {
		return err
	}
	if !jsonutil.ValidText(a.ClientID, 256) {
		return errors.New("auth.clientId is required")
	}
	if a.DeviceAuthorizeURL == "" && a.AuthorizeURL == "" {
		return errors.New("auth requires at least one of deviceAuthorizeUrl or authorizeUrl")
	}
	if a.DeviceAuthorizeURL != "" {
		if err := validateHTTPSURL(a.DeviceAuthorizeURL, "auth.deviceAuthorizeUrl", false); err != nil {
			return err
		}
	}
	if a.AuthorizeURL != "" {
		if err := validateHTTPSURL(a.AuthorizeURL, "auth.authorizeUrl", false); err != nil {
			return err
		}
	}
	if err := validateHTTPSURL(a.TokenURL, "auth.tokenUrl", false); err != nil {
		return err
	}
	if a.JWKSURL == "" && a.WellKnownURL == "" {
		return errors.New("auth requires jwksUrl or wellKnownUrl")
	}
	if a.JWKSURL != "" {
		if err := validateHTTPSURL(a.JWKSURL, "auth.jwksUrl", false); err != nil {
			return err
		}
	}
	if a.WellKnownURL != "" {
		if err := validateHTTPSURL(a.WellKnownURL, "auth.wellKnownUrl", false); err != nil {
			return err
		}
	}
	if err := validateHTTPSURL(a.UserInfoURL, "auth.userInfoUrl", false); err != nil {
		return err
	}
	if a.RevocationURL != "" {
		if err := validateHTTPSURL(a.RevocationURL, "auth.revocationUrl", false); err != nil {
			return err
		}
	}
	if strings.TrimSpace(a.Scope) == "" {
		a.Scope = DefaultScope
	} else if !jsonutil.ValidText(a.Scope, 512) {
		return errors.New("invalid auth.scope")
	}
	if strings.TrimSpace(a.RedirectURI) == "" {
		a.RedirectURI = DefaultRedirectURI
	} else {
		u, err := url.Parse(a.RedirectURI)
		if err != nil || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("auth.redirectUri must be a loopback HTTP callback URL")
		}
	}
	return nil
}

func (a AuthConfig) validateCookieExchange() error {
	if a.Issuer != "" || a.ClientID != "" || a.DeviceAuthorizeURL != "" || a.AuthorizeURL != "" ||
		a.JWKSURL != "" || a.WellKnownURL != "" || a.RevocationURL != "" || a.Scope != "" || a.RedirectURI != "" {
		return errors.New("cookie exchange cannot include OIDC settings")
	}
	if err := validateHTTPSOrigin(a.BrowserOrigin, "auth.browserOrigin"); err != nil {
		return err
	}
	for key, endpoint := range map[string]string{
		"loginUrl": a.LoginURL, "loginCompletionUrl": a.CompletionURL, "browserSessionUrl": a.SessionURL,
		"tokenUrl": a.TokenURL, "tokenRefreshUrl": a.RefreshURL, "userInfoUrl": a.UserInfoURL, "logoutUrl": a.LogoutURL,
	} {
		if err := validateHTTPSURL(endpoint, "auth."+key, false); err != nil {
			return err
		}
		u, _ := url.Parse(endpoint)
		if "https://"+u.Host != a.BrowserOrigin || strings.ContainsAny(endpoint, `\#`) {
			return fmt.Errorf("auth.%s must be same-origin with browserOrigin", key)
		}
	}
	if a.BusinessTokenPath != "id_token" {
		return errors.New("cookie exchange requires businessTokenPath id_token")
	}
	for _, key := range []string{a.AccountIDPath, a.NamePath, a.EmailPath} {
		if !jsonutil.ValidText(key, 128) || strings.Contains(key, "..") || strings.Trim(key, ".") != key {
			return errors.New("invalid cookie exchange userInfo path")
		}
	}
	return nil
}

func (c *Config) applyToolDefaultsAndValidate() error {
	if c.Workspace.Read.MaxFileBytes == 0 {
		c.Workspace.Read.MaxFileBytes = DefaultReadMaxFileBytes
	}
	if c.Workspace.Read.MaxFileBytes < 1024 || c.Workspace.Read.MaxFileBytes > 4<<20 {
		return errors.New("workspace.read.maxFileBytes must be between 1 KiB and 4 MiB")
	}
	if c.Workspace.Read.MaxPageBytes == 0 {
		c.Workspace.Read.MaxPageBytes = DefaultReadMaxPageBytes
	}
	if c.Workspace.Read.MaxPageBytes < 1024 || c.Workspace.Read.MaxPageBytes > 256<<10 {
		return errors.New("workspace.read.maxPageBytes must be between 1 KiB and 256 KiB")
	}
	if c.Workspace.Write.MaxFileBytes == 0 {
		c.Workspace.Write.MaxFileBytes = DefaultWriteMaxFileBytes
	}
	if c.Workspace.Write.MaxFileBytes < 1024 || c.Workspace.Write.MaxFileBytes > 4<<20 {
		return errors.New("workspace.write.maxFileBytes must be between 1 KiB and 4 MiB")
	}
	if p := c.Workspace.Search.RipgrepPath; p != "" {
		if err := validateCleanLocalAbsolutePath(p, "workspace.search.ripgrepPath"); err != nil {
			return err
		}
	}
	for _, pattern := range c.Workspace.Write.DenyGlobs {
		if _, err := path.Match(pattern, ""); err != nil || strings.TrimSpace(pattern) == "" || len(pattern) > 256 {
			return errors.New("invalid workspace.write.denyGlobs pattern")
		}
	}

	if c.Exec.MaxTimeoutSeconds == 0 {
		c.Exec.MaxTimeoutSeconds = DefaultExecTimeoutSeconds
	}
	if c.Exec.MaxTimeoutSeconds < 1 || c.Exec.MaxTimeoutSeconds > MaxExecTimeoutSeconds {
		return fmt.Errorf("exec.maxTimeoutSeconds must be between 1 and %d", MaxExecTimeoutSeconds)
	}
	if c.Exec.MaxOutputBytes == 0 {
		c.Exec.MaxOutputBytes = DefaultExecOutputBytes
	}
	if c.Exec.MaxOutputBytes < 4096 || c.Exec.MaxOutputBytes > MaxExecOutputBytes {
		return errors.New("exec.maxOutputBytes must be between 4 KiB and 1 MiB")
	}
	if c.Exec.MaxConcurrency == 0 {
		c.Exec.MaxConcurrency = DefaultExecConcurrency
	}
	if c.Exec.MaxConcurrency < 1 || c.Exec.MaxConcurrency > MaxExecConcurrency {
		return fmt.Errorf("exec.maxConcurrency must be between 1 and %d", MaxExecConcurrency)
	}
	if c.Exec.Shell != "" {
		if err := validateCleanLocalAbsolutePath(c.Exec.Shell, "exec.shell"); err != nil {
			return err
		}
	}
	if c.Exec.Sandbox.Policy == "" {
		c.Exec.Sandbox.Policy = SandboxPolicyRequired
	}
	if !slices.Contains([]string{SandboxPolicyRequired, SandboxPolicyBestEffort, SandboxPolicyOff}, c.Exec.Sandbox.Policy) {
		return errors.New("exec.sandbox.policy must be required, best_effort, or off")
	}

	if c.Receipts.TTLHours == 0 {
		c.Receipts.TTLHours = DefaultReceiptTTLHours
	}
	if c.Receipts.TTLHours < 1 || c.Receipts.TTLHours > MaxReceiptTTLHours {
		return fmt.Errorf("receipts.ttlHours must be between 1 and %d", MaxReceiptTTLHours)
	}
	return nil
}

func (c *Config) applyRemoteDefaultsAndValidate() error {
	// Consent policy.
	if c.Remote.Consent.TimeoutSeconds == 0 {
		c.Remote.Consent.TimeoutSeconds = DefaultConsentTimeoutSecs
	}
	if c.Remote.Consent.TimeoutSeconds < 5 || c.Remote.Consent.TimeoutSeconds > MaxConsentTimeoutSecs {
		return fmt.Errorf("remote.consent.timeoutSeconds must be between 5 and %d", MaxConsentTimeoutSecs)
	}

	// Desktop remote control.
	if c.Remote.Desktop.ControlEnabled && !c.Remote.Desktop.ViewEnabled {
		c.Remote.Desktop.ViewEnabled = true
	}
	if c.Remote.Desktop.MaxSessionMinutes == 0 {
		c.Remote.Desktop.MaxSessionMinutes = DefaultDesktopSessionMins
	}
	if c.Remote.Desktop.MaxSessionMinutes < 1 || c.Remote.Desktop.MaxSessionMinutes > MaxDesktopSessionMins {
		return fmt.Errorf("remote.desktop.maxSessionMinutes must be between 1 and %d", MaxDesktopSessionMins)
	}
	if c.Remote.Desktop.RFBAddress != "" {
		if err := validateLoopbackAddress(c.Remote.Desktop.RFBAddress, "remote.desktop.rfbAddress"); err != nil {
			return err
		}
	}

	// Bidirectional file transfer.
	if c.Remote.FileTransfer.Scope == "" {
		c.Remote.FileTransfer.Scope = TransferScopeWorkspaceOnly
	}
	if !slices.Contains([]string{TransferScopeWorkspaceOnly, TransferScopeTransferBox, TransferScopeCustomRoots}, c.Remote.FileTransfer.Scope) {
		return errors.New("remote.fileTransfer.scope must be workspace_only, transfer_box, or custom_roots")
	}
	if c.Remote.FileTransfer.MaxFileBytes == 0 {
		c.Remote.FileTransfer.MaxFileBytes = DefaultTransferMaxFileBytes
	}
	if c.Remote.FileTransfer.MaxFileBytes < 1024 || c.Remote.FileTransfer.MaxFileBytes > MaxTransferMaxFileBytes {
		return errors.New("remote.fileTransfer.maxFileBytes must be between 1 KiB and 10 GiB")
	}
	if c.Remote.FileTransfer.TransferBoxDir != "" {
		if err := c.validateExternalRootDir(c.Remote.FileTransfer.TransferBoxDir, "remote.fileTransfer.transferBoxDir"); err != nil {
			return err
		}
	}
	if c.Remote.FileTransfer.Scope == TransferScopeTransferBox && c.TransferEnabled() && c.Remote.FileTransfer.TransferBoxDir == "" {
		return errors.New("remote.fileTransfer.transferBoxDir is required when scope is transfer_box")
	}
	if c.Remote.FileTransfer.Scope == TransferScopeCustomRoots && c.TransferEnabled() && len(c.Remote.FileTransfer.CustomRoots) == 0 {
		return errors.New("remote.fileTransfer.customRoots must be non-empty when scope is custom_roots")
	}
	for i, rootDir := range c.Remote.FileTransfer.CustomRoots {
		if err := c.validateExternalRootDir(rootDir, fmt.Sprintf("remote.fileTransfer.customRoots[%d]", i)); err != nil {
			return err
		}
	}

	// Linux PTY.
	if c.Remote.SSH.MaxSessionMinutes == 0 {
		c.Remote.SSH.MaxSessionMinutes = DefaultSSHSessionMins
	}
	if c.Remote.SSH.MaxSessionMinutes < 1 || c.Remote.SSH.MaxSessionMinutes > MaxSSHSessionMins {
		return fmt.Errorf("remote.ssh.maxSessionMinutes must be between 1 and %d", MaxSSHSessionMins)
	}
	if c.Remote.SSH.MaxConcurrency == 0 {
		c.Remote.SSH.MaxConcurrency = DefaultSSHConcurrency
	}
	if c.Remote.SSH.MaxConcurrency < 1 || c.Remote.SSH.MaxConcurrency > MaxSSHConcurrency {
		return fmt.Errorf("remote.ssh.maxConcurrency must be between 1 and %d", MaxSSHConcurrency)
	}
	if c.Remote.SSH.Enabled {
		if len(c.Remote.SSH.AllowedUsers) == 0 {
			return errors.New("remote.ssh.allowedUsers must list at least one non-root Linux user when remote.ssh.enabled is true")
		}
		for _, u := range c.Remote.SSH.AllowedUsers {
			if u == "root" || !unixUsernamePattern.MatchString(u) {
				return fmt.Errorf("invalid or forbidden remote.ssh.allowedUsers entry %q", u)
			}
		}
	}

	// Phase 3: Remote Browser Use.
	if c.Remote.Browser.MaxSessionMinutes == 0 {
		c.Remote.Browser.MaxSessionMinutes = DefaultDesktopSessionMins
	}
	if c.Remote.Browser.MaxSessionMinutes < 1 || c.Remote.Browser.MaxSessionMinutes > MaxDesktopSessionMins {
		return fmt.Errorf("remote.browser.maxSessionMinutes must be between 1 and %d", MaxDesktopSessionMins)
	}
	if c.Remote.Browser.HeadlessDir != "" {
		if err := c.validateExternalRootDir(c.Remote.Browser.HeadlessDir, "remote.browser.headlessDir"); err != nil {
			return err
		}
	}
	if c.Remote.Browser.Enabled && c.Remote.Browser.HeadlessDir == "" {
		return errors.New("remote.browser.enabled requires headlessDir")
	}

	// Phase 4: Remote Computer Use.
	if c.Remote.ComputerUse.MaxSessionMinutes == 0 {
		c.Remote.ComputerUse.MaxSessionMinutes = DefaultComputerSessionMins
	}
	if c.Remote.ComputerUse.MaxSessionMinutes < 1 || c.Remote.ComputerUse.MaxSessionMinutes > MaxComputerSessionMins {
		return fmt.Errorf("remote.computerUse.maxSessionMinutes must be between 1 and %d", MaxComputerSessionMins)
	}
	for _, app := range c.Remote.ComputerUse.AllowedApps {
		if !jsonutil.ValidText(app, 128) {
			return fmt.Errorf("invalid remote.computerUse.allowedApps entry %q", app)
		}
	}
	for _, app := range c.Remote.ComputerUse.BlockedApps {
		if !jsonutil.ValidText(app, 128) {
			return fmt.Errorf("invalid remote.computerUse.blockedApps entry %q", app)
		}
	}
	return nil
}

func (c Config) validateExternalRootDir(p, field string) error {
	if err := validateCleanLocalAbsolutePath(p, field); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil || isFilesystemRoot(resolved) {
		return fmt.Errorf("%s must resolve to an existing non-root directory", field)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%s must be an existing directory", field)
	}
	if pathInside(c.StateDir, resolved) || pathInside(resolved, c.StateDir) {
		return fmt.Errorf("%s must not overlap stateDir", field)
	}
	return nil
}

func validateLoopbackAddress(addr, field string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s must be a host:port loopback address", field)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%s has invalid port", field)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s must use a loopback IP (127.0.0.1 or ::1)", field)
	}
	return nil
}

func validateHTTPSOrigin(raw, field string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || raw != "https://"+u.Host {
		return fmt.Errorf("%s must be an HTTPS origin without path, credentials, query, or fragment", field)
	}
	return nil
}

func validateHTTPSURL(raw, field string, allowQuery bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (!allowQuery && (u.RawQuery != "" || u.ForceQuery)) {
		return fmt.Errorf("%s must be an HTTPS URL without credentials or fragment", field)
	}
	return nil
}

func validateCleanLocalAbsolutePath(p, field string) error {
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("%s must be a clean absolute path", field)
	}
	// Reject UNC / extended device paths on all platforms (especially Windows).
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return fmt.Errorf("%s must be a local filesystem path, not a UNC or network share path", field)
	}
	if runtime.GOOS == "windows" && len(p) >= 2 && p[1] == ':' && len(p) == 2 {
		return fmt.Errorf("%s must include a directory path", field)
	}
	return nil
}

func isFilesystemRoot(p string) bool {
	return filepath.Dir(p) == p
}

func pathInside(root, candidate string) bool {
	base, err := os.Stat(root)
	if err != nil {
		return true
	}
	cur := candidate
	for {
		info, err := os.Stat(cur)
		if err == nil && os.SameFile(base, info) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}
