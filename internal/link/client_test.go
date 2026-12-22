package link

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/desktop"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/remotebrowser"
	"github.com/linlay/agent-exec-proxy/internal/remotecomputer"
	"github.com/linlay/agent-exec-proxy/internal/remotessh"
	"github.com/linlay/agent-exec-proxy/internal/telemetry"
	"github.com/linlay/agent-exec-proxy/internal/transfer"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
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

// Drive a read-only gateway and reconnect over a real TLS socket.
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
	for turn := range 2 {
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
		send(first.reply(map[string]string{"deviceId": "2b", "subject": "account-subject", "toolProtocol": ReadProtocol}))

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

		desc := exchange(opDescribe, "1a", struct{}{})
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
		IssuedAtUnix: time.Now().Unix(),
		RunID:        "run-1",
		ToolCallID:   "write-1",
		WorkspaceID:  "demo",
		BindingID:    descData.BindingID,
		Tool:         "file_write",
		Arguments:    json.RawMessage(`{"filePath":"@workspace/new/out.txt","content":"hello\n","ifAbsent":true}`),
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
		IssuedAtUnix: time.Now().Unix(),
		RunID:        "run-1",
		ToolCallID:   "bash-1",
		WorkspaceID:  "demo",
		BindingID:    descData.BindingID,
		Tool:         "bash",
		Arguments:    json.RawMessage(sleepCmd),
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

func TestRejectUntrustedRequestsAndReadOnlyWrites(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Workspace.Write.Enabled = true
	// Session negotiated only workspace-read-v1 -> must reject file_write, bash, cancel, status, and v2 remote ops!
	s := newSession(cfg, "account-subject", "2b", "binding-1", ReadProtocol, nil, nil, nil, nil, nil)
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
		{func(f *frame, _ *invocation) { f.Type = opDeviceStatus }, "operation_forbidden"},
		{func(f *frame, _ *invocation) { f.Type = opDesktopOpen }, "operation_forbidden"},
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

type fakeLinkBrowserWorker struct {
	png []byte
}

func (f *fakeLinkBrowserWorker) OpenSession(_ context.Context, req remotebrowser.OpenRequest) (remotebrowser.Connection, error) {
	return remotebrowser.Connection{
		Protocol:   remotebrowser.ProtocolVersion,
		ResourceID: "res-" + req.Session.ID,
		Generation: "gen-1",
		Operations: []string{"open", "screenshot"},
	}, nil
}

func (f *fakeLinkBrowserWorker) Execute(_ context.Context, req remotebrowser.Request) (remotebrowser.Result, error) {
	return remotebrowser.Result{
		RequestID:  req.ID,
		LeaseID:    req.Lease.ID,
		Generation: "gen-1",
		Action:     remotebrowser.Action{Outcome: remotebrowser.OutcomeComplete},
		RawPNG:     f.png,
	}, nil
}

func (f *fakeLinkBrowserWorker) Cancel(_ context.Context, _ remotebrowser.CancelRequest) (bool, error) {
	return true, nil
}
func (f *fakeLinkBrowserWorker) EndLease(_ context.Context, _ remotebrowser.EndLeaseRequest) (bool, error) {
	return true, nil
}
func (f *fakeLinkBrowserWorker) CloseSession(_ context.Context, _ string) error { return nil }
func (f *fakeLinkBrowserWorker) Close() error                                   { return nil }

type fakeLinkComputerDriver struct{}

func (fakeLinkComputerDriver) Probe() remotecomputer.DriverProbe {
	return remotecomputer.DriverProbe{OS: runtime.GOOS, AccessibilityBackend: "test", CaptureBackend: "test", DriverAttached: true}
}
func (fakeLinkComputerDriver) ListApps(_ context.Context) ([]remotecomputer.AppInfo, error) {
	return []remotecomputer.AppInfo{
		{App: "Notes", Active: true},
		{App: "1Password", Active: false},
	}, nil
}
func (fakeLinkComputerDriver) GetAppState(_ context.Context, app string, _, _ bool, _ string) (remotecomputer.AppStateOutput, error) {
	return remotecomputer.AppStateOutput{App: app, Tree: json.RawMessage(`{"root":true}`)}, nil
}
func (fakeLinkComputerDriver) Query(_ context.Context, _, _, _ string, _ bool, _ int) (json.RawMessage, error) {
	return json.RawMessage(`[]`), nil
}
func (fakeLinkComputerDriver) ExecuteStep(_ context.Context, _ string, _ remotecomputer.StepCall) error {
	return nil
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRemoteV2ProtocolEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// Fake local loopback RFB server.
	rfbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer rfbLn.Close()
	go func() {
		for {
			c, err := rfbLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}(c)
		}
	}()

	var mu sync.Mutex
	var downloadedBytes []byte
	var uploadedShot []byte
	connections := make(chan *websocket.Conn, 2)
	desktopTickets := make(chan *websocket.Conn, 1)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/link/v1":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			connections <- conn
		case "/tickets/upload-1":
			_, _ = w.Write([]byte("dragged-in-payload"))
		case "/tickets/download-1":
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			downloadedBytes = data
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "/tickets/shot-1":
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			uploadedShot = data
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "/tickets/desktop-1":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			desktopTickets <- conn
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := sampleConfig(t)
	cfg.GatewayURL = server.URL
	cfg.Remote.Telemetry.Enabled = true
	cfg.Remote.FileTransfer.UploadEnabled = true
	cfg.Remote.FileTransfer.DownloadEnabled = true
	cfg.Remote.FileTransfer.Scope = config.TransferScopeWorkspaceOnly
	cfg.Remote.Desktop.ViewEnabled = true
	cfg.Remote.Desktop.ControlEnabled = true
	cfg.Remote.Desktop.RFBAddress = rfbLn.Addr().String()
	cfg.Remote.Browser.Enabled = true
	cfg.Remote.ComputerUse.Enabled = true

	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	grants := consent.NewGrantStore(cfg.StateDir, nil)
	audit := consent.NewAuditLogger(cfg.StateDir, nil)
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{RequireExplicitGrant: true})
	tel := telemetry.NewCollector(cfg.Workspace.ID, cfg.Workspace.Root)
	xfer := transfer.NewManager(cfg.GatewayURL, cfg.Remote.FileTransfer, cfg.Workspace.Root, ctrl, server.Client())
	computerHost := remotecomputer.NewHost(cfg.GatewayURL, cfg.Remote.ComputerUse, ctrl, server.Client(), fakeLinkComputerDriver{})
	desk := desktop.NewManager(cfg.GatewayURL, cfg.Remote.Desktop, ctrl, server.Client(), func(reason string) {
		computerHost.HumanInterrupt(reason)
	})
	sshMgr := remotessh.NewManager(cfg.GatewayURL, cfg.Remote.SSH, ctrl, server.Client())
	pngData := makeTestPNG(t)
	browserHost := remotebrowser.NewHost(cfg.GatewayURL, cfg.Remote.Browser, ctrl, server.Client(), &fakeLinkBrowserWorker{png: pngData})

	remoteSvc := &RemoteServices{
		Consent:   ctrl,
		Telemetry: tel,
		Transfer:  xfer,
		Desktop:   desk,
		SSH:       sshMgr,
		Browser:   browserHost,
		Computer:  computerHost,
	}

	tokens := &staticTokens{token: "tok", subject: "sub-1", ch: make(chan struct{})}
	client := NewClient(cfg, root, tokens, nil, nil, ClientOptions{
		HTTPClient: server.Client(),
		Remote:     remoteSvc,
	})

	// Turn 1: Full workspace-remote-v2 negotiation.
	done := make(chan error, 1)
	go func() { done <- client.Connect(ctx) }()
	conn := <-connections
	defer conn.CloseNow()

	var reg frame
	if err := wsjson.Read(ctx, conn, &reg); err != nil {
		t.Fatal(err)
	}
	if reg.Protocol != RemoteProtocol {
		t.Fatalf("expected desired %s, got %s", RemoteProtocol, reg.Protocol)
	}
	if err := wsjson.Write(ctx, conn, reg.reply(map[string]string{
		"deviceId": "2b", "subject": "sub-1", "toolProtocol": RemoteProtocol,
	})); err != nil {
		t.Fatal(err)
	}

	rpc := func(op string, payload any) frame {
		t.Helper()
		f := frame{Frame: "request", Type: op, ID: "id-" + op + "-" + time.Now().Format("150405.000000"), Actor: &actor{"sub-1", "1a"}}
		if payload != nil {
			f.Payload = encode(t, payload)
		}
		if err := wsjson.Write(ctx, conn, f); err != nil {
			t.Fatal(err)
		}
		var resp frame
		if err := wsjson.Read(ctx, conn, &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Describe must expose v2 & remote summaries without leaking host paths.
	desc := rpc(opDescribe, struct{}{})
	if desc.Frame != "response" || bytes.Contains(desc.Data, []byte(cfg.Workspace.Root)) || bytes.Contains(desc.Data, []byte(cfg.StateDir)) {
		t.Fatalf("unsafe describe: %s", desc.Data)
	}
	if !bytes.Contains(desc.Data, []byte(RemoteProtocol)) {
		t.Fatalf("missing remote protocol in describe: %s", desc.Data)
	}

	// 2. Telemetry /api/device/status works.
	statusResp := rpc(opDeviceStatus, struct{}{})
	if statusResp.Frame != "response" || !bytes.Contains(statusResp.Data, []byte(`"workspaceId":"demo"`)) {
		t.Fatalf("unexpected device status: %+v %s", statusResp, statusResp.Data)
	}

	// 3. Transfer upload fails before grant (403 consent_required), succeeds after grant.
	upReq := transfer.UploadRequest{
		TargetPath:    "drop/hello.txt",
		TicketURL:     server.URL + "/tickets/upload-1",
		CreateParents: true,
	}
	deniedUp := rpc(opTransferUpload, upReq)
	if deniedUp.Frame != "error" || deniedUp.Code != 403 || deniedUp.Type != "consent_required" {
		t.Fatalf("expected 403 consent_required, got %+v", deniedUp)
	}
	if _, err := grants.Add(consent.Grant{Kind: consent.KindTransfer, DeviceID: "1a", Mode: "both"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	okUp := rpc(opTransferUpload, upReq)
	if okUp.Frame != "response" || !bytes.Contains(okUp.Data, []byte(`"bytesWritten":18`)) {
		t.Fatalf("upload failed: %+v %s", okUp, okUp.Data)
	}
	listResp := rpc(opTransferList, transfer.ListRequest{Path: "drop"})
	if listResp.Frame != "response" || !bytes.Contains(listResp.Data, []byte(`"hello.txt"`)) {
		t.Fatalf("list failed: %+v %s", listResp, listResp.Data)
	}
	dlResp := rpc(opTransferDownload, transfer.DownloadRequest{Path: "drop/hello.txt", TicketURL: server.URL + "/tickets/download-1"})
	if dlResp.Frame != "response" {
		t.Fatalf("download failed: %+v", dlResp)
	}
	mu.Lock()
	gotDL := string(downloadedBytes)
	mu.Unlock()
	if gotDL != "dragged-in-payload" {
		t.Fatalf("unexpected downloaded payload: %q", gotDL)
	}

	// 4. Phase 3 Remote Browser: open -> execute with PNG screenshot upload -> end-lease -> close.
	if _, err := grants.Add(consent.Grant{Kind: consent.KindBrowser, DeviceID: "1a", Mode: "headless"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	bSess := remotebrowser.Session{ID: "bs-1", InstanceID: "inst-1", Subject: "sub-1", ChatID: "chat-1", Backend: remotebrowser.BackendHeadless}
	openB := rpc(opBrowserOpen, remotebrowser.OpenRequest{Session: bSess, RunID: "run-1", LeaseID: "lease-1"})
	if openB.Frame != "response" {
		t.Fatalf("browser open failed: %+v", openB)
	}
	var openBRes remotebrowser.OpenResult
	if err := json.Unmarshal(openB.Data, &openBRes); err != nil {
		t.Fatal(err)
	}
	execB := rpc(opBrowserExecute, remotebrowser.Request{
		ID:                  "breq-1",
		Lease:               openBRes.Lease,
		Command:             remotebrowser.Command{Operation: "screenshot"},
		TimeoutMS:           5000,
		ScreenshotTicketURL: server.URL + "/tickets/shot-1",
	})
	if execB.Frame != "response" || !bytes.Contains(execB.Data, []byte(`"width":4`)) {
		t.Fatalf("browser execute failed: %+v %s", execB, execB.Data)
	}
	mu.Lock()
	shotLen := len(uploadedShot)
	mu.Unlock()
	if shotLen != len(pngData) {
		t.Fatalf("expected uploaded screenshot %d bytes, got %d", len(pngData), shotLen)
	}
	endB := rpc(opBrowserEndLease, remotebrowser.EndLeaseRequest{SessionID: "bs-1", ExpectedLeaseID: "lease-1"})
	if endB.Frame != "response" || !bytes.Contains(endB.Data, []byte(`"drained":true`)) {
		t.Fatalf("browser end-lease failed: %+v %s", endB, endB.Data)
	}
	closeB := rpc(opBrowserCloseSession, remotebrowser.CloseSessionRequest{SessionID: "bs-1"})
	if closeB.Frame != "response" {
		t.Fatalf("browser close failed: %+v", closeB)
	}

	// 5. Phase 4 Computer Use + Phase 2 Desktop Control Human-Wins preemption!
	if _, err := grants.Add(consent.Grant{Kind: consent.KindComputer, DeviceID: "1a", Mode: "computer_use"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := grants.Add(consent.Grant{Kind: consent.KindDesktop, DeviceID: "1a", Mode: "control"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	badAcq := rpc(opComputerAcquire, remotecomputer.AcquireRequest{RunID: "run-cu", ChatID: "chat-1", CallerKind: "automation"})
	if badAcq.Frame != "error" || badAcq.Code != 403 || badAcq.Type != "main_run_only" {
		t.Fatalf("expected 403 main_run_only, got %+v", badAcq)
	}
	acq := rpc(opComputerAcquire, remotecomputer.AcquireRequest{RunID: "run-cu", ChatID: "chat-1", CallerKind: remotecomputer.CallerKindUserMainRun})
	if acq.Frame != "response" {
		t.Fatalf("computer acquire failed: %+v", acq)
	}
	var acqRes remotecomputer.AcquireResult
	if err := json.Unmarshal(acq.Data, &acqRes); err != nil {
		t.Fatal(err)
	}
	listApps := rpc(opComputerCall, remotecomputer.CallRequest{
		LeaseID: acqRes.LeaseID, RunID: "run-cu", CallerKind: remotecomputer.CallerKindUserMainRun, Tool: "list_apps",
	})
	if listApps.Frame != "response" || !bytes.Contains(listApps.Data, []byte(`"Notes"`)) || bytes.Contains(listApps.Data, []byte(`1Password`)) {
		t.Fatalf("unexpected list_apps output: %s", listApps.Data)
	}

	// Opening remote human desktop control must immediately preempt the Computer Use lease!
	deskTicketURL := "wss" + server.URL[len("https"):] + "/tickets/desktop-1"
	openDesk := rpc(opDesktopOpen, desktop.OpenRequest{TicketURL: deskTicketURL, Mode: "control"})
	if openDesk.Frame != "response" {
		t.Fatalf("desktop open failed: %+v", openDesk)
	}
	deskWS := <-desktopTickets
	defer deskWS.CloseNow()

	// Next computer call fails because Human-Wins preempted the lease.
	afterPreempt := rpc(opComputerCall, remotecomputer.CallRequest{
		LeaseID: acqRes.LeaseID, RunID: "run-cu", CallerKind: remotecomputer.CallerKindUserMainRun, Tool: "list_apps",
	})
	if afterPreempt.Frame != "response" || !bytes.Contains(afterPreempt.Data, []byte(`"computer_lease_mismatch"`)) {
		t.Fatalf("expected preempted computer call, got %+v %s", afterPreempt, afterPreempt.Data)
	}

	// Active sessions + kill-switch kick.
	sessResp := rpc(opRemoteSessions, struct{}{})
	if sessResp.Frame != "response" || !bytes.Contains(sessResp.Data, []byte(`"kind":"desktop"`)) {
		t.Fatalf("expected active desktop session, got %s", sessResp.Data)
	}
	kickResp := rpc(opRemoteKick, kickPayload{All: true, Reason: "test_kill_switch"})
	if kickResp.Frame != "response" || !bytes.Contains(kickResp.Data, []byte(`"kicked":1`)) {
		t.Fatalf("expected kicked=1, got %+v %s", kickResp, kickResp.Data)
	}

	if reopened := rpc(opBrowserOpen, remotebrowser.OpenRequest{Session: bSess, RunID: "run-2", LeaseID: "lease-2"}); reopened.Frame != "response" {
		t.Fatal("reopen failed", reopened.Type)
	}
	conn.CloseNow()
	<-done
	for deadline := time.Now().Add(2 * time.Second); len(ctrl.ActiveSessions()) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("browser session survived link disconnect")
		}
		time.Sleep(time.Millisecond)
	}

	// Reject an acknowledgement for a different protocol.
	done2 := make(chan error, 1)
	go func() { done2 <- client.Connect(ctx) }()
	conn2 := <-connections
	defer conn2.CloseNow()

	var reg2 frame
	if err := wsjson.Read(ctx, conn2, &reg2); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(ctx, conn2, reg2.reply(map[string]string{
		"deviceId": "2b", "subject": "sub-1", "toolProtocol": ExecProtocol,
	})); err != nil {
		t.Fatal(err)
	}
	if err := <-done2; err == nil {
		t.Fatal("accepted mismatched protocol")
	}
}

func TestWritePayloadLimits(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Workspace.Write.Enabled = true
	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	store, err := receipt.NewFileStore(cfg.StateDir, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(cfg, "sub", "2b", "binding", ExecProtocol, root, store, nil, nil, nil)
	if s.pathMutex("@workspace/Dir/File") != s.pathMutex("dir/file") {
		t.Fatal("path aliases must serialize")
	}
	call := invocation{RunID: "run", ToolCallID: "write", WorkspaceID: "demo", BindingID: "binding", Tool: "file_write"}
	send := func() frame {
		return s.handle(t.Context(), frame{Frame: "request", Type: opInvoke, ID: "1", Actor: &actor{"sub", "1a"}, Payload: encode(t, call)})
	}
	args := workspace.WriteArgs{FilePath: "out.txt", IfAbsent: true, Content: "first"}
	call.Arguments = encode(t, args)
	if r := send(); r.Type != "invalid_request" {
		t.Fatalf("missing issue time: %v", r)
	}
	call.IssuedAtUnix = time.Now().Unix()
	args.Content = strings.Repeat("\n", config.DefaultWriteMaxFileBytes)
	call.Arguments = encode(t, args)
	if r := send(); r.Frame != "response" || !bytes.Contains(r.Data, []byte("\"created\":true")) {
		t.Fatalf("full size write: %v %s", r.Type, r.Data)
	}
	if data, err := root.ReadFile("out.txt"); err != nil || string(data) != args.Content {
		t.Fatalf("write content mismatch: %d, %v", len(data), err)
	}
	call.ToolCallID = "too-large"
	args.Content += "x"
	call.Arguments = encode(t, args)
	if r := send(); !bytes.Contains(r.Data, []byte("file_too_large")) {
		t.Fatalf("decoded size: %v %s", r.Type, r.Data)
	}
	for _, tool := range []string{"file_read", "bash"} {
		call.Tool = tool
		call.Arguments = encode(t, map[string]string{"command": strings.Repeat("x", maxInvokePayloadBytes)})
		if r := send(); r.Code != 413 {
			t.Fatalf("oversize %s: %v", tool, r.Type)
		}
	}
	s.cfg.Workspace.Write.MaxFileBytes = 4096
	call.Tool = "file_write"
	args.Content = strings.Repeat("<", 20000)
	call.Arguments = encode(t, args)
	if r := send(); r.Code != 413 {
		t.Fatalf("oversize envelope: %v", r.Type)
	}
}
