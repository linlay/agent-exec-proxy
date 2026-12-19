package link

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

// session holds the connection-scoped binding and shared execution subsystems.
// Reconnecting allocates a new bindingId so stale controller selections fail with 409.
type session struct {
	cfg          config.Config
	subject      string
	device       string
	binding      string
	negotiated   string
	root         *os.Root
	receipts     receipt.Store
	runner       *execrunner.Runner
	capabilities *capability.Registry
	execSem      chan struct{}

	pathMuGuard sync.Mutex
	pathLocks   map[string]*sync.Mutex

	activeMu    sync.Mutex
	activeCalls map[string]context.CancelFunc
}

func newSession(cfg config.Config, subject, device, binding, negotiated string, root *os.Root, receipts receipt.Store, runner *execrunner.Runner, caps *capability.Registry) *session {
	conc := cfg.Exec.MaxConcurrency
	if conc <= 0 {
		conc = config.DefaultExecConcurrency
	}
	return &session{
		cfg:          cfg,
		subject:      subject,
		device:       device,
		binding:      binding,
		negotiated:   negotiated,
		root:         root,
		receipts:     receipts,
		runner:       runner,
		capabilities: caps,
		execSem:      make(chan struct{}, conc),
		pathLocks:    map[string]*sync.Mutex{},
		activeCalls:  map[string]context.CancelFunc{},
	}
}

func (s *session) pathMutex(path string) *sync.Mutex {
	s.pathMuGuard.Lock()
	defer s.pathMuGuard.Unlock()
	m, ok := s.pathLocks[path]
	if !ok {
		m = &sync.Mutex{}
		s.pathLocks[path] = m
	}
	return m
}

func (s *session) registerActive(keyID string, cancel context.CancelFunc) {
	s.activeMu.Lock()
	s.activeCalls[keyID] = cancel
	s.activeMu.Unlock()
}

func (s *session) unregisterActive(keyID string) {
	s.activeMu.Lock()
	delete(s.activeCalls, keyID)
	s.activeMu.Unlock()
}

