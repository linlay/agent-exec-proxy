package link

import (
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/desktop"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/remotebrowser"
	"github.com/linlay/agent-exec-proxy/internal/remotecomputer"
	"github.com/linlay/agent-exec-proxy/internal/remotessh"
	"github.com/linlay/agent-exec-proxy/internal/telemetry"
	"github.com/linlay/agent-exec-proxy/internal/transfer"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

// RemoteServices bundles optional Phase 2-4 remote subsystems wired into Link v2.
type RemoteServices struct {
	Folders   *workspace.Folders
	Consent   *consent.Controller
	Telemetry *telemetry.Collector
	Transfer  *transfer.Manager
	Desktop   *desktop.Manager
	SSH       *remotessh.Manager
	Browser   *remotebrowser.Host
	Computer  *remotecomputer.Host
}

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
	remote       *RemoteServices
	execSem      chan struct{}
	search       *workspace.Searcher
	accepted     []string // nil only for legacy peers with no data.tools

	// Fixed stripes bound memory even for invalid or short-lived paths.
	pathLocks [64]sync.Mutex

	activeMu    sync.Mutex
	activeCalls map[string]context.CancelFunc
}

func newSession(cfg config.Config, subject, device, binding, negotiated string, root *os.Root, receipts receipt.Store, runner *execrunner.Runner, caps *capability.Registry, remote *RemoteServices) *session {
	var search *workspace.Searcher
	if cfg.SearchEnabled() && negotiated != ReadProtocol {
		search = workspace.NewWorkspaceSearcher(cfg.Workspace)
	}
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
		remote:       remote,
		execSem:      make(chan struct{}, conc),
		search:       search,
		activeCalls:  map[string]context.CancelFunc{},
	}
}

func (s *session) allowsExec() bool {
	return s.negotiated == ExecProtocol || s.negotiated == RemoteProtocol
}

func (s *session) allowsRemote() bool {
	return s.negotiated == RemoteProtocol
}

func (s *session) recordActivity(name, status string, startedAt time.Time) {
	if s.remote != nil && s.remote.Telemetry != nil {
		s.remote.Telemetry.RecordActivity(name, status, startedAt, time.Since(startedAt))
	}
}

func (s *session) pathMutex(path string) *sync.Mutex {
	key := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(path), "@workspace/"), "./")
	return &s.pathLocks[crc32.ChecksumIEEE([]byte(key))%uint32(len(s.pathLocks))]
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

// A protocol is only an upper bound. For upgraded peers the explicit
// registration intersection also governs invoke and preview, not just describe.
func (s *session) offeredTools() []string { return s.localTools(false) }

func (s *session) localTools(legacy bool) []string {
	tools := make([]string, 0, 6)
	if s.binding == "" || len(s.cfg.Workspace.Folders) > 0 && (s.remote == nil || s.remote.Folders == nil || s.cfg.CheckFolderScope() != nil) {
		return tools
	}
	if s.cfg.ReadEnabled() {
		tools = append(tools, "file_read")
	}
	if s.allowsExec() {
		if !legacy && s.cfg.SearchEnabled() && s.search != nil {
			tools = append(tools, "file_glob", "file_grep")
		}
		if s.cfg.WriteEnabled() {
			tools = append(tools, "file_write")
		}
		if !legacy && s.cfg.EditEnabled() {
			tools = append(tools, "file_edit")
		}
		if s.cfg.ExecEnabled() && s.runner != nil {
			ok, _ := s.runner.Available()
			if ok && (legacy || s.runner.RemoteAvailable()) {
				tools = append(tools, "bash")
			}
		}
	}
	return tools
}

func (s *session) acceptTools(ack []string) {
	s.accepted = slices.DeleteFunc(s.offeredTools(), func(name string) bool { return !slices.Contains(ack, name) })
	// Front-end shell calls must serialize for the lifetime of the binding.
	s.execSem = make(chan struct{}, 1)
}

