// Package link implements the execution peer of Device Link v1.
package link

import (
	"encoding/json"

	"github.com/linlay/agent-exec-proxy/internal/buildinfo"
)

const (
	ReadProtocol = buildinfo.ReadProtocol
	ExecProtocol = buildinfo.ExecProtocol

	opRegister = "link.register"
	opAgents   = "/api/agents"
	opChats    = "/api/chats"
	opDevices  = "/api/devices"
	opDescribe = "/api/tools/describe"
	opInvoke   = "/api/tools/invoke"
	opCancel   = "/api/tools/cancel"
	opStatus   = "/api/tools/status"

	maxInvokePayloadBytes = 32 << 10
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
	Target   string          `json:"targetDeviceId,omitempty"`
	Actor    *actor          `json:"actor,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	Code     int             `json:"code,omitempty"`
	Msg      string          `json:"msg,omitempty"`
}

type invocation struct {
	RunID       string          `json:"runId"`
	ToolCallID  string          `json:"toolCallId"`
	WorkspaceID string          `json:"workspaceId"`
	BindingID   string          `json:"bindingId"`
	Tool        string          `json:"tool"`
	Arguments   json.RawMessage `json:"arguments"`
	TimeoutMS   int64           `json:"timeoutMs,omitempty"`
}

type callRefPayload struct {
	RunID       string `json:"runId"`
	ToolCallID  string `json:"toolCallId"`
	WorkspaceID string `json:"workspaceId"`
}

// DeviceEntry represents a paired device row returned by Gateway /api/devices.
type DeviceEntry struct {
	DeviceID     string `json:"deviceId"`
	DeviceName   string `json:"deviceName"`
	ReportedName string `json:"reportedName,omitempty"`
	DeviceAlias  string `json:"deviceAlias,omitempty"`
	Status       string `json:"status"`
	Source       string `json:"source,omitempty"`
	ToolProtocol string `json:"toolProtocol,omitempty"`
	LastSeenAt   int64  `json:"lastSeenAt,omitempty"`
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
