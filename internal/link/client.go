package link

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/identity"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

// TokenProvider supplies the active non-expired business JWT and subject.
type TokenProvider interface {
	CurrentToken() (accessToken, subject string, ok bool)
	Changes() <-chan struct{}
}

type ClientOptions struct {
	HTTPClient   *http.Client
	Logger       *slog.Logger
	Capabilities *capability.Registry
	Remote       *RemoteServices
}

type Client struct {
	cfg           config.Config
	root          *os.Root
	tokens        TokenProvider
	registrations *state.RegistrationStore
	receipts      receipt.Store
	runner        *execrunner.Runner
	capabilities  *capability.Registry
	remote        *RemoteServices
	httpClient    *http.Client
	logger        *slog.Logger

	statusMu sync.RWMutex
	status   ConnectionStatus
}

type ConnectionStatus struct {
	Connected       bool   `json:"connected"`
	DeviceID        string `json:"deviceId,omitempty"`
	Subject         string `json:"subject,omitempty"`
	NegotiatedProto string `json:"negotiatedProtocol,omitempty"`
	BindingID       string `json:"bindingId,omitempty"`
	LastError       string `json:"lastError,omitempty"`
}

func NewClient(cfg config.Config, root *os.Root, tokens TokenProvider, receipts receipt.Store, runner *execrunner.Runner, opts ClientOptions) *Client {
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		cfg:           cfg,
		root:          root,
		tokens:        tokens,
		registrations: state.NewRegistrationStore(cfg.StateDir),
		receipts:      receipts,
		runner:        runner,
		capabilities:  opts.Capabilities,
		remote:        opts.Remote,
		httpClient:    httpClient,
		logger:        logger,
	}
}

func (c *Client) Status() ConnectionStatus {
	c.statusMu.RLock()
	defer c.statusMu.RUnlock()
	return c.status
}

func (c *Client) setStatus(st ConnectionStatus) {
	c.statusMu.Lock()
	c.status = st
	c.statusMu.Unlock()
}

func (c *Client) desiredProtocol() string {
	if c.cfg.WantsRemoteProtocol() {
		return RemoteProtocol
	}
	if c.cfg.WantsExecProtocol() {
		return ExecProtocol
	}
	return ReadProtocol
}

func (c *Client) dial(ctx context.Context, token string) (*websocket.Conn, error) {
	clientCopy := *c.httpClient
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	endpoint := "wss" + strings.TrimPrefix(c.cfg.GatewayURL, "https") + "/link/v1"
	conn, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient: &clientCopy,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		return nil, errors.New("Link handshake failed")
	}
	conn.SetReadLimit(32 << 20)
	return conn, nil
}

func (c *Client) register(ctx context.Context, conn *websocket.Conn, subject string) (*session, error) {
	reg, err := c.registrations.LoadOrInit(c.cfg.GatewayURL, subject)
	if err != nil {
		return nil, err
	}
	reqID := reg.RequestID
	if reg.DeviceID != "" {
		reqID = rand.Text()
	}
	payload, err := json.Marshal(map[string]string{
		"deviceName": c.cfg.DeviceName,
		"deviceId":   reg.DeviceID,
	})
	if err != nil {
		return nil, err
	}
	desired := c.desiredProtocol()
	sess := newSession(c.cfg, subject, reg.DeviceID, rand.Text(), desired, c.root, c.receipts, c.runner, c.capabilities, c.remote)
	req := frame{Frame: "request", Type: opRegister, ID: reqID, Protocol: desired, Tools: sess.offeredTools(), Payload: payload}
	if err := wsjson.Write(ctx, conn, req); err != nil {
		return nil, errors.New("device registration send failed")
	}
	var ack frame
	var data struct {
		actor
		Protocol string          `json:"toolProtocol"`
		Tools    json.RawMessage `json:"tools"`
	}
	if wsjson.Read(ctx, conn, &ack) != nil ||
		ack.Frame != "response" ||
		ack.ID != reqID ||
		ack.Type != opRegister ||
		ack.Code != 0 ||
		json.Unmarshal(ack.Data, &data) != nil ||
		!jsonutil.ValidDeviceID(data.Device) ||
		data.Subject != subject ||
		(c.cfg.ExpectedSubject != "" && data.Subject != c.cfg.ExpectedSubject) ||
		(reg.DeviceID != "" && data.Device != reg.DeviceID) {
		return nil, errors.New("device registration rejected or identity mismatch")
	}
	if data.Protocol != desired {
		return nil, errors.New("gateway did not accept requested tool protocol")
	}
	if data.Tools != nil {
		var accepted []string
		if len(data.Tools) > 1024 || json.Unmarshal(data.Tools, &accepted) != nil || accepted == nil {
			return nil, errors.New("invalid gateway tool acknowledgement")
		}
		sess.acceptTools(accepted)
	}
	if reg.DeviceID == "" {
		reg.DeviceID = data.Device
		if err := c.registrations.Save(c.cfg.GatewayURL, subject, reg); err != nil {
			return nil, err
		}
	}
	sess.device = reg.DeviceID
	return sess, nil
}