func (s *session) enabledTools() []string {
	if s.accepted != nil {
		return s.accepted
	}
	// A pre-tools gateway acknowledges the protocol alone. Keep its
	// historical behavior, without enabling search, edit or preview.
	return s.localTools(true)
}

func (s *session) handle(execCtx context.Context, f frame) frame {
	if f.Frame != "request" || !jsonutil.ValidText(f.ID, 128) {
		return f.fail(400, "invalid_request")
	}
	if f.Actor == nil || f.Actor.Subject != s.subject || !jsonutil.ValidDeviceID(f.Actor.Device) || (f.Target != "" && f.Target != s.device) {
		return f.fail(403, "forbidden")
	}

	if f.Actor.Device == s.device {
		return f.fail(403, "self_target_forbidden")
	}
	if !slices.Contains(s.cfg.AllowedDevices, f.Actor.Device) {
		return f.fail(403, "forbidden")
	}
	if s.binding == "" || len(s.cfg.Workspace.Folders) > 0 && (s.remote == nil || s.remote.Folders == nil || s.cfg.CheckFolderScope() != nil) {
		return f.fail(403, "device_tools_unavailable")
	}
	if (f.Type == opCancel || f.Type == opStatus || f.Type == opPreview) && !s.allowsExec() {
		return f.fail(403, "operation_forbidden")
	}
	switch f.Type {
	case opDescribe:
		return s.handleDescribe(f)
	case opInvoke, opPreview:
		return s.handleInvoke(execCtx, f)
	case opCancel:
		return s.handleCancel(f)
	case opStatus:
		return s.handleStatus(f)
	default:
		if len(s.cfg.Workspace.Folders) > 0 {
			switch f.Type {
			case opTransferDescribe, opTransferList, opTransferUpload, opTransferDownload:
			default:
				return f.fail(403, "operation_forbidden")
			}
		}
		if !s.allowsRemote() || s.remote == nil {
			return f.fail(403, "operation_forbidden")
		}
		return s.handleRemote(execCtx, f)
	}
}

