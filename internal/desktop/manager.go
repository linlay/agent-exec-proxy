// Package desktop manages authorized remote desktop viewing and interactive control
// sessions over same-origin outbound WSS ticket streams with loopback RFB bridging
// and protocol-level view-only input filtering.
package desktop

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/streamrelay"
)

type Actor struct {
	Subject  string
	DeviceID string
}

type PlatformProbe struct {
	OS                   string `json:"os"`
	DisplaySession       string `json:"displaySession"`
	InteractiveAvailable bool   `json:"interactiveAvailable"`
	SessionZero          bool   `json:"sessionZero,omitempty"`
	NativeCaptureBackend string `json:"nativeCaptureBackend"`
	RFBConfigured        bool   `json:"rfbConfigured"`
	RFBReachable         bool   `json:"rfbReachable"`
	PermissionHint       string `json:"permissionHint,omitempty"`
}

type DescribeResult struct {
	ViewEnabled       bool          `json:"viewEnabled"`
	ControlEnabled    bool          `json:"controlEnabled"`
	ClipboardEnabled  bool          `json:"clipboardEnabled"`
	MaxSessionMinutes int           `json:"maxSessionMinutes"`
	ActiveControl     bool          `json:"activeControl"`
	Platform          PlatformProbe `json:"platform"`
}

type OpenRequest struct {
	TicketURL       string `json:"ticketUrl"`
	Mode            string `json:"mode"` // "view_only" | "control"
	Clipboard       bool   `json:"clipboard,omitempty"`
	DurationMinutes int    `json:"durationMinutes,omitempty"`
}

type OpenResult struct {
	SessionID     string `json:"sessionId"`
	Mode          string `json:"mode"`
	Clipboard     bool   `json:"clipboard"`
	Backend       string `json:"backend"`
	ExpiresAtUnix int64  `json:"expiresAtUnix"`
}

type Manager struct {
	gatewayURL     string
	cfg            config.DesktopConfig
	consent        *consent.Controller
	httpClient     *http.Client
	onHumanPreempt func(reason string)

	mu            sync.Mutex
	activeControl string
}

func NewManager(gatewayURL string, cfg config.DesktopConfig, ctrl *consent.Controller, httpClient *http.Client, onHumanPreempt func(reason string)) *Manager {
	if cfg.MaxSessionMinutes <= 0 {
		cfg.MaxSessionMinutes = config.DefaultDesktopSessionMins
	}
	return &Manager{
		gatewayURL:     gatewayURL,
		cfg:            cfg,
		consent:        ctrl,
		httpClient:     httpClient,
		onHumanPreempt: onHumanPreempt,
	}
}

func (m *Manager) Enabled() bool {
	return m.cfg.ViewEnabled || m.cfg.ControlEnabled
}

func (m *Manager) Describe() DescribeResult {
	m.mu.Lock()
	active := m.activeControl != ""
	m.mu.Unlock()
	p := probePlatform(m.cfg.RFBAddress)
	return DescribeResult{
		ViewEnabled:       m.cfg.ViewEnabled,
		ControlEnabled:    m.cfg.ControlEnabled,
		ClipboardEnabled:  m.cfg.ClipboardEnabled,
		MaxSessionMinutes: m.cfg.MaxSessionMinutes,
		ActiveControl:     active,
		Platform:          p,
	}
}

func (m *Manager) Open(ctx context.Context, actor Actor, req OpenRequest) (OpenResult, error) {
	mode := req.Mode
	if mode == "" {
		mode = "view_only"
	}
	switch mode {
	case "view_only":
		if !m.cfg.ViewEnabled {
			return OpenResult{}, errors.New("desktop_view_disabled")
		}
	case "control":
		if !m.cfg.ControlEnabled {
			return OpenResult{}, errors.New("desktop_control_disabled")
		}
	default:
		return OpenResult{}, errors.New("invalid_desktop_mode")
	}
	if req.Clipboard && (!m.cfg.ClipboardEnabled || mode != "control") {
		return OpenResult{}, errors.New("desktop_clipboard_disabled")
	}
	if m.cfg.RFBAddress == "" {
		return OpenResult{}, errors.New("desktop_backend_unconfigured")
	}
	if !isLoopbackHostPort(m.cfg.RFBAddress) {
		return OpenResult{}, errors.New("desktop_rfb_must_be_loopback")
	}

	mins := m.cfg.MaxSessionMinutes
	if req.DurationMinutes > 0 && req.DurationMinutes < mins {
		mins = req.DurationMinutes
	}
	dur := time.Duration(mins) * time.Minute

	authReq := consent.AuthRequest{
		Kind:     consent.KindDesktop,
		Subject:  actor.Subject,
		DeviceID: actor.DeviceID,
		Mode:     mode,
		Target:   "desktop",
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

	if mode == "control" {
		m.mu.Lock()
		if m.activeControl != "" {
			m.mu.Unlock()
			return OpenResult{}, errors.New("desktop_control_busy")
		}
		m.activeControl = "pending"
		m.mu.Unlock()
		// Human interactive desktop control preempts any active Computer Use agent lease.
		if m.onHumanPreempt != nil {
			m.onHumanPreempt("human_remote_desktop_control")
		}
	}
	releaseControlLock := func() {
		if mode == "control" {
			m.mu.Lock()
			m.activeControl = ""
			m.mu.Unlock()
		}
	}

	localConn, err := net.DialTimeout("tcp", m.cfg.RFBAddress, 5*time.Second)
	if err != nil {
		releaseControlLock()
		return OpenResult{}, errors.New("desktop_rfb_unavailable")
	}
	wsConn, err := streamrelay.DialWSS(ctx, m.gatewayURL, req.TicketURL, m.httpClient)
	if err != nil {
		_ = localConn.Close()
		releaseControlLock()
		return OpenResult{}, err
	}

	var sessCtx context.Context
	var snap consent.SessionSnapshot
	finish := func(string) {}
	if m.consent != nil {
		sessCtx, snap, finish = m.consent.StartSession(ctx, authReq, grantID, func() {
			_ = localConn.Close()
			_ = wsConn.CloseNow()
		})
	} else {
		var cancel context.CancelFunc
		sessCtx, cancel = context.WithTimeout(ctx, dur)
		snap = consent.SessionSnapshot{ID: "desktop-local", ExpiresAtUnix: time.Now().Add(dur).Unix()}
		finish = func(string) { cancel() }
	}

	if mode == "control" {
		m.mu.Lock()
		m.activeControl = snap.ID
		m.mu.Unlock()
	}

	allowInput := mode == "control"
	go func() {
		defer releaseControlLock()
		defer finish("desktop_stream_closed")
		defer localConn.Close()
		defer wsConn.CloseNow()
		_ = bridgeRFB(sessCtx, wsConn, localConn, allowInput, req.Clipboard)
	}()

	return OpenResult{
		SessionID:     snap.ID,
		Mode:          mode,
		Clipboard:     req.Clipboard,
		Backend:       "rfb-loopback",
		ExpiresAtUnix: snap.ExpiresAtUnix,
	}, nil
}

func (m *Manager) Close(sessionID string) bool {
	if m.consent == nil {
		return false
	}
	return m.consent.Kick(sessionID, "remote_close")
}

func isLoopbackHostPort(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func probeRFBReachable(addr string) bool {
	if addr == "" || !isLoopbackHostPort(addr) {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
