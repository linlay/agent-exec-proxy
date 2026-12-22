package remotecomputer

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/remotebrowser"
	"github.com/linlay/agent-exec-proxy/internal/streamrelay"
)

type activeLease struct {
	id            string
	ownerSubject  string
	ownerDevice   string
	runID         string
	chatID        string
	ctx           context.Context
	cancel        context.CancelFunc
	consentEnd    func(string)
	interrupted   atomic.Bool
	interruptNote atomic.Value
}

type Host struct {
	gatewayURL string
	cfg        config.ComputerUseConfig
	consent    *consent.Controller
	httpClient *http.Client
	driver     Driver

	mu    sync.Mutex
	lease *activeLease
}

func NewHost(gatewayURL string, cfg config.ComputerUseConfig, ctrl *consent.Controller, httpClient *http.Client, driver Driver) *Host {
	if driver == nil {
		driver = StubDriver{}
	}
	if cfg.MaxSessionMinutes <= 0 {
		cfg.MaxSessionMinutes = config.DefaultComputerSessionMins
	}
	return &Host{
		gatewayURL: gatewayURL,
		cfg:        cfg,
		consent:    ctrl,
		httpClient: httpClient,
		driver:     driver,
	}
}

func (h *Host) Enabled() bool { return h.cfg.Enabled }

func (h *Host) Describe() DescribeResult {
	h.mu.Lock()
	active := h.lease != nil
	h.mu.Unlock()
	return DescribeResult{
		Enabled:           h.cfg.Enabled,
		MaxSessionMinutes: h.cfg.MaxSessionMinutes,
		Tools:             []string{"computer_list_apps", "computer_get_app_state", "computer_act"},
		AllowedApps:       append([]string(nil), h.cfg.AllowedApps...),
		ActiveLease:       active,
		Driver:            h.driver.Probe(),
	}
}

// HumanInterrupt implements the Human-Wins invariant: local input, remote human desktop
// control, or a kill-switch immediately preempts any active Computer Use lease and batch.
func (h *Host) HumanInterrupt(reason string) bool {
	return h.interrupt(nil, reason)
}

func (h *Host) interrupt(expected *activeLease, reason string) bool {
	h.mu.Lock()
	if expected != nil && h.lease != expected {
		h.mu.Unlock()
		return false
	}
	l := h.lease
	h.lease = nil
	h.mu.Unlock()
	if l == nil {
		return false
	}
	if reason == "" {
		reason = "interrupted_by_user"
	}
	l.interruptNote.Store(reason)
	l.interrupted.Store(true)
	l.cancel()
	if l.consentEnd != nil {
		l.consentEnd(reason)
	}
	return true
}

func (h *Host) Acquire(ctx context.Context, actor Actor, req AcquireRequest) (AcquireResult, error) {
	if !h.cfg.Enabled {
		return AcquireResult{}, errors.New("computer_use_disabled")
	}
	if req.CallerKind != CallerKindUserMainRun {
		return AcquireResult{}, errors.New("main_run_only")
	}
	if !jsonutil.ValidText(req.RunID, 256) || !jsonutil.ValidText(req.ChatID, 256) {
		return AcquireResult{}, errors.New("invalid_request")
	}
	if req.App != "" && isAppBlocked(req.App, h.cfg.AllowedApps, h.cfg.BlockedApps) {
		return AcquireResult{}, errors.New("app_forbidden")
	}
	if !h.driver.Probe().DriverAttached {
		return AcquireResult{}, errDriverUnattached
	}

	dur := time.Duration(h.cfg.MaxSessionMinutes) * time.Minute
	authReq := consent.AuthRequest{
		Kind:     consent.KindComputer,
		Subject:  actor.Subject,
		DeviceID: actor.DeviceID,
		Mode:     "computer_use",
		App:      req.App,
		Target:   req.ChatID,
		Duration: dur,
	}
	var grantID string
	if h.consent != nil {
		var err error
		grantID, err = h.consent.Authorize(ctx, authReq)
		if err != nil {
			return AcquireResult{}, err
		}
	}

	h.mu.Lock()
	if h.lease != nil {
		h.mu.Unlock()
		return AcquireResult{}, errors.New("computer_lease_occupied")
	}
	leaseID := "cu-" + rand.Text()[:12]
	var leaseCtx context.Context
	var cancel context.CancelFunc
	finish := func(string) {}
	expiresAt := time.Now().Add(dur).Unix()

	l := &activeLease{
		id:           leaseID,
		ownerSubject: actor.Subject,
		ownerDevice:  actor.DeviceID,
		runID:        req.RunID,
		chatID:       req.ChatID,
	}
	if h.consent != nil {
		var snap consent.SessionSnapshot
		var sessCtx context.Context
		sessCtx, snap, finish = h.consent.StartSession(ctx, authReq, grantID, func() {
			h.interrupt(l, "consent_kicked")
		})
		leaseCtx, cancel = context.WithCancel(sessCtx)
		expiresAt = snap.ExpiresAtUnix
	} else {
		leaseCtx, cancel = context.WithTimeout(ctx, dur)
	}
	l.ctx = leaseCtx
	l.cancel = cancel
	l.consentEnd = finish
	h.lease = l
	h.mu.Unlock()

	return AcquireResult{LeaseID: leaseID, ExpiresAtUnix: expiresAt}, nil
}