func (s *session) handleDescribe(f frame) frame {
	if len(f.Payload) > maxInvokePayloadBytes {
		return f.fail(413, "request_too_large")
	}
	if len(f.Payload) != 0 && jsonutil.StrictDecode(f.Payload, &struct{}{}) != nil {
		return f.fail(400, "invalid_request")
	}
	tools := s.enabledTools()
	resp := map[string]any{
		"toolProtocol": s.negotiated,
		"workspaceId":  s.cfg.Workspace.ID,
		"bindingId":    s.binding,
		"tools":        tools,
	}
	if len(s.cfg.Workspace.Folders) > 0 {
		names := make([]string, 0, len(s.cfg.Workspace.Folders))
		for _, dir := range s.cfg.Workspace.Folders {
			names = append(names, "@workspace/"+dir.Name)
		}
		resp["workspacePaths"] = names
	}
	if s.allowsExec() && s.runner != nil {
		facts := s.runner.Facts()
		facts.MaxWriteBytes = s.cfg.Workspace.Write.MaxFileBytes
		if s.accepted != nil {
			facts.MaxConcurrency = 1
			facts.MaxOutputBytes = min(facts.MaxOutputBytes, config.DefaultExecOutputBytes)
		}
		resp["runtime"] = facts
	}
	if s.allowsExec() && s.capabilities != nil {
		health := s.capabilities.Report()
		for i := range health {
			allowed := true
			switch health[i].Name {
			case "workspace.read":
				allowed = slices.Contains(tools, "file_read")
			case "workspace.search":
				allowed = slices.Contains(tools, "file_glob") || slices.Contains(tools, "file_grep")
			case "workspace.write":
				allowed = slices.Contains(tools, "file_write")
			case "workspace.edit":
				allowed = slices.Contains(tools, "file_edit")
			case "exec.shell":
				allowed = slices.Contains(tools, "bash")
			}
			health[i].Available = health[i].Available && allowed
		}
		resp["capabilities"] = health
	}
	if s.allowsRemote() && s.remote != nil {
		remoteSummary := map[string]any{
			"telemetryEnabled": s.cfg.Remote.Telemetry.Enabled,
			"consentRequired":  s.cfg.ConsentRequired(),
		}
		if s.remote.Transfer != nil {
			remoteSummary["transfer"] = s.remote.Transfer.Describe()
		}
		if s.remote.Desktop != nil {
			remoteSummary["desktop"] = s.remote.Desktop.Describe()
		}
		if s.remote.SSH != nil {
			remoteSummary["ssh"] = s.remote.SSH.Describe()
		}
		if s.remote.Browser != nil {
			remoteSummary["browser"] = s.remote.Browser.Describe()
		}
		if s.remote.Computer != nil {
			remoteSummary["computer"] = s.remote.Computer.Describe()
		}
		resp["remote"] = remoteSummary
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
	if len(f.Payload) > maxWritePayloadBytes || (!s.allowsExec() && len(f.Payload) > maxInvokePayloadBytes) {
		return f.fail(413, "request_too_large")
	}
	var call invocation
	if jsonutil.StrictDecode(f.Payload, &call) != nil || !jsonutil.ValidText(call.RunID, 256) || !jsonutil.ValidText(call.ToolCallID, 256) ||
		call.TimeoutMS < 0 || len(call.Arguments) == 0 || call.Arguments[0] != '{' {
		return f.fail(400, "invalid_request")
	}
	limit := maxInvokePayloadBytes
	if s.allowsExec() {
		switch call.Tool {
		case "file_write":
			n := s.cfg.Workspace.Write.MaxFileBytes
			if n <= 0 {
				n = config.DefaultWriteMaxFileBytes
			}
			limit = min(maxWritePayloadBytes, 6*n+(64<<10))
		case "file_edit":
			limit = maxEditPayloadBytes
		}
	}
	if len(f.Payload) > limit {
		return f.fail(413, "request_too_large")
	}
	if call.WorkspaceID != s.cfg.Workspace.ID || call.BindingID != s.binding {
		return f.fail(409, "binding_changed")
	}

	if !slices.Contains(s.enabledTools(), call.Tool) {
		return f.fail(403, "tool_unsupported")
	}
	if f.Type == opPreview {
		if s.accepted == nil || (call.Tool != "file_write" && call.Tool != "file_edit") {
			return f.fail(403, "tool_unsupported")
		}
		return s.preview(execCtx, f, call)
	}
	started := time.Now()
	switch call.Tool {
	case "file_read":
		var args workspace.ReadArgs
		if jsonutil.StrictDecode(call.Arguments, &args) != nil || args.FilePath == "" {
			return f.fail(400, "invalid_arguments")
		}
		root := s.root
		alias := ""
		if len(s.cfg.Workspace.Folders) > 0 {
			var valid bool
			root, alias, args.FilePath, valid = s.remote.Folders.Resolve(args.FilePath, false)
			if !valid {
				return s.toolFailure(f, call, "path_forbidden")
			}
		}
		res := workspace.ReadWithPolicy(root, args, s.cfg.Workspace.Read)
		if alias != "" && res.Snapshot != nil {
			res.Snapshot.Path = "@workspace/" + alias + strings.TrimPrefix(res.Snapshot.Path, "@workspace")
		}
		status := "ok"
		if res.Result.ExitCode != 0 {
			status = "error"
		}
		s.recordActivity("file_read", status, started)
		return f.reply(struct {
			ToolCallID string `json:"toolCallId"`
			BindingID  string `json:"bindingId"`
			workspace.ReadResult
		}{call.ToolCallID, s.binding, res})

	case "file_glob", "file_grep":
		return s.invokeSearch(execCtx, f, call)
	case "file_write", "file_edit":
		return s.invokeMutation(execCtx, f, call)

	case "bash":
		if s.accepted != nil && !s.runner.RemoteAvailable() {
			return f.fail(409, "binding_changed")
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
				s.recordActivity("bash", "cancelled", started)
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
			// The binary may have changed while this call waited for the slot.
			if s.accepted != nil && !s.runner.RemoteAvailable() {
				return receipt.StatusFailed, map[string]any{
					"toolCallId": call.ToolCallID, "bindingId": s.binding,
					"result": workspace.Result{ExitCode: -1, Error: "sandbox_unavailable"},
				}, "sandbox_unavailable"
			}
			res := s.runner.Execute(callCtx, s.root, args)
			if s.accepted != nil && len(res.Result.Output) > config.DefaultExecOutputBytes {
				res.Result.Output = strings.ToValidUTF8(res.Result.Output[:config.DefaultExecOutputBytes], "")
				res.Truncated = true
			}
			payload := struct {
				ToolCallID string `json:"toolCallId"`
				BindingID  string `json:"bindingId"`
				execrunner.ExecResult
			}{call.ToolCallID, s.binding, res}
			switch {
			case res.Cancelled:
				s.recordActivity("bash", "cancelled", started)
				return receipt.StatusCancelled, payload, res.Result.Error
			case res.Result.ExitCode == 0:
				s.recordActivity("bash", "ok", started)
				return receipt.StatusCompleted, payload, ""
			default:
				s.recordActivity("bash", "error", started)
				return receipt.StatusFailed, payload, res.Result.Error
			}
		})

	default:
		return f.fail(403, "tool_unsupported")
	}
}

