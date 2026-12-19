// Package remotessh provides Linux-only authorized SSH loopback tunneling and
// restricted non-root PTY sessions over same-origin outbound WSS ticket streams.
package remotessh

import (
	"context"
	"errors"
	"net"
	"net/http"
	"runtime"
	"slices"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

type Actor struct {
	Subject  string
	DeviceID string
}

type DescribeResult struct {
	Supported         bool     `json:"supported"`
	Enabled           bool     `json:"enabled"`
	OS                string   `json:"os"`
	Mode              string   `json:"mode,omitempty"`
	AllowedUsers      []string `json:"allowedUsers,omitempty"`
	AllowRoot         bool     `json:"allowRoot"`
	MaxSessionMinutes int      `json:"maxSessionMinutes"`
	MaxConcurrency    int      `json:"maxConcurrency"`
	SSHDReachable     bool     `json:"sshdReachable,omitempty"`
}

type OpenRequest struct {
	TicketURL       string `json:"ticketUrl"`
	Mode            string `json:"mode"` // "sshd" | "pty"
	User            string `json:"user"`
	Cols            uint16 `json:"cols,omitempty"`
	Rows            uint16 `json:"rows,omitempty"`
	DurationMinutes int    `json:"durationMinutes,omitempty"`
}

type OpenResult struct {
	SessionID     string `json:"sessionId"`
	Mode          string `json:"mode"`
	User          string `json:"user"`
	ExpiresAtUnix int64  `json:"expiresAtUnix"`
}

type Manager struct {
	gatewayURL string
	cfg        config.SSHConfig
	consent    *consent.Controller
	httpClient *http.Client
	sem        chan struct{}
}

func NewManager(gatewayURL string, cfg config.SSHConfig, ctrl *consent.Controller, httpClient *http.Client) *Manager {
	if cfg.MaxSessionMinutes <= 0 {
		cfg.MaxSessionMinutes = config.DefaultSSHSessionMins
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = config.DefaultSSHConcurrency
	}
	if cfg.Mode == "" {
		cfg.Mode = config.SSHModeBoth
	}
	if cfg.SSHDAddress == "" {
		cfg.SSHDAddress = "127.0.0.1:22"
	}
	return &Manager{
		gatewayURL: gatewayURL,
		cfg:        cfg,
		consent:    ctrl,
		httpClient: httpClient,
		sem:        make(chan struct{}, cfg.MaxConcurrency),
	}
}

func (m *Manager) Enabled() bool {
	return platformSupported() && m.cfg.Enabled
}

func (m *Manager) Describe() DescribeResult {
	res := DescribeResult{
		Supported:         platformSupported(),
		Enabled:           m.Enabled(),
		OS:                runtime.GOOS,
		Mode:              m.cfg.Mode,
		AllowedUsers:      append([]string(nil), m.cfg.AllowedUsers...),
		AllowRoot:         false,
		MaxSessionMinutes: m.cfg.MaxSessionMinutes,
		MaxConcurrency:    m.cfg.MaxConcurrency,
	}
	if platformSupported() && m.cfg.Enabled {
		res.SSHDReachable = probeLoopbackTCP(m.cfg.SSHDAddress)
	}
	return res
}

func (m *Manager) Open(ctx context.Context, actor Actor, req OpenRequest) (OpenResult, error) {
	if !platformSupported() {
		return OpenResult{}, errors.New("ssh_unsupported_platform")
	}
	if !m.cfg.Enabled {
		return OpenResult{}, errors.New("ssh_disabled")
	}
	if req.User == "" || req.User == "root" || !slices.Contains(m.cfg.AllowedUsers, req.User) {
		return OpenResult{}, errors.New("ssh_user_forbidden")
	}
	mode := req.Mode
	if mode == "" {
		mode = config.SSHModeSSHD
	}
	if mode != config.SSHModeSSHD && mode != config.SSHModePTY {
		return OpenResult{}, errors.New("invalid_ssh_mode")
	}
	if m.cfg.Mode != config.SSHModeBoth && m.cfg.Mode != mode {
		return OpenResult{}, errors.New("ssh_mode_disabled")
	}

	mins := m.cfg.MaxSessionMinutes
	if req.DurationMinutes > 0 && req.DurationMinutes < mins {
		mins = req.DurationMinutes
	}
	dur := time.Duration(mins) * time.Minute

	authReq := consent.AuthRequest{
		Kind:     consent.KindSSH,
		Subject:  actor.Subject,
		DeviceID: actor.DeviceID,
		Mode:     mode,
		User:     req.User,
		Target:   req.User + "@" + mode,
		Duration: dur,
	}
	var grantID string
	if m.consent != nil {
		var err error
		grantID, err = m.consent.Authorize(ctx, authReq)
		if err != nil {
			return OpenResult{}, err
		}
	}

	select {
	case m.sem <- struct{}{}:
	default:
		return OpenResult{}, errors.New("ssh_concurrency_limit")
	}

	res, err := m.openPlatformSession(ctx, authReq, grantID, req)
	if err != nil {
		<-m.sem
		return OpenResult{}, err
	}
	return res, nil
}

func (m *Manager) Close(sessionID string) bool {
	if m.consent == nil {
		return false
	}
	return m.consent.Kick(sessionID, "remote_ssh_close")
}

func probeLoopbackTCP(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
