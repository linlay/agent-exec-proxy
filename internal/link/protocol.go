// Package link implements the execution peer of Device Link (v1 read/exec and v2 remote).
package link

import (
	"encoding/json"

	"github.com/linlay/agent-exec-proxy/internal/buildinfo"
)

const (
	ReadProtocol   = buildinfo.ReadProtocol
	ExecProtocol   = buildinfo.ExecProtocol
	RemoteProtocol = buildinfo.RemoteProtocol

	opRegister = "link.register"
	opDevices  = "/api/devices"
	opDescribe = "/api/tools/describe"
	opPreview  = "/api/tools/preview"
	opInvoke   = "/api/tools/invoke"
	opCancel   = "/api/tools/cancel"
	opStatus   = "/api/tools/status"

	// Phase 2: Telemetry, sessions, kill-switch, file transfer, remote desktop, Linux SSH.
	opDeviceStatus     = "/api/device/status"
	opRemoteSessions   = "/api/remote/sessions"
	opRemoteKick       = "/api/remote/kick"
	opTransferDescribe = "/api/transfer/describe"
	opTransferList     = "/api/transfer/list"
	opTransferUpload   = "/api/transfer/upload"
	opTransferDownload = "/api/transfer/download"
	opDesktopDescribe  = "/api/remote/desktop/describe"
	opDesktopOpen      = "/api/remote/desktop/open"
	opDesktopClose     = "/api/remote/desktop/close"
	opSSHDescribe      = "/api/remote/ssh/describe"
	opSSHOpen          = "/api/remote/ssh/open"
	opSSHClose         = "/api/remote/ssh/close"

	// Phase 3: Remote Browser Use.
	opBrowserDescribe     = "/api/browser/describe"
	opBrowserOpen         = "/api/browser/open"
	opBrowserExecute      = "/api/browser/execute"
	opBrowserCancel       = "/api/browser/cancel"
	opBrowserEndLease     = "/api/browser/end-lease"
	opBrowserCloseSession = "/api/browser/close-session"

	// Phase 4: Remote Computer Use.
	opComputerDescribe  = "/api/computer/describe"
	opComputerAcquire   = "/api/computer/acquire"
	opComputerCall      = "/api/computer/call"
	opComputerRelease   = "/api/computer/release"
	opComputerInterrupt = "/api/computer/interrupt"

	maxInvokePayloadBytes = 32 << 10
	maxWritePayloadBytes  = (24 << 20) + (64 << 10)
	maxEditPayloadBytes   = 8 << 20
	maxRemotePayloadBytes = 256 << 10
	maxInFlightRequests   = 256
)

type actor struct {
	Subject string `json:"subject"`
	Device  string `json:"deviceId"`
}

type frame struct {
	Frame    string          `json:"frame"`
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Protocol string          `json:"toolProtocol,omitempty"`
	Tools    []string        `json:"tools,omitzero"`
	Target   string          `json:"targetDeviceId,omitempty"`
	Actor    *actor          `json:"actor,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	Code     int             `json:"code,omitempty"`
	Msg      string          `json:"msg,omitempty"`
}

type invocation struct {
	RunID        string          `json:"runId"`
	ToolCallID   string          `json:"toolCallId"`
	WorkspaceID  string          `json:"workspaceId"`
	BindingID    string          `json:"bindingId"`
	Tool         string          `json:"tool"`
	Arguments    json.RawMessage `json:"arguments"`
	IssuedAtUnix int64           `json:"issuedAtUnix,omitempty"`
	TimeoutMS    int64           `json:"timeoutMs,omitempty"`
}

type callRefPayload struct {
	RunID       string `json:"runId"`
	ToolCallID  string `json:"toolCallId"`
	WorkspaceID string `json:"workspaceId"`
}

type sessionIDPayload struct {
	SessionID string `json:"sessionId"`
}

type kickPayload struct {
	SessionID string `json:"sessionId,omitempty"`
	All       bool   `json:"all,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type interruptPayload struct {
	Reason string `json:"reason,omitempty"`
}

// DeviceEntry represents a paired device row returned by Gateway /api/devices.
type DeviceEntry struct {
	DeviceID     string   `json:"deviceId"`
	DeviceName   string   `json:"deviceName"`
	ReportedName string   `json:"reportedName,omitempty"`
	DeviceAlias  string   `json:"deviceAlias,omitempty"`
	Status       string   `json:"status"`
	Source       string   `json:"source,omitempty"`
	ToolProtocol string   `json:"toolProtocol,omitempty"`
	Tools        []string `json:"tools,omitzero"`
	LastSeenAt   int64    `json:"lastSeenAt,omitempty"`
}

func (f frame) fail(code int, kind string) frame {
	return frame{Frame: "error", ID: f.ID, Type: kind, Code: code, Msg: kind}
}

func (f frame) reply(value any) frame {
	data, err := json.Marshal(value)
	if err != nil {
		return f.fail(500, "encode_failed")
	}
	return frame{Frame: "response", ID: f.ID, Type: f.Type, Data: data}
}