// Connect maintains one authenticated Link session until disconnected, token changes, or ctx cancels.
func (c *Client) Connect(ctx context.Context) error {
	token, subject, ok := c.tokens.CurrentToken()
	if !ok {
		c.setStatus(ConnectionStatus{LastError: identity.ErrNoCredentials.Error()})
		return identity.ErrNoCredentials
	}
	startup, stopStartup := context.WithTimeout(ctx, 10*time.Second)
	conn, err := c.dial(startup, token)
	if err != nil {
		stopStartup()
		c.setStatus(ConnectionStatus{LastError: err.Error()})
		return err
	}
	defer conn.CloseNow()

	sess, err := c.register(startup, conn, subject)
	stopStartup()
	if err != nil {
		c.setStatus(ConnectionStatus{LastError: err.Error()})
		return err
	}

	c.setStatus(ConnectionStatus{
		Connected:       true,
		DeviceID:        sess.device,
		Subject:         sess.subject,
		NegotiatedProto: sess.negotiated,
		BindingID:       sess.binding,
	})
	c.logger.Info("registered Link device",
		"deviceId", sess.device,
		"desiredProtocol", c.desiredProtocol(),
		"negotiatedProtocol", sess.negotiated,
		"tools", sess.enabledTools(),
	)

	connCtx, cancelConn := context.WithCancel(ctx)
	defer func() {
		c.setStatus(ConnectionStatus{
			Connected: false,
			DeviceID:  sess.device,
			Subject:   sess.subject,
		})
	}()

	// Serialized frame writer prevents concurrent wsjson.Write races.
	var writeMu sync.Mutex
	writeFrame := func(resp frame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if connCtx.Err() != nil {
			return connCtx.Err()
		}
		wCtx, done := context.WithTimeout(connCtx, 10*time.Second)
		err := wsjson.Write(wCtx, conn, resp)
		done()
		if err != nil {
			cancelConn()
			return errors.New("Link response failed")
		}
		return nil
	}

	// Heartbeat + token rotation/revocation monitor.
	go func() {
		defer cancelConn()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		changes := c.tokens.Changes()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-changes:
				curToken, curSub, curOK := c.tokens.CurrentToken()
				if !curOK || curToken != token || curSub != subject {
					return
				}
			case <-ticker.C:
				curToken, curSub, curOK := c.tokens.CurrentToken()
				if !curOK || curToken != token || curSub != subject {
					return
				}
				pingCtx, done := context.WithTimeout(connCtx, 5*time.Second)
				pingErr := conn.Ping(pingCtx)
				done()
				if pingErr != nil {
					return
				}
			}
		}
	}()

	sem := make(chan struct{}, maxInFlightRequests)
	var inFlightBytes atomic.Int64
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancelConn()

	for {
		var req frame
		if err := wsjson.Read(connCtx, conn, &req); err != nil {
			return errors.New("Link disconnected")
		}
		if req.Frame != "request" {
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			if err := writeFrame(req.fail(429, "link_busy")); err != nil {
				return err
			}
			continue
		}
		size := int64(len(req.Payload))
		if inFlightBytes.Add(size) > 32<<20 {
			inFlightBytes.Add(-size)
			<-sem
			if err := writeFrame(req.fail(429, "link_busy")); err != nil {
				return err
			}
			continue
		}
		wg.Add(1)
		go func(inbound frame) {
			defer inFlightBytes.Add(-size)
			defer wg.Done()
			defer func() { <-sem }()
			// Remote sessions end with the authenticated connection. Workspace
			// side effects finish committing their receipts across a disconnect.
			execCtx := connCtx
			if inbound.Type == opInvoke {
				// Ordinary calls are small. Keep searches tied to this
				// connection so an interrupted scan cannot delay reconnect.
				var header struct{ Tool string }
				if len(inbound.Payload) > maxInvokePayloadBytes || (json.Unmarshal(inbound.Payload, &header) == nil &&
					(header.Tool == "file_write" || header.Tool == "file_edit" || header.Tool == "bash")) {
					execCtx = ctx
				}
			}
			resp := sess.handle(execCtx, inbound)
			if connCtx.Err() == nil {
				_ = writeFrame(resp)
			}
		}(req)
	}
}

// Run loops forever with exponential backoff until ctx is cancelled.
func (c *Client) Run(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := c.Connect(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		c.logger.Warn("Link connection closed", "reason", err.Error(), "reconnectIn", delay.String())
		select {
		case <-ctx.Done():
			return
		case <-c.tokens.Changes():
			delay = time.Second
		case <-time.After(delay):
			delay = min(2*delay, 30*time.Second)
		}
	}
}

// FetchDevices opens a short-lived authenticated Link registration to query the
// account's paired device directory for `agent-exec-proxy devices list`.
func FetchDevices(ctx context.Context, cfg config.Config, tokens TokenProvider, httpClient *http.Client) ([]DeviceEntry, string, error) {
	token, subject, ok := tokens.CurrentToken()
	if !ok {
		return nil, "", identity.ErrNoCredentials
	}
	c := NewClient(cfg, nil, tokens, nil, nil, ClientOptions{HTTPClient: httpClient})
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	conn, err := c.dial(opCtx, token)
	if err != nil {
		return nil, "", err
	}
	defer conn.CloseNow()

	sess, err := c.register(opCtx, conn, subject)
	if err != nil {
		return nil, "", err
	}

	reqID := rand.Text()
	if err := wsjson.Write(opCtx, conn, frame{Frame: "request", Type: opDevices, ID: reqID}); err != nil {
		return nil, "", fmt.Errorf("request device list: %w", err)
	}
	for {
		var msg frame
		if err := wsjson.Read(opCtx, conn, &msg); err != nil {
			return nil, "", errors.New("gateway closed before returning device list")
		}
		if msg.ID != reqID {
			continue
		}
		if msg.Frame == "error" || msg.Code != 0 {
			return nil, "", fmt.Errorf("gateway rejected device list (%s)", msg.Type)
		}
		var rows []DeviceEntry
		if err := json.Unmarshal(msg.Data, &rows); err != nil {
			return nil, "", errors.New("invalid device list response")
		}
		return rows, sess.device, nil
	}
}
