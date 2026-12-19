package remotebrowser

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/streamrelay"
)

type sessionRecord struct {
	ownerSubject  string
	ownerDevice   string
	session       Session
	activeLeaseID string
	activeRunID   string
	connection    Connection
	consentEnd    func(string)
	inFlight      sync.WaitGroup
}

// Host enforces per-Chat session isolation, single-Run lease exclusivity,
// consent/grants, relative timeouts, cancellation draining, and ticket screenshot upload.
type Host struct {
	gatewayURL string
	cfg        config.BrowserConfig
	consent    *consent.Controller
	httpClient *http.Client
	worker     WorkerBackend

	mu       sync.Mutex
	sessions map[string]*sessionRecord
}

func NewHost(gatewayURL string, cfg config.BrowserConfig, ctrl *consent.Controller, httpClient *http.Client, worker WorkerBackend) *Host {
	if worker == nil && cfg.HeadlessDir != "" {
		worker = NewProcessWorker(cfg.HeadlessDir)
	}
	if cfg.MaxSessionMinutes <= 0 {
		cfg.MaxSessionMinutes = config.DefaultDesktopSessionMins
	}
	return &Host{
		gatewayURL: gatewayURL,
		cfg:        cfg,
		consent:    ctrl,
		httpClient: httpClient,
		worker:     worker,
		sessions:   map[string]*sessionRecord{},
	}
}

func (h *Host) Enabled() bool { return h.cfg.Enabled }

func (h *Host) Describe() DescribeResult {
	res := DescribeResult{
		Enabled:         h.cfg.Enabled,
		ProtocolVersion: ProtocolVersion,
		Operations:      []string{"open", "list", "state", "observe", "screenshot", "act", "control", "awcp"},
	}
	if h.cfg.HeadlessDir != "" {
		if _, err := VerifyHeadlessBundle(h.cfg.HeadlessDir); err == nil {
			res.HeadlessReady = true
			res.Backends = append(res.Backends, BackendHeadless)
		} else {
			res.HeadlessDetail = err.Error()
		}
	}
	if h.cfg.ChromeBridge {
		res.ChromeReady = true
		res.Backends = append(res.Backends, BackendChrome)
	}
	return res
}

func (h *Host) Open(ctx context.Context, actor Actor, req OpenRequest) (OpenResult, error) {
	if !h.cfg.Enabled {
		return OpenResult{}, errors.New("browser_disabled")
	}
	if h.worker == nil {
		return OpenResult{}, errors.New("browser_worker_unavailable")
	}
	if req.Session.ID == "" || req.RunID == "" || req.LeaseID == "" || req.Session.Subject != actor.Subject {
		return OpenResult{}, errors.New("invalid_browser_open")
	}

	var grantID string
	authReq := consent.AuthRequest{
		Kind:     consent.KindBrowser,
		Subject:  actor.Subject,
		DeviceID: actor.DeviceID,
		Mode:     string(req.Session.Backend),
		Target:   req.Session.ChatID,
		Duration: time.Duration(h.cfg.MaxSessionMinutes) * time.Minute,
	}
	if h.consent != nil {
		var err error
		grantID, err = h.consent.Authorize(ctx, authReq)
		if err != nil {
			return OpenResult{}, err
		}
	}

	h.mu.Lock()
	existing, exists := h.sessions[req.Session.ID]
	if exists {
		if existing.ownerSubject != actor.Subject || existing.ownerDevice != actor.DeviceID {
			h.mu.Unlock()
			return OpenResult{}, errors.New("browser_session_forbidden")
		}
		if existing.activeLeaseID != "" && existing.activeLeaseID != req.LeaseID {
			h.mu.Unlock()
			return OpenResult{}, errors.New("lease_occupied")
		}
		existing.activeLeaseID = req.LeaseID
		existing.activeRunID = req.RunID
		lease := Lease{ID: req.LeaseID, Session: existing.session, RunID: req.RunID, Connection: existing.connection}
		h.mu.Unlock()
		return OpenResult{Lease: lease}, nil
	}
	h.mu.Unlock()

	conn, err := h.worker.OpenSession(ctx, req)
	if err != nil {
		return OpenResult{}, err
	}
	if conn.Protocol != ProtocolVersion {
		_ = h.worker.CloseSession(ctx, req.Session.ID)
		return OpenResult{}, errors.New("browser_protocol_mismatch")
	}

	finish := func(string) {}
	if h.consent != nil {
		_, _, finish = h.consent.StartSession(ctx, authReq, grantID, func() {
			_, _ = h.CloseSession(context.Background(), actor, CloseSessionRequest{SessionID: req.Session.ID})
		})
	}

	rec := &sessionRecord{
		ownerSubject:  actor.Subject,
		ownerDevice:   actor.DeviceID,
		session:       req.Session,
		activeLeaseID: req.LeaseID,
		activeRunID:   req.RunID,
		connection:    conn,
		consentEnd:    finish,
	}
	h.mu.Lock()
	h.sessions[req.Session.ID] = rec
	h.mu.Unlock()

	return OpenResult{
		Lease: Lease{ID: req.LeaseID, Session: req.Session, RunID: req.RunID, Connection: conn},
	}, nil
}