func (s *session) handleRemote(execCtx context.Context, f frame) frame {
	if len(f.Payload) > maxRemotePayloadBytes {
		return f.fail(413, "request_too_large")
	}
	started := time.Now()
	finish := func(resp frame) frame {
		status := "ok"
		if resp.Frame == "error" {
			status = resp.Type
		}
		s.recordActivity(f.Type, status, started)
		return resp
	}

	requireEmpty := func() bool {
		return len(f.Payload) == 0 || jsonutil.StrictDecode(f.Payload, &struct{}{}) == nil
	}

	switch f.Type {
	case opDeviceStatus:
		if !s.cfg.Remote.Telemetry.Enabled || s.remote.Telemetry == nil {
			return finish(f.fail(403, "telemetry_disabled"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(s.remote.Telemetry.Snapshot(s.binding, s.remote.Consent, s.capabilities)))

	case opRemoteSessions:
		if s.remote.Consent == nil {
			return finish(f.fail(503, "consent_unavailable"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(map[string]any{"sessions": s.remote.Consent.ActiveSessions()}))

	case opRemoteKick:
		if s.remote.Consent == nil {
			return finish(f.fail(503, "consent_unavailable"))
		}
		var req kickPayload
		if len(f.Payload) > 0 && jsonutil.StrictDecode(f.Payload, &req) != nil {
			return finish(f.fail(400, "invalid_request"))
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "remote_controller_kick"
		}
		var kicked int
		if req.All || req.SessionID == "" {
			kicked = s.remote.Consent.KickAll(reason)
		} else if s.remote.Consent.Kick(req.SessionID, reason) {
			kicked = 1
		}
		return finish(f.reply(map[string]any{"kicked": kicked}))

	case opTransferDescribe:
		if s.remote.Transfer == nil {
			return finish(f.fail(403, "transfer_disabled"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(s.remote.Transfer.Describe()))

	case opTransferList:
		if s.remote.Transfer == nil {
			return finish(f.fail(403, "transfer_disabled"))
		}
		var req transfer.ListRequest
		if len(f.Payload) > 0 && jsonutil.StrictDecode(f.Payload, &req) != nil {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Transfer.List(execCtx, transfer.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opTransferUpload:
		if s.remote.Transfer == nil {
			return finish(f.fail(403, "transfer_disabled"))
		}
		var req transfer.UploadRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.TargetPath == "" || req.TicketURL == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Transfer.Upload(execCtx, transfer.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opTransferDownload:
		if s.remote.Transfer == nil {
			return finish(f.fail(403, "transfer_disabled"))
		}
		var req transfer.DownloadRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.Path == "" || req.TicketURL == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Transfer.Download(execCtx, transfer.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opDesktopDescribe:
		if s.remote.Desktop == nil {
			return finish(f.fail(403, "desktop_disabled"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(s.remote.Desktop.Describe()))

	case opDesktopOpen:
		if s.remote.Desktop == nil {
			return finish(f.fail(403, "desktop_disabled"))
		}
		var req desktop.OpenRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.TicketURL == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Desktop.Open(execCtx, desktop.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opDesktopClose:
		if s.remote.Desktop == nil {
			return finish(f.fail(403, "desktop_disabled"))
		}
		var req sessionIDPayload
		if jsonutil.StrictDecode(f.Payload, &req) != nil || !jsonutil.ValidText(req.SessionID, 128) {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(map[string]any{"closed": s.remote.Desktop.Close(req.SessionID)}))

	case opSSHDescribe:
		if s.remote.SSH == nil {
			return finish(f.fail(403, "ssh_disabled"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(s.remote.SSH.Describe()))

	case opSSHOpen:
		if s.remote.SSH == nil {
			return finish(f.fail(403, "ssh_disabled"))
		}
		var req remotessh.OpenRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.TicketURL == "" || req.User == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.SSH.Open(execCtx, remotessh.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opSSHClose:
		if s.remote.SSH == nil {
			return finish(f.fail(403, "ssh_disabled"))
		}
		var req sessionIDPayload
		if jsonutil.StrictDecode(f.Payload, &req) != nil || !jsonutil.ValidText(req.SessionID, 128) {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(map[string]any{"closed": s.remote.SSH.Close(req.SessionID)}))

	case opBrowserDescribe:
		if s.remote.Browser == nil {
			return finish(f.fail(403, "browser_disabled"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(s.remote.Browser.Describe()))

	case opBrowserOpen:
		if s.remote.Browser == nil {
			return finish(f.fail(403, "browser_disabled"))
		}
		var req remotebrowser.OpenRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Browser.Open(execCtx, remotebrowser.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opBrowserExecute:
		if s.remote.Browser == nil {
			return finish(f.fail(403, "browser_disabled"))
		}
		var req remotebrowser.Request
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.ID == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Browser.Execute(execCtx, remotebrowser.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opBrowserCancel:
		if s.remote.Browser == nil {
			return finish(f.fail(403, "browser_disabled"))
		}
		var req remotebrowser.CancelRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.SessionID == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Browser.Cancel(execCtx, remotebrowser.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opBrowserEndLease:
		if s.remote.Browser == nil {
			return finish(f.fail(403, "browser_disabled"))
		}
		var req remotebrowser.EndLeaseRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.SessionID == "" || req.ExpectedLeaseID == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Browser.EndLease(execCtx, remotebrowser.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opBrowserCloseSession:
		if s.remote.Browser == nil {
			return finish(f.fail(403, "browser_disabled"))
		}
		var req remotebrowser.CloseSessionRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.SessionID == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Browser.CloseSession(execCtx, remotebrowser.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opComputerDescribe:
		if s.remote.Computer == nil {
			return finish(f.fail(403, "computer_use_disabled"))
		}
		if !requireEmpty() {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(s.remote.Computer.Describe()))

	case opComputerAcquire:
		if s.remote.Computer == nil {
			return finish(f.fail(403, "computer_use_disabled"))
		}
		var req remotecomputer.AcquireRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Computer.Acquire(execCtx, remotecomputer.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opComputerCall:
		if s.remote.Computer == nil {
			return finish(f.fail(403, "computer_use_disabled"))
		}
		var req remotecomputer.CallRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.Tool == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res := s.remote.Computer.Call(execCtx, remotecomputer.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		return finish(f.reply(res))

	case opComputerRelease:
		if s.remote.Computer == nil {
			return finish(f.fail(403, "computer_use_disabled"))
		}
		var req remotecomputer.ReleaseRequest
		if jsonutil.StrictDecode(f.Payload, &req) != nil || req.LeaseID == "" {
			return finish(f.fail(400, "invalid_request"))
		}
		res, err := s.remote.Computer.Release(remotecomputer.Actor{Subject: f.Actor.Subject, DeviceID: f.Actor.Device}, req)
		if err != nil {
			return finish(remoteErrFrame(f, err))
		}
		return finish(f.reply(res))

	case opComputerInterrupt:
		if s.remote.Computer == nil {
			return finish(f.fail(403, "computer_use_disabled"))
		}
		var req interruptPayload
		if len(f.Payload) > 0 && jsonutil.StrictDecode(f.Payload, &req) != nil {
			return finish(f.fail(400, "invalid_request"))
		}
		return finish(f.reply(map[string]any{"interrupted": s.remote.Computer.HumanInterrupt(req.Reason)}))

	default:
		return f.fail(403, "operation_forbidden")
	}
}

func remoteErrFrame(f frame, err error) frame {
	switch {
	case errors.Is(err, consent.ErrConsentRequired):
		return f.fail(403, "consent_required")
	case errors.Is(err, consent.ErrUserRejected):
		return f.fail(403, "user_rejected")
	case errors.Is(err, consent.ErrConsentTimeout):
		return f.fail(408, "consent_timeout")
	}
	codeStr := sanitizeErrorCode(err.Error())
	switch {
	case strings.HasSuffix(codeStr, "_disabled"),
		strings.HasSuffix(codeStr, "_forbidden"),
		strings.HasSuffix(codeStr, "_unsupported_platform"),
		codeStr == "main_run_only",
		codeStr == "desktop_rfb_must_be_loopback":
		return f.fail(403, codeStr)
	case strings.HasSuffix(codeStr, "_busy"),
		strings.HasSuffix(codeStr, "_occupied"),
		strings.HasSuffix(codeStr, "_mismatch"),
		strings.HasSuffix(codeStr, "_limit"),
		codeStr == "too_many_conflicts":
		return f.fail(409, codeStr)
	case codeStr == "file_not_found",
		codeStr == "parent_not_found",
		codeStr == "browser_session_not_found":
		return f.fail(404, codeStr)
	case strings.HasPrefix(codeStr, "invalid_"),
		codeStr == "file_too_large",
		codeStr == "size_mismatch",
		codeStr == "sha256_mismatch",
		codeStr == "offset_out_of_range",
		strings.HasPrefix(codeStr, "ticket_"):
		return f.fail(400, codeStr)
	case strings.HasSuffix(codeStr, "_unavailable"),
		strings.HasSuffix(codeStr, "_unconfigured"),
		strings.HasSuffix(codeStr, "_not_attached"),
		strings.HasSuffix(codeStr, "_interrupted"):
		return f.fail(503, codeStr)
	default:
		return f.fail(500, codeStr)
	}
}

func sanitizeErrorCode(raw string) string {
	if len(raw) == 0 || len(raw) > 64 {
		return "remote_operation_failed"
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '_' && c != '-' {
			return "remote_operation_failed"
		}
	}
	return raw
}

func (s *session) invokeWithReceipt(execCtx context.Context, f frame, call invocation, run func(context.Context) (receipt.Status, any, string)) frame {
	if s.receipts == nil {
		return f.fail(500, "receipt_unavailable")
	}
	if call.IssuedAtUnix <= 0 {
		return f.fail(400, "invalid_request")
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
	key.IssuedAtUnix = call.IssuedAtUnix
	lease, existing, err := s.receipts.Begin(execCtx, key, call.Tool, argsDigest)
	if err != nil {
		switch {
		case errors.Is(err, receipt.ErrConflict):
			if s.accepted != nil {
				return s.toolFailure(f, call, "idempotency_conflict")
			}
			return f.fail(409, "receipt_conflict")
		case errors.Is(err, receipt.ErrExpired):
			if s.accepted != nil {
				return s.toolFailure(f, call, "request_expired")
			}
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

func (s *session) toolFailure(f frame, call invocation, code string) frame {
	return f.reply(map[string]any{"toolCallId": call.ToolCallID, "bindingId": s.binding,
		"result": workspace.Result{ExitCode: -1, Error: code}})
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
		WorkspaceID:  s.receiptWorkspace(),
		RunID:        runID,
		ToolCallID:   toolCallID,
	}
}