func (s *session) cancelActive(keyID string) bool {
	s.activeMu.Lock()
	cancel, ok := s.activeCalls[keyID]
	s.activeMu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

func (s *session) enabledTools() []string {
	if s.binding == "" {
		return nil
	}
	tools := make([]string, 0, 3)
	if s.cfg.ReadEnabled() {
		tools = append(tools, "file_read")
	}
	if s.negotiated == ExecProtocol {
		if s.cfg.WriteEnabled() {
			tools = append(tools, "file_write")
		}
		if s.runner != nil {
			if ok, _ := s.runner.Available(); ok {
				tools = append(tools, "bash")
			}
		}
	}
	return tools
}

func (s *session) handle(execCtx context.Context, f frame) frame {
	if f.Frame != "request" || !jsonutil.ValidText(f.ID, 128) {
		return f.fail(400, "invalid_request")
	}
	if f.Actor == nil || f.Actor.Subject != s.subject || !jsonutil.ValidDeviceID(f.Actor.Device) || (f.Target != "" && f.Target != s.device) {
		return f.fail(403, "forbidden")
	}

	switch f.Type {
	case opAgents, opChats:
		// Gateway pulls these two snapshots using the registered device as actor.
		if f.Actor.Device != s.device {
			return f.fail(403, "operation_forbidden")
		}
		return f.reply([]string{})

	case opDescribe, opInvoke, opCancel, opStatus:
		if f.Actor.Device == s.device {
			return f.fail(403, "self_target_forbidden")
		}
		if !slices.Contains(s.cfg.AllowedDevices, f.Actor.Device) {
			return f.fail(403, "forbidden")
		}
		if s.binding == "" {
			return f.fail(403, "device_tools_unavailable")
		}
		if (f.Type == opCancel || f.Type == opStatus) && s.negotiated != ExecProtocol {
			return f.fail(403, "operation_forbidden")
		}

	default:
		return f.fail(403, "operation_forbidden")
	}

	switch f.Type {
	case opDescribe:
		return s.handleDescribe(f)
	case opInvoke:
		return s.handleInvoke(execCtx, f)
	case opCancel:
		return s.handleCancel(f)
	case opStatus:
		return s.handleStatus(f)
	default:
		return f.fail(403, "operation_forbidden")
	}
}

func (s *session) handleDescribe(f frame) frame {
	if len(f.Payload) != 0 && jsonutil.StrictDecode(f.Payload, &struct{}{}) != nil {
		return f.fail(400, "invalid_request")
	}
	resp := map[string]any{
		"toolProtocol": s.negotiated,
		"workspaceId":  s.cfg.Workspace.ID,
		"bindingId":    s.binding,
		"tools":        s.enabledTools(),
	}
	if s.negotiated == ExecProtocol && s.runner != nil {
		resp["runtime"] = s.runner.Facts()
	}
	if s.negotiated == ExecProtocol && s.capabilities != nil {
		resp["capabilities"] = s.capabilities.Report()
	}
	return f.reply(resp)
}

func (s *session) handleCancel(f frame) frame {
	if len(f.Payload) > maxInvokePayloadBytes {
		return f.fail(413, "request_too_large")
	}
	var req callRefPayload
	if jsonutil.StrictDecode(f.Payload, &req) != nil || !jsonutil.ValidText(req.RunID, 256) || !jsonutil.ValidText(req.ToolCallID, 256) {
		return f.fail(400, "invalid_request")
	}
	if req.WorkspaceID != s.cfg.Workspace.ID {
		return f.fail(409, "binding_changed")
	}
	key := s.receiptKey(f.Actor.Device, req.RunID, req.ToolCallID)
	if s.cancelActive(key.ID()) {
		return f.reply(map[string]any{
			"toolCallId": req.ToolCallID,
			"status":     "cancelling",
		})
	}
	if s.receipts != nil {
		if rec, found, err := s.receipts.Lookup(key); err == nil && found {
			return f.reply(map[string]any{
				"toolCallId": req.ToolCallID,
				"status":     rec.Status,
			})
		}
	}
	return f.reply(map[string]any{
		"toolCallId": req.ToolCallID,
		"status":     "not_found",
	})
}

func (s *session) handleStatus(f frame) frame {
	if len(f.Payload) > maxInvokePayloadBytes {
		return f.fail(413, "request_too_large")
	}
	var req callRefPayload
	if jsonutil.StrictDecode(f.Payload, &req) != nil || !jsonutil.ValidText(req.RunID, 256) || !jsonutil.ValidText(req.ToolCallID, 256) {
		return f.fail(400, "invalid_request")
	}
	if req.WorkspaceID != s.cfg.Workspace.ID {
		return f.fail(409, "binding_changed")
	}
	key := s.receiptKey(f.Actor.Device, req.RunID, req.ToolCallID)
	if s.receipts == nil {
		return f.reply(map[string]any{"toolCallId": req.ToolCallID, "status": "not_found"})
	}
	rec, found, err := s.receipts.Lookup(key)
	if err != nil {
		return f.fail(500, "receipt_unavailable")
	}
	if !found {
		return f.reply(map[string]any{"toolCallId": req.ToolCallID, "status": "not_found"})
	}
	out := map[string]any{
		"toolCallId": req.ToolCallID,
		"status":     rec.Status,
	}
	if rec.ErrorCode != "" {
		out["errorCode"] = rec.ErrorCode
	}
	if len(rec.Payload) > 0 && rec.Status != receipt.StatusRunning && rec.Status != receipt.StatusExpired {
		out["data"] = rec.Payload
	}
	return f.reply(out)
}

func (s *session) handleInvoke(execCtx context.Context, f frame) frame {
	if len(f.Payload) > maxInvokePayloadBytes {
		return f.fail(413, "request_too_large")
	}
	var call invocation
	if jsonutil.StrictDecode(f.Payload, &call) != nil || !jsonutil.ValidText(call.RunID, 256) || !jsonutil.ValidText(call.ToolCallID, 256) {
		return f.fail(400, "invalid_request")
	}
	if call.WorkspaceID != s.cfg.Workspace.ID || call.BindingID != s.binding {
		return f.fail(409, "binding_changed")
	}

	switch call.Tool {
	case "file_read":
		if !s.cfg.ReadEnabled() {
			return f.fail(403, "tool_unsupported")
		}
		var args workspace.ReadArgs
		if jsonutil.StrictDecode(call.Arguments, &args) != nil || args.FilePath == "" {
			return f.fail(400, "invalid_arguments")
		}
		return f.reply(struct {
			ToolCallID string `json:"toolCallId"`
			BindingID  string `json:"bindingId"`
			workspace.ReadResult
		}{call.ToolCallID, s.binding, workspace.ReadWithPolicy(s.root, args, s.cfg.Workspace.Read)})

	case "file_write":
		if s.negotiated != ExecProtocol || !s.cfg.WriteEnabled() {
			return f.fail(403, "tool_unsupported")
		}
		var args workspace.WriteArgs
		if jsonutil.StrictDecode(call.Arguments, &args) != nil || args.FilePath == "" {
			return f.fail(400, "invalid_arguments")
		}
		return s.invokeWithReceipt(execCtx, f, call, func(callCtx context.Context) (receipt.Status, any, string) {
			_ = callCtx
			mu := s.pathMutex(args.FilePath)
			mu.Lock()
			res := workspace.WriteWithPolicy(s.root, args, s.cfg.Workspace.Write)
			mu.Unlock()
			payload := struct {
				ToolCallID string `json:"toolCallId"`
				BindingID  string `json:"bindingId"`
				workspace.WriteResult
			}{call.ToolCallID, s.binding, res}
			if res.Result.ExitCode == 0 {
				return receipt.StatusCompleted, payload, ""
			}
			return receipt.StatusFailed, payload, res.Result.Error
		})

	case "bash":
		if s.negotiated != ExecProtocol || s.runner == nil {
			return f.fail(403, "tool_unsupported")
		}
		if ok, _ := s.runner.Available(); !ok {
			return f.fail(403, "tool_unsupported")
		}
		var args execrunner.ExecArgs
		if jsonutil.StrictDecode(call.Arguments, &args) != nil || args.Command == "" {
			return f.fail(400, "invalid_arguments")
		}
		return s.invokeWithReceipt(execCtx, f, call, func(callCtx context.Context) (receipt.Status, any, string) {
			select {
			case s.execSem <- struct{}{}:
				defer func() { <-s.execSem }()
			case <-callCtx.Done():
				res := execrunner.ExecResult{
					Result:    workspace.Result{ExitCode: -1, Error: "exec_cancelled"},
					Cancelled: true,
				}
				return receipt.StatusCancelled, struct {
					ToolCallID string `json:"toolCallId"`
					BindingID  string `json:"bindingId"`
					execrunner.ExecResult
				}{call.ToolCallID, s.binding, res}, "exec_cancelled"
			}
			res := s.runner.Execute(callCtx, s.root, args)
			payload := struct {
				ToolCallID string `json:"toolCallId"`
				BindingID  string `json:"bindingId"`
				execrunner.ExecResult
			}{call.ToolCallID, s.binding, res}
			switch {
			case res.Cancelled:
				return receipt.StatusCancelled, payload, res.Result.Error
			case res.Result.ExitCode == 0:
				return receipt.StatusCompleted, payload, ""
			default:
				return receipt.StatusFailed, payload, res.Result.Error
			}
		})

	default:
		return f.fail(403, "tool_unsupported")
	}
}

func (s *session) invokeWithReceipt(execCtx context.Context, f frame, call invocation, run func(context.Context) (receipt.Status, any, string)) frame {
	if s.receipts == nil {
		return f.fail(500, "receipt_unavailable")
	}
	digestInput, err := json.Marshal(struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}{Tool: call.Tool, Arguments: call.Arguments})
	if err != nil {
		return f.fail(400, "invalid_arguments")
	}
	argsDigest, err := jsonutil.CanonicalSHA256(digestInput)
	if err != nil {
		return f.fail(400, "invalid_arguments")
	}

	key := s.receiptKey(f.Actor.Device, call.RunID, call.ToolCallID)
	lease, existing, err := s.receipts.Begin(execCtx, key, call.Tool, argsDigest)
	if err != nil {
		switch {
		case errors.Is(err, receipt.ErrConflict):
			return f.fail(409, "receipt_conflict")
		case errors.Is(err, receipt.ErrExpired):
			return f.fail(409, "receipt_expired")
		default:
			return f.fail(500, "receipt_unavailable")
		}
	}
	if existing != nil {
		return s.replyFromReceipt(f, call.ToolCallID, *existing)
	}

	callCtx := execCtx
	var cancel context.CancelFunc
	if call.TimeoutMS > 0 {
		ms := min(call.TimeoutMS, int64(config.MaxExecTimeoutSeconds)*1000)
		callCtx, cancel = context.WithTimeout(execCtx, time.Duration(ms)*time.Millisecond)
	} else {
		callCtx, cancel = context.WithCancel(execCtx)
	}
	defer cancel()

	keyID := key.ID()
	s.registerActive(keyID, cancel)
	defer s.unregisterActive(keyID)

	status, value, errCode := run(callCtx)
	encoded, encErr := json.Marshal(value)
	if encErr != nil {
		_, _ = lease.Finish(receipt.StatusUnknown, nil, "encode_failed")
		return f.fail(500, "encode_failed")
	}
	rec, persistErr := lease.Finish(status, encoded, errCode)
	if persistErr != nil {
		return f.fail(500, "receipt_persist_failed")
	}
	return s.replyFromReceipt(f, call.ToolCallID, rec)
}

func (s *session) replyFromReceipt(f frame, toolCallID string, rec receipt.Record) frame {
	if rec.Status == receipt.StatusUnknown {
		return f.reply(map[string]any{
			"toolCallId": toolCallID,
			"bindingId":  s.binding,
			"status":     receipt.StatusUnknown,
			"result":     workspace.Result{ExitCode: -1, Error: "result_unknown"},
		})
	}
	if len(rec.Payload) > 0 {
		return frame{Frame: "response", ID: f.ID, Type: f.Type, Data: rec.Payload}
	}
	return f.reply(map[string]any{
		"toolCallId": toolCallID,
		"bindingId":  s.binding,
		"status":     rec.Status,
		"result":     workspace.Result{ExitCode: -1, Error: rec.ErrorCode},
	})
}

func (s *session) receiptKey(sourceDevice, runID, toolCallID string) receipt.Key {
	return receipt.Key{
		GatewayURL:   s.cfg.GatewayURL,
		Subject:      s.subject,
		SourceDevice: sourceDevice,
		TargetDevice: s.device,
		WorkspaceID:  s.cfg.Workspace.ID,
		RunID:        runID,
		ToolCallID:   toolCallID,
	}
}