func (h *Host) Release(actor Actor, req ReleaseRequest) (ReleaseResult, error) {
	h.mu.Lock()
	l := h.lease
	if l == nil || l.id != req.LeaseID {
		h.mu.Unlock()
		return ReleaseResult{Released: false}, nil
	}
	if l.ownerSubject != actor.Subject || l.ownerDevice != actor.DeviceID {
		h.mu.Unlock()
		return ReleaseResult{}, errors.New("computer_lease_forbidden")
	}
	h.lease = nil
	h.mu.Unlock()

	l.cancel()
	if l.consentEnd != nil {
		l.consentEnd("released")
	}
	return ReleaseResult{Released: true}, nil
}

func (h *Host) Call(ctx context.Context, actor Actor, req CallRequest) CallResult {
	notStarted := func(code, msg string) CallResult {
		return CallResult{ExecutionState: "not_started", ErrorCode: code, Message: msg}
	}
	if !h.cfg.Enabled {
		return notStarted("computer_use_disabled", "Remote computer use is disabled")
	}
	if req.CallerKind != CallerKindUserMainRun {
		return notStarted("main_run_only", "Computer control requires a direct user request in the main conversation")
	}

	h.mu.Lock()
	l := h.lease
	h.mu.Unlock()
	if l == nil || l.id != req.LeaseID || l.runID != req.RunID || l.ctx.Err() != nil {
		return notStarted("computer_lease_mismatch", "Invalid or expired computer control lease")
	}
	if l.ownerSubject != actor.Subject || l.ownerDevice != actor.DeviceID {
		return notStarted("computer_lease_forbidden", "Caller does not own active computer control lease")
	}
	if l.interrupted.Load() {
		return CallResult{ExecutionState: "interrupted_by_user", ErrorCode: "interrupted_by_user", Message: "Interrupted by local or remote human user"}
	}

	callCtx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
			cancel()
		case <-callCtx.Done():
		}
	}()

	switch req.Tool {
	case "list_apps":
		apps, err := h.driver.ListApps(callCtx)
		if err != nil {
			if l.interrupted.Load() {
				return CallResult{ExecutionState: "interrupted_by_user", ErrorCode: "interrupted_by_user"}
			}
			return CallResult{ExecutionState: "unknown", ErrorCode: "computer_call_failed", Message: err.Error()}
		}
		visible := make([]AppInfo, 0, len(apps))
		for _, a := range apps {
			if !isAppBlocked(a.App, h.cfg.AllowedApps, h.cfg.BlockedApps) {
				visible = append(visible, a)
			}
		}
		return CallResult{ExecutionState: "complete", Data: map[string]any{"apps": visible}}

	case "get_app_state":
		var args struct {
			App               string `json:"app"`
			IncludeScreenshot bool   `json:"include_screenshot,omitempty"`
			Activate          bool   `json:"activate,omitempty"`
			ElementIndex      string `json:"element_index,omitempty"`
		}
		if jsonutil.StrictDecode(req.Arguments, &args) != nil || strings.TrimSpace(args.App) == "" {
			return notStarted("invalid_args", "get_app_state requires app")
		}
		if args.ElementIndex != "" && !elementRefPattern.MatchString(args.ElementIndex) {
			return notStarted("invalid_args", "invalid element_index")
		}
		if isAppBlocked(args.App, h.cfg.AllowedApps, h.cfg.BlockedApps) {
			return notStarted("app_forbidden", "Target app is blocked or outside allowedApps")
		}
		out, err := h.driver.GetAppState(callCtx, args.App, args.IncludeScreenshot, args.Activate, args.ElementIndex)
		if err != nil {
			if l.interrupted.Load() {
				return CallResult{ExecutionState: "interrupted_by_user", ErrorCode: "interrupted_by_user"}
			}
			return CallResult{ExecutionState: "unknown", ErrorCode: "computer_call_failed", Message: err.Error()}
		}
		res := CallResult{ExecutionState: "complete", Data: map[string]any{"app": out.App, "tree": out.Tree}}
		if len(out.RawPNG) > 0 {
			w, ht, sha, pngErr := remotebrowser.ValidatePNG(out.RawPNG)
			if pngErr != nil {
				res.ScreenshotError = pngErr.Error()
			} else if req.ScreenshotTicketURL != "" {
				if pushErr := streamrelay.PostHTTP(ctx, h.gatewayURL, req.ScreenshotTicketURL, "image/png", int64(len(out.RawPNG)), bytes.NewReader(out.RawPNG), h.httpClient); pushErr != nil {
					res.ScreenshotError = "screenshot_upload_failed"
				} else {
					res.Screenshot = &remotebrowser.ScreenshotReceipt{Width: w, Height: ht, SizeBytes: int64(len(out.RawPNG)), SHA256: sha}
				}
			} else {
				res.Screenshot = &remotebrowser.ScreenshotReceipt{Width: w, Height: ht, SizeBytes: int64(len(out.RawPNG)), SHA256: sha}
			}
		}
		return res

	case "query":
		var args struct {
			App   string `json:"app"`
			Text  string `json:"text,omitempty"`
			Role  string `json:"role,omitempty"`
			Exact bool   `json:"exact,omitempty"`
			Limit int    `json:"limit,omitempty"`
		}
		if jsonutil.StrictDecode(req.Arguments, &args) != nil || strings.TrimSpace(args.App) == "" {
			return notStarted("invalid_args", "query requires app")
		}
		if args.Limit < 0 || args.Limit > 50 {
			return notStarted("invalid_args", "limit must be in range 1-50")
		}
		if args.Limit == 0 {
			args.Limit = 20
		}
		if isAppBlocked(args.App, h.cfg.AllowedApps, h.cfg.BlockedApps) {
			return notStarted("app_forbidden", "Target app is blocked or outside allowedApps")
		}
		matches, err := h.driver.Query(callCtx, args.App, args.Text, args.Role, args.Exact, args.Limit)
		if err != nil {
			if l.interrupted.Load() {
				return CallResult{ExecutionState: "interrupted_by_user", ErrorCode: "interrupted_by_user"}
			}
			return CallResult{ExecutionState: "unknown", ErrorCode: "computer_call_failed", Message: err.Error()}
		}
		return CallResult{ExecutionState: "complete", Data: matches}

	case "batch":
		var args struct {
			App   string     `json:"app"`
			Calls []StepCall `json:"calls"`
		}
		if jsonutil.StrictDecode(req.Arguments, &args) != nil || strings.TrimSpace(args.App) == "" || len(args.Calls) < 1 || len(args.Calls) > 20 {
			return notStarted("invalid_args", "batch requires app and 1-20 calls")
		}
		if isAppBlocked(args.App, h.cfg.AllowedApps, h.cfg.BlockedApps) {
			return notStarted("app_forbidden", "Target app is blocked or outside allowedApps")
		}
		for i, step := range args.Calls {
			if err := validateStep(args.App, step); err != nil {
				return notStarted("invalid_args", err.Error()+" at step "+strconv.Itoa(i))
			}
		}

		steps := make([]StepOutcome, 0, len(args.Calls))
		for i, step := range args.Calls {
			if l.interrupted.Load() || callCtx.Err() != nil {
				steps = append(steps, StepOutcome{Index: i, Tool: step.Tool, Status: "interrupted_by_user", Error: "interrupted_by_user"})
				return CallResult{ExecutionState: "interrupted_by_user", Steps: steps, ErrorCode: "interrupted_by_user"}
			}
			if err := h.driver.ExecuteStep(callCtx, args.App, step); err != nil {
				if l.interrupted.Load() {
					steps = append(steps, StepOutcome{Index: i, Tool: step.Tool, Status: "interrupted_by_user", Error: "interrupted_by_user"})
					return CallResult{ExecutionState: "interrupted_by_user", Steps: steps, ErrorCode: "interrupted_by_user"}
				}
				steps = append(steps, StepOutcome{Index: i, Tool: step.Tool, Status: "failed", Error: err.Error()})
				return CallResult{ExecutionState: "unknown", Steps: steps, ErrorCode: "computer_step_failed", Message: err.Error()}
			}
			steps = append(steps, StepOutcome{Index: i, Tool: step.Tool, Status: "complete"})
		}
		return CallResult{ExecutionState: "complete", Steps: steps}

	default:
		return notStarted("unknown_computer_tool", "Unsupported computer control tool")
	}
}
