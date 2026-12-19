// Package config loads, validates, and persists agent-exec-proxy configuration
// using platform-native defaults and strict path containment rules.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
)

type Config struct {
	GatewayURL      string          `json:"gatewayUrl"`
	DeviceName      string          `json:"deviceName"`
	ExpectedSubject string          `json:"expectedSubject,omitempty"`
	AllowedDevices  []string        `json:"allowedDevices"`
	StateDir        string          `json:"stateDir"`
	Auth            AuthConfig      `json:"auth"`
	Workspace       WorkspaceConfig `json:"workspace"`
	Exec            ExecConfig      `json:"exec,omitempty"`
	Receipts        ReceiptConfig   `json:"receipts,omitempty"`
	Remote          RemoteConfig    `json:"remote,omitempty"`
}

// AuthConfig mirrors zenmind-desktop's Native OIDC contract with explicit HTTPS
// endpoints, a public client (no clientSecret), and RFC 8628 headless device login.
type AuthConfig struct {
	Issuer             string `json:"issuer"`
	ClientID           string `json:"clientId"`
	DeviceAuthorizeURL string `json:"deviceAuthorizeUrl,omitempty"`
	AuthorizeURL       string `json:"authorizeUrl,omitempty"`
	TokenURL           string `json:"tokenUrl"`
	JWKSURL            string `json:"jwksUrl,omitempty"`
	WellKnownURL       string `json:"wellKnownUrl,omitempty"`
	UserInfoURL        string `json:"userInfoUrl"`
	RevocationURL      string `json:"revocationUrl,omitempty"`
	Scope              string `json:"scope,omitempty"`
	RedirectURI        string `json:"redirectUri,omitempty"`
}

type WorkspaceConfig struct {
	ID    string      `json:"id"`
	Root  string      `json:"root"`
	Read  ReadPolicy  `json:"read,omitempty"`
	Write WritePolicy `json:"write,omitempty"`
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

// RemoteConfig holds Phase 2-4 capability toggles (all disabled by default in Phase 1).
type RemoteConfig struct {
	Telemetry    TelemetryConfig    `json:"telemetry,omitempty"`
	Desktop      DesktopConfig      `json:"desktop,omitempty"`
	FileTransfer FileTransferConfig `json:"fileTransfer,omitempty"`
	SSH          SSHConfig          `json:"ssh,omitempty"`
	Browser      BrowserConfig      `json:"browser,omitempty"`
	ComputerUse  ComputerUseConfig  `json:"computerUse,omitempty"`
}

type TelemetryConfig struct {
	Enabled bool `json:"enabled"`
}

type DesktopConfig struct {
	ViewEnabled       bool `json:"viewEnabled"`
	ControlEnabled    bool `json:"controlEnabled"`
	ClipboardEnabled  bool `json:"clipboardEnabled"`
	MaxSessionMinutes int  `json:"maxSessionMinutes,omitempty"`
}

type FileTransferConfig struct {
	UploadEnabled   bool   `json:"uploadEnabled"`
	DownloadEnabled bool   `json:"downloadEnabled"`
	Scope           string `json:"scope,omitempty"`
}

type SSHConfig struct {
	Enabled           bool     `json:"enabled"`
	AllowedUsers      []string `json:"allowedUsers,omitempty"`
	AllowRoot         bool     `json:"allowRoot"`
	MaxSessionMinutes int      `json:"maxSessionMinutes,omitempty"`
}

type BrowserConfig struct {
	Enabled     bool   `json:"enabled"`
	HeadlessDir string `json:"headlessDir,omitempty"`
}

type ComputerUseConfig struct {
	Enabled     bool     `json:"enabled"`
	AllowedApps []string `json:"allowedApps,omitempty"`
}

// LoadOptions controls strictness for serve/check vs onboarding management commands.
type LoadOptions struct {
	RequireAllowedDevices bool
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

func (c Config) WriteEnabled() bool {
	return c.Workspace.Write.Enabled
}

func (c Config) ExecEnabled() bool {
	return c.Exec.Enabled
}

func (c Config) WantsExecProtocol() bool {
	return c.WriteEnabled() || c.ExecEnabled()
}

func (c *Config) ApplyDefaultsAndValidate(configPath string, opts LoadOptions) error {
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
	for label, p := range map[string]string{
		"workspace.root": c.Workspace.Root,
		"stateDir":       c.StateDir,
	} {
		if err := validateCleanLocalAbsolutePath(p, label); err != nil {
			return err
		}
	}
	wsRoot, err := filepath.EvalSymlinks(c.Workspace.Root)
	if err != nil || isFilesystemRoot(wsRoot) {
		return errors.New("workspace.root must resolve to an existing non-root directory")
	}
	if info, err := os.Stat(wsRoot); err != nil || !info.IsDir() {
		return errors.New("workspace.root must be a directory")
	}
	c.Workspace.Root = wsRoot

	stateDir, err := filepath.EvalSymlinks(c.StateDir)
	if err != nil || isFilesystemRoot(stateDir) {
		return errors.New("stateDir must resolve to an existing non-root directory")
	}
	if info, err := os.Stat(stateDir); err != nil || !info.IsDir() {
		return errors.New("stateDir must be a directory")
	}
	c.StateDir = stateDir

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

	if err := c.applyToolDefaultsAndValidate(); err != nil {
		return err
	}
	return c.validateFutureRemoteToggles()
}

func (a *AuthConfig) applyDefaultsAndValidate() error {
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
	for _, pattern := range c.Workspace.Write.DenyGlobs {
		if strings.TrimSpace(pattern) == "" || len(pattern) > 256 {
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

func (c Config) validateFutureRemoteToggles() error {
	if c.Remote.Desktop.ViewEnabled || c.Remote.Desktop.ControlEnabled || c.Remote.Desktop.ClipboardEnabled {
		return errors.New("remote.desktop is scheduled for Phase 2 and cannot be enabled yet")
	}
	if c.Remote.FileTransfer.UploadEnabled || c.Remote.FileTransfer.DownloadEnabled {
		return errors.New("remote.fileTransfer is scheduled for Phase 2 and cannot be enabled yet")
	}
	if c.Remote.SSH.Enabled || c.Remote.SSH.AllowRoot {
		return errors.New("remote.ssh is scheduled for Phase 2 (Linux) and cannot be enabled yet")
	}
	if c.Remote.Browser.Enabled {
		return errors.New("remote.browser is scheduled for Phase 3 and cannot be enabled yet")
	}
	if c.Remote.ComputerUse.Enabled {
		return errors.New("remote.computerUse is scheduled for Phase 4 and cannot be enabled yet")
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
