package link

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
)

type staticTokens struct {
	token   string
	subject string
	ch      chan struct{}
}

func (s *staticTokens) CurrentToken() (string, string, bool) { return s.token, s.subject, true }
func (s *staticTokens) Changes() <-chan struct{}             { return s.ch }

func sampleConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		GatewayURL:     "https://gateway.example.com",
		DeviceName:     "开发机 B",
		AllowedDevices: []string{"1a"},
		StateDir:       t.TempDir(),
		Auth: config.AuthConfig{
			Issuer:             "https://www.zenmind.cc",
			ClientID:           "zenmind-exec-proxy",
			DeviceAuthorizeURL: "https://www.zenmind.cc/oauth2/device_authorization",
			TokenURL:           "https://www.zenmind.cc/oauth2/token",
			JWKSURL:            "https://www.zenmind.cc/.well-known/jwks.json",
			UserInfoURL:        "https://www.zenmind.cc/api/userinfo",
			Scope:              config.DefaultScope,
		},
		Workspace: config.WorkspaceConfig{
			ID:   "demo",
			Root: t.TempDir(),
		},
	}
}

func encode(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Drive old gateway, read-only gateway, and reconnect over a real TLS socket.
func TestLinkSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	connections := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/link/v1" || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		connections <- conn
	}))
	defer server.Close()

	cfg := sampleConfig(t)
	cfg.GatewayURL = server.URL
	put(t, filepath.Join(cfg.Workspace.Root, "hello.txt"), []byte("hello\n"))
	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	tokens := &staticTokens{token: "test-token", subject: "account-subject", ch: make(chan struct{})}
	client := NewClient(cfg, root, tokens, nil, nil, ClientOptions{HTTPClient: server.Client()})

	var previousID, oldBinding string
	for turn, capAck := range []string{"", ReadProtocol, ReadProtocol} {
		done := make(chan error, 1)
		go func() { done <- client.Connect(ctx) }()
		var conn *websocket.Conn
		select {
		case conn = <-connections:
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		defer conn.CloseNow()

		read := func() frame {
			t.Helper()
			var f frame
			if err := wsjson.Read(ctx, conn, &f); err != nil {
				t.Fatal(err)
			}
			return f
		}
		send := func(f frame) {
			t.Helper()
			if err := wsjson.Write(ctx, conn, f); err != nil {
				t.Fatal(err)
			}
		}

		first := read()
		var payload map[string]string
		wantDevice := ""
		if turn > 0 {
			wantDevice = "2b"
		}
		if first.Frame != "request" || first.Type != opRegister || first.Protocol != ReadProtocol || first.ID == "" || first.ID == previousID ||
			json.Unmarshal(first.Payload, &payload) != nil || !reflect.DeepEqual(payload, map[string]string{"deviceName": cfg.DeviceName, "deviceId": wantDevice}) {
			t.Fatal("unexpected registration", first, payload)
		}
		previousID = first.ID
		send(first.reply(map[string]string{"deviceId": "2b", "subject": "account-subject", "fileSession": "unused", "toolProtocol": capAck}))

		exchange := func(op, device string, params any) frame {
			t.Helper()
			req := frame{Frame: "request", Type: op, ID: "req-" + op, Actor: &actor{"account-subject", device}}
			if params != nil {
				req.Payload = encode(t, params)
			}
			send(req)
			resp := read()
			if resp.ID != req.ID || (resp.Frame == "response" && resp.Type != op) {
				t.Fatal("invalid correlation", resp)
			}
			return resp
		}

		for _, op := range []string{opAgents, opChats} {
			f := exchange(op, "2b", nil)
			if f.Frame != "response" || string(f.Data) != "[]" {
				t.Fatal(f)
			}
		}

		desc := exchange(opDescribe, "1a", struct{}{})
		if capAck == "" {
			if desc.Code != 403 || desc.Type != "device_tools_unavailable" {
				t.Fatal(desc)
			}
		} else {
			var data struct {
				ToolProtocol, WorkspaceID, BindingID string
				Tools                                []string
			}
			if json.Unmarshal(desc.Data, &data) != nil || data.ToolProtocol != ReadProtocol || data.WorkspaceID != "demo" || data.BindingID == "" || data.BindingID == oldBinding ||
				!reflect.DeepEqual(data.Tools, []string{"file_read"}) {
				t.Fatal("bad description", string(desc.Data))
			}
			call := invocation{RunID: "run-42", ToolCallID: "call-7", Tool: "file_read", WorkspaceID: "demo", BindingID: oldBinding, Arguments: json.RawMessage(`{"filePath":"@workspace/hello.txt"}`)}
			if f := exchange(opInvoke, "1a", call); f.Type != "binding_changed" || f.Code != 409 {
				t.Fatal("stale binding allowed", f)
			}
			oldBinding = data.BindingID
			call.BindingID = data.BindingID
			got := exchange(opInvoke, "1a", call)
			var result struct {
				ToolCallID, BindingID string
				Result                struct {
					Output   string
					ExitCode int
				}
				FileSnapshot struct {
					Path, SHA256 string
					TotalLines   int
				}
			}
			if got.Frame != "response" || json.Unmarshal(got.Data, &result) != nil || result.ToolCallID != "call-7" || result.BindingID != data.BindingID ||
				result.Result.Output != "hello\n" || result.Result.ExitCode != 0 || result.FileSnapshot.Path != "@workspace/hello.txt" || result.FileSnapshot.TotalLines != 1 ||
				result.FileSnapshot.SHA256 != "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03" {
				t.Fatal("bad result", string(got.Data))
			}
		}
		conn.CloseNow()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestExecProtocolWriteReceiptsAndConcurrentCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	connections := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		connections <- conn
	}))
	defer server.Close()

	cfg := sampleConfig(t)
	cfg.GatewayURL = server.URL
	cfg.Workspace.Write.Enabled = true
	cfg.Workspace.Write.AllowCreateParents = true
	cfg.Exec.Enabled = true
	cfg.Exec.MaxTimeoutSeconds = 10
	cfg.Exec.Sandbox.Policy = config.SandboxPolicyBestEffort
	if runtime.GOOS == "darwin" {
		cfg.Exec.Sandbox.Policy = config.SandboxPolicyRequired
	}

	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	receipts, err := receipt.NewFileStore(cfg.StateDir, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := execrunner.New(cfg.Exec, cfg.Workspace.Root, cfg.StateDir, "")
	caps := capability.NewRegistry()
	caps.Register(capability.NewStaticProvider(capability.Health{Name: "workspace.write", Phase: 1, Enabled: true, Available: true}))
	tokens := &staticTokens{token: "tok", subject: "sub-1", ch: make(chan struct{})}
	client := NewClient(cfg, root, tokens, receipts, runner, ClientOptions{HTTPClient: server.Client(), Capabilities: caps})

	done := make(chan error, 1)
	go func() { done <- client.Connect(ctx) }()
	conn := <-connections
	defer conn.CloseNow()

	var reg frame
	if err := wsjson.Read(ctx, conn, &reg); err != nil {
		t.Fatal(err)
	}
	if reg.Protocol != ExecProtocol {
		t.Fatalf("expected desired %s, got %s", ExecProtocol, reg.Protocol)
	}
	if err := wsjson.Write(ctx, conn, reg.reply(map[string]string{
		"deviceId": "2b", "subject": "sub-1", "toolProtocol": ExecProtocol,
	})); err != nil {
		t.Fatal(err)
	}

	send := func(f frame) {
		t.Helper()
		if err := wsjson.Write(ctx, conn, f); err != nil {
			t.Fatal(err)
		}
	}
	read := func() frame {
		t.Helper()
		var f frame
		if err := wsjson.Read(ctx, conn, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}

	// Describe includes runtime facts and must not leak workspaceRoot.
	send(frame{Frame: "request", Type: opDescribe, ID: "desc-1", Actor: &actor{"sub-1", "1a"}, Payload: json.RawMessage(`{}`)})
	desc := read()
	if desc.Frame != "response" || bytes.Contains(desc.Data, []byte(cfg.Workspace.Root)) {
		t.Fatalf("invalid describe: %s", desc.Data)
	}
	var descData struct {
		ToolProtocol string
		BindingID    string
		Tools        []string
		Runtime      execrunner.RuntimeFacts
	}
	if err := json.Unmarshal(desc.Data, &descData); err != nil || descData.ToolProtocol != ExecProtocol || descData.Runtime.DefaultCWD != "@workspace" {
		t.Fatalf("unexpected describe data: %s (%v)", desc.Data, err)
	}

	// 1. file_write with ifAbsent creates file and persists idempotent receipt.
	writeCall := invocation{
		RunID:       "run-1",
		ToolCallID:  "write-1",
		WorkspaceID: "demo",
		BindingID:   descData.BindingID,
		Tool:        "file_write",
		Arguments:   json.RawMessage(`{"filePath":"@workspace/new/out.txt","content":"hello\n","ifAbsent":true}`),
	}
	send(frame{Frame: "request", Type: opInvoke, ID: "w1", Actor: &actor{"sub-1", "1a"}, Payload: encode(t, writeCall)})
	wResp := read()
	if wResp.Frame != "response" || !bytes.Contains(wResp.Data, []byte(`"created":true`)) {
		t.Fatalf("write failed: %+v %s", wResp, wResp.Data)
	}

	// Replay with identical args returns persisted receipt instead of file_already_exists.
	send(frame{Frame: "request", Type: opInvoke, ID: "w1-dup", Actor: &actor{"sub-1", "1a"}, Payload: encode(t, writeCall)})
	wDup := read()
	if wDup.Frame != "response" || string(wDup.Data) != string(wResp.Data) {
		t.Fatalf("idempotent replay mismatch: %s vs %s", wDup.Data, wResp.Data)
	}

	// Replay with different args returns 409 receipt_conflict.
	conflictCall := writeCall
	conflictCall.Arguments = json.RawMessage(`{"filePath":"@workspace/new/out.txt","content":"other\n","ifAbsent":true}`)
	send(frame{Frame: "request", Type: opInvoke, ID: "w1-conflict", Actor: &actor{"sub-1", "1a"}, Payload: encode(t, conflictCall)})
	wConf := read()
	if wConf.Frame != "error" || wConf.Code != 409 || wConf.Type != "receipt_conflict" {
		t.Fatalf("expected 409 receipt_conflict, got %+v", wConf)
	}

	// 2. Concurrent foreground bash + /api/tools/cancel + /api/tools/status!
	sleepCmd := `{"command":"sleep 10"}`
	if runtime.GOOS == "windows" {
		sleepCmd = `{"command":"Start-Sleep -Seconds 10"}`
	}
	bashCall := invocation{
		RunID:       "run-1",
		ToolCallID:  "bash-1",
		WorkspaceID: "demo",
		BindingID:   descData.BindingID,
		Tool:        "bash",
		Arguments:   json.RawMessage(sleepCmd),
	}
	send(frame{Frame: "request", Type: opInvoke, ID: "b1", Actor: &actor{"sub-1", "1a"}, Payload: encode(t, bashCall)})
	time.Sleep(150 * time.Millisecond)
	send(frame{
		Frame:   "request",
		Type:    opCancel,
		ID:      "c1",
		Actor:   &actor{"sub-1", "1a"},
		Payload: encode(t, callRefPayload{RunID: "run-1", ToolCallID: "bash-1", WorkspaceID: "demo"}),
	})

	gotFrames := map[string]frame{}
	for len(gotFrames) < 2 {
		f := read()
		gotFrames[f.ID] = f
	}
	if gotFrames["c1"].Frame != "response" || !bytes.Contains(gotFrames["c1"].Data, []byte(`"cancelling"`)) {
		t.Fatalf("expected cancelling response, got %+v %s", gotFrames["c1"], gotFrames["c1"].Data)
	}
	if gotFrames["b1"].Frame != "response" || !bytes.Contains(gotFrames["b1"].Data, []byte(`"exec_cancelled"`)) {
		t.Fatalf("expected exec_cancelled bash response, got %+v %s", gotFrames["b1"], gotFrames["b1"].Data)
	}

	send(frame{
		Frame:   "request",
		Type:    opStatus,
		ID:      "s1",
		Actor:   &actor{"sub-1", "1a"},
		Payload: encode(t, callRefPayload{RunID: "run-1", ToolCallID: "bash-1", WorkspaceID: "demo"}),
	})
	st := read()
	if st.Frame != "response" || !bytes.Contains(st.Data, []byte(`"status":"cancelled"`)) {
		t.Fatalf("expected status=cancelled, got %+v %s", st, st.Data)
	}

	conn.CloseNow()
	<-done
}

func TestRejectUntrustedRequestsAndReadDowngrade(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Workspace.Write.Enabled = true
	// Session negotiated only workspace-read-v1 -> must reject file_write, bash, cancel, status!
	s := newSession(cfg, "account-subject", "2b", "binding-1", ReadProtocol, nil, nil, nil, nil)
	base := invocation{RunID: "run-42", ToolCallID: "call-7", WorkspaceID: "demo", BindingID: "binding-1", Tool: "file_read", Arguments: json.RawMessage(`{"filePath":"hello.txt"}`)}

	for _, tc := range []struct {
		edit func(*frame, *invocation)
		want string
	}{
		{func(f *frame, _ *invocation) { f.Actor = nil }, "forbidden"},
		{func(f *frame, _ *invocation) { f.Actor.Subject = "other" }, "forbidden"},
		{func(f *frame, _ *invocation) { f.Actor.Device = "3c" }, "forbidden"},
		{func(f *frame, _ *invocation) { f.Actor.Device = "2b" }, "self_target_forbidden"},
		{func(f *frame, _ *invocation) { f.Target = "4d" }, "forbidden"},
		{func(f *frame, _ *invocation) { f.Type = "/api/query" }, "operation_forbidden"},
		{func(f *frame, _ *invocation) { f.Type = opCancel }, "operation_forbidden"},
		{func(f *frame, _ *invocation) { f.Type = opStatus }, "operation_forbidden"},
		{func(_ *frame, c *invocation) { c.Tool = "bash" }, "tool_unsupported"},
		{func(_ *frame, c *invocation) { c.Tool = "file_write" }, "tool_unsupported"},
		{func(_ *frame, c *invocation) { c.WorkspaceID = "elsewhere" }, "binding_changed"},
		{func(_ *frame, c *invocation) { c.ToolCallID = "" }, "invalid_request"},
		{func(_ *frame, c *invocation) {
			c.Arguments = json.RawMessage(`{"filePath":"hello.txt","workspaceRoot":"@root"}`)
		}, "invalid_arguments"},
	} {
		f := frame{Frame: "request", ID: "a-17", Type: opInvoke, Actor: &actor{"account-subject", "1a"}}
		call := base
		tc.edit(&f, &call)
		f.Payload = encode(t, call)
		got := s.handle(t.Context(), f)
		if got.Frame != "error" || got.ID != f.ID || got.Type != tc.want || len(got.Data) != 0 {
			t.Errorf("want %s, got %+v", tc.want, got)
		}
	}
}

func TestFetchDevices(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		var reg frame
		if err := wsjson.Read(r.Context(), conn, &reg); err != nil {
			return
		}
		_ = wsjson.Write(r.Context(), conn, reg.reply(map[string]string{
			"deviceId": "2b", "subject": "sub-1", "toolProtocol": ReadProtocol,
		}))
		var req frame
		if err := wsjson.Read(r.Context(), conn, &req); err != nil {
			return
		}
		_ = wsjson.Write(r.Context(), conn, req.reply([]DeviceEntry{
			{DeviceID: "1a", DeviceName: "MacBook Pro", Status: "online"},
			{DeviceID: "2b", DeviceName: "开发机 B", Status: "online", ToolProtocol: ReadProtocol},
		}))
	}))
	defer server.Close()

	cfg := sampleConfig(t)
	cfg.GatewayURL = server.URL
	tokens := &staticTokens{token: "tok", subject: "sub-1", ch: make(chan struct{})}
	rows, selfID, err := FetchDevices(ctx, cfg, tokens, server.Client())
	if err != nil || selfID != "2b" || len(rows) != 2 || rows[0].DeviceID != "1a" {
		t.Fatalf("unexpected FetchDevices result: rows=%+v self=%q err=%v", rows, selfID, err)
	}
}
