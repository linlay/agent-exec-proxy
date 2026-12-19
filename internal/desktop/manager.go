// Package desktop manages authorized remote desktop viewing and interactive control
// sessions over same-origin outbound WSS ticket streams with loopback RFB bridging
// and protocol-level view-only input filtering.
package desktop

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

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
	gatewayURL      string
	cfg             config.DesktopConfig
	consent         *consent.Controller
	httpClient      *http.Client
	onHumanPreempt  func(reason string)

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
	allowClipboard := req.Clipboard && m.cfg.ClipboardEnabled
	if req.Clipboard && !m.cfg.ClipboardEnabled {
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
		_ = bridgeRFB(sessCtx, wsConn, localConn, allowInput, allowClipboard)
	}()

	return OpenResult{
		SessionID:     snap.ID,
		Mode:          mode,
		Clipboard:     allowClipboard,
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

// bridgeRFB proxies a VNC/RFB stream, enforcing view-only and clipboard filtering
// on client->server RFB frames when interactive input or clipboard is disabled.
func bridgeRFB(ctx context.Context, wsConn *websocket.Conn, rfbConn net.Conn, allowInput, allowClipboard bool) error {
	if allowInput && allowClipboard {
		return streamrelay.BridgeConn(ctx, wsConn, rfbConn)
	}
	bCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	netWS := websocket.NetConn(bCtx, wsConn, websocket.MessageBinary)
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			cancel()
			_ = netWS.Close()
			_ = rfbConn.Close()
		})
	}
	defer closeBoth()

	go func() {
		<-bCtx.Done()
		closeBoth()
	}()

	errCh := make(chan error, 2)
	// Server -> Client: raw display framebuffer updates pass through unmodified.
	go func() {
		_, err := io.Copy(netWS, rfbConn)
		closeBoth()
		errCh <- err
	}()
	// Client -> Server: enforce RFB protocol filtering for input and clipboard messages.
	go func() {
		err := copyFilteredRFBClientToServer(rfbConn, netWS, allowInput, allowClipboard)
		closeBoth()
		errCh <- err
	}()

	err1 := <-errCh
	err2 := <-errCh
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// copyFilteredRFBClientToServer negotiates standard RFB 3.x client handshake
// (SecurityType 1=None or 2=VNC Auth) and then filters Client-to-Server messages,
// dropping KeyEvent(4), PointerEvent(5), and ClientCutText(6) according to policy.
func copyFilteredRFBClientToServer(dst io.Writer, src io.Reader, allowInput, allowClipboard bool) error {
	// 1. Client ProtocolVersion: 12 bytes ("RFB 003.008\n").
	var ver [12]byte
	if _, err := io.ReadFull(src, ver[:]); err != nil {
		return err
	}
	if _, err := dst.Write(ver[:]); err != nil {
		return err
	}
	// 2. Client SecurityType selection (RFB 3.7/3.8): 1 byte.
	var secType [1]byte
	if _, err := io.ReadFull(src, secType[:]); err != nil {
		return err
	}
	switch secType[0] {
	case 1: // None
		if _, err := dst.Write(secType[:]); err != nil {
			return err
		}
	case 2: // VNC Authentication (16-byte DES response)
		if _, err := dst.Write(secType[:]); err != nil {
			return err
		}
		var challengeResp [16]byte
		if _, err := io.ReadFull(src, challengeResp[:]); err != nil {
			return err
		}
		if _, err := dst.Write(challengeResp[:]); err != nil {
			return err
		}
	default:
		// Refuse opaque/encrypted RFB auth types when view-only filtering is required
		// so uninspectable input frames cannot bypass policy.
		return errors.New("unsupported RFB security type for filtered view-only bridge")
	}
	// 3. ClientInit: 1 byte (shared-flag).
	var clientInit [1]byte
	if _, err := io.ReadFull(src, clientInit[:]); err != nil {
		return err
	}
	if _, err := dst.Write(clientInit[:]); err != nil {
		return err
	}

	// 4. Filtered RFB Client-to-Server message loop.
	var msgType [1]byte
	for {
		if _, err := io.ReadFull(src, msgType[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch msgType[0] {
		case 0: // SetPixelFormat (1 + 19 bytes)
			var rest [19]byte
			if _, err := io.ReadFull(src, rest[:]); err != nil {
				return err
			}
			if err := writeAll(dst, msgType[:], rest[:]); err != nil {
				return err
			}
		case 2: // SetEncodings (1 + 1 pad + 2 count + 4*count)
			var hdr [3]byte
			if _, err := io.ReadFull(src, hdr[:]); err != nil {
				return err
			}
			count := int(binary.BigEndian.Uint16(hdr[1:3]))
			if count > 1024 {
				return errors.New("excessive RFB encodings")
			}
			encs := make([]byte, count*4)
			if _, err := io.ReadFull(src, encs); err != nil {
				return err
			}
			if err := writeAll(dst, msgType[:], hdr[:], encs); err != nil {
				return err
			}
		case 3: // FramebufferUpdateRequest (1 + 9 bytes)
			var rest [9]byte
			if _, err := io.ReadFull(src, rest[:]); err != nil {
				return err
			}
			if err := writeAll(dst, msgType[:], rest[:]); err != nil {
				return err
			}
		case 4: // KeyEvent (1 + 7 bytes)
			var rest [7]byte
			if _, err := io.ReadFull(src, rest[:]); err != nil {
				return err
			}
			if allowInput {
				if err := writeAll(dst, msgType[:], rest[:]); err != nil {
					return err
				}
			}
		case 5: // PointerEvent (1 + 5 bytes)
			var rest [5]byte
			if _, err := io.ReadFull(src, rest[:]); err != nil {
				return err
			}
			if allowInput {
				if err := writeAll(dst, msgType[:], rest[:]); err != nil {
					return err
				}
			}
		case 6: // ClientCutText (1 + 3 pad + 4 length + text)
			var hdr [7]byte
			if _, err := io.ReadFull(src, hdr[:]); err != nil {
				return err
			}
			textLen := int(binary.BigEndian.Uint32(hdr[3:7]))
			if textLen > 4<<20 {
				return errors.New("RFB clipboard payload too large")
			}
			text := make([]byte, textLen)
			if _, err := io.ReadFull(src, text); err != nil {
				return err
			}
			if allowClipboard {
				if err := writeAll(dst, msgType[:], hdr[:], text); err != nil {
					return err
				}
			}
		default:
			// Drop/close unknown client extension messages when filtering is enforced.
			return errors.New("unsupported RFB client message in filtered mode")
		}
	}
}

func writeAll(dst io.Writer, chunks ...[]byte) error {
	for _, c := range chunks {
		if len(c) == 0 {
			continue
		}
		if _, err := dst.Write(c); err != nil {
			return err
		}
	}
	return nil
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