func (h *Host) Execute(ctx context.Context, actor Actor, req Request) (Result, error) {
	if !h.cfg.Enabled || h.worker == nil {
		return Result{}, errors.New("browser_disabled")
	}
	h.mu.Lock()
	rec, ok := h.sessions[req.Lease.Session.ID]
	if !ok {
		h.mu.Unlock()
		return Result{}, errors.New("browser_session_not_found")
	}
	if rec.ownerSubject != actor.Subject || rec.ownerDevice != actor.DeviceID {
		h.mu.Unlock()
		return Result{}, errors.New("browser_session_forbidden")
	}
	if rec.activeLeaseID == "" || rec.activeLeaseID != req.Lease.ID || rec.activeRunID != req.Lease.RunID {
		h.mu.Unlock()
		return Result{}, errors.New("browser_lease_mismatch")
	}
	rec.inFlight.Add(1)
	h.mu.Unlock()
	defer rec.inFlight.Done()

	execCtx := ctx
	var cancel context.CancelFunc
	if req.TimeoutMS > 0 {
		ms := min(req.TimeoutMS, int64(config.MaxExecTimeoutSeconds)*1000)
		execCtx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
	}

	res, err := h.worker.Execute(execCtx, req)
	if err != nil {
		return Result{
			RequestID: req.ID,
			LeaseID:   req.Lease.ID,
			Action:    Action{Outcome: OutcomeUnknown, Error: &Failure{Code: "browser_exec_failed", Message: err.Error()}},
		}, nil
	}
	if len(res.RawPNG) > 0 {
		w, ht, sha, pngErr := ValidatePNG(res.RawPNG)
		if pngErr != nil {
			res.ScreenshotError = &Failure{Code: pngErr.Error(), Message: "screenshot rejected by size or pixel limit"}
		} else if req.ScreenshotTicketURL != "" {
			if pushErr := streamrelay.PostHTTP(ctx, h.gatewayURL, req.ScreenshotTicketURL, "image/png", int64(len(res.RawPNG)), bytes.NewReader(res.RawPNG), h.httpClient); pushErr != nil {
				res.ScreenshotError = &Failure{Code: "screenshot_upload_failed", Message: pushErr.Error()}
			} else {
				res.Screenshot = &ScreenshotReceipt{Width: w, Height: ht, SizeBytes: int64(len(res.RawPNG)), SHA256: sha}
			}
		} else {
			res.Screenshot = &ScreenshotReceipt{Width: w, Height: ht, SizeBytes: int64(len(res.RawPNG)), SHA256: sha}
		}
		res.RawPNG = nil
	}
	return res, nil
}

func (h *Host) Cancel(ctx context.Context, actor Actor, req CancelRequest) (CancelResult, error) {
	rec, err := h.lookupOwned(actor, req.SessionID)
	if err != nil {
		return CancelResult{}, err
	}
	if req.LeaseID != "" && rec.activeLeaseID != req.LeaseID {
		return CancelResult{}, errors.New("browser_lease_mismatch")
	}
	ok, err := h.worker.Cancel(ctx, req)
	return CancelResult{Cancelled: ok}, err
}

func (h *Host) EndLease(ctx context.Context, actor Actor, req EndLeaseRequest) (EndLeaseResult, error) {
	h.mu.Lock()
	rec, ok := h.sessions[req.SessionID]
	if !ok {
		h.mu.Unlock()
		return EndLeaseResult{}, errors.New("browser_session_not_found")
	}
	if rec.ownerSubject != actor.Subject || rec.ownerDevice != actor.DeviceID {
		h.mu.Unlock()
		return EndLeaseResult{}, errors.New("browser_session_forbidden")
	}
	if rec.activeLeaseID != req.ExpectedLeaseID {
		h.mu.Unlock()
		return EndLeaseResult{Drained: false}, errors.New("browser_lease_mismatch")
	}
	h.mu.Unlock()

	drained, err := h.worker.EndLease(ctx, req)
	if err != nil || !drained {
		// Do not release occupancy until worker confirms real drain.
		return EndLeaseResult{Drained: false}, err
	}
	rec.inFlight.Wait()

	h.mu.Lock()
	if rec.activeLeaseID == req.ExpectedLeaseID {
		rec.activeLeaseID = ""
		rec.activeRunID = ""
	}
	h.mu.Unlock()
	return EndLeaseResult{Drained: true}, nil
}

func (h *Host) CloseSession(ctx context.Context, actor Actor, req CloseSessionRequest) (CloseSessionResult, error) {
	h.mu.Lock()
	rec, ok := h.sessions[req.SessionID]
	if !ok {
		h.mu.Unlock()
		return CloseSessionResult{Closed: true}, nil
	}
	if rec.ownerSubject != actor.Subject || rec.ownerDevice != actor.DeviceID {
		h.mu.Unlock()
		return CloseSessionResult{}, errors.New("browser_session_forbidden")
	}
	delete(h.sessions, req.SessionID)
	h.mu.Unlock()

	err := h.worker.CloseSession(ctx, req.SessionID)
	if rec.consentEnd != nil {
		rec.consentEnd("browser_session_closed")
	}
	if err != nil {
		return CloseSessionResult{Closed: false}, err
	}
	return CloseSessionResult{Closed: true}, nil
}

func (h *Host) lookupOwned(actor Actor, sessionID string) (*sessionRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec, ok := h.sessions[sessionID]
	if !ok {
		return nil, errors.New("browser_session_not_found")
	}
	if rec.ownerSubject != actor.Subject || rec.ownerDevice != actor.DeviceID {
		return nil, errors.New("browser_session_forbidden")
	}
	return rec, nil
}
