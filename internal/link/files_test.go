package link

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

func TestToolRegistrationIntersection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ack, expected []string
	}{
		{"legacy", nil, []string{"file_read", "file_write"}},
		{"empty", []string{}, []string{}},
		{"subset", []string{"file_edit", "bash", "file_delete"}, []string{"file_edit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := sampleConfig(t)
			cfg.Workspace.Edit.Enabled = true
			cfg.Workspace.Write.Enabled = true
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				var req frame
				if err := wsjson.Read(r.Context(), conn, &req); err != nil {
					t.Error(err)
					return
				}
				if req.Protocol != ExecProtocol || !slices.Equal(req.Tools, []string{"file_read", "file_write", "file_edit"}) ||
					bytes.Contains(req.Payload, []byte("tools")) {
					t.Error("bad registration", req)
				}
				ack := map[string]any{"subject": "owner", "deviceId": "2b", "toolProtocol": ExecProtocol}
				if tc.ack != nil {
					ack["tools"] = tc.ack
				}
				if err := wsjson.Write(r.Context(), conn, req.reply(ack)); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			cfg.GatewayURL = server.URL
			client := NewClient(cfg, nil, nil, nil, nil, ClientOptions{HTTPClient: server.Client()})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, err := client.dial(ctx, "token")
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			s, err := client.register(ctx, conn, "owner")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.enabledTools(), tc.expected) || s.enabledTools() == nil {
				t.Fatalf("wrong tools %v", s.enabledTools())
			}
			for _, name := range []string{"file_read", "file_glob", "file_grep", "file_write", "file_edit", "bash", "file_delete"} {
				if slices.Contains(tc.expected, name) {
					continue
				}
				call := invocation{Tool: name, RunID: "r", ToolCallID: "t", WorkspaceID: "demo", BindingID: s.binding, Arguments: json.RawMessage("{}")}
				for _, op := range []string{opPreview, opInvoke} {
					if res := toolRequest(t, s, op, call); res.Type != "tool_unsupported" {
						t.Fatalf("allowed %s %s", op, name)
					}
				}
			}
			if tc.ack == nil {
				call := invocation{Tool: "file_write", RunID: "r", ToolCallID: "t", WorkspaceID: "demo", BindingID: s.binding, Arguments: json.RawMessage("{}")}
				if res := toolRequest(t, s, opPreview, call); res.Type != "tool_unsupported" {
					t.Fatal("legacy preview enabled")
				}
			}
		})
	}
}

func toolRequest(t *testing.T, s *session, op string, payload any) frame {
	t.Helper()
	return s.handle(t.Context(), frame{Frame: "request", Type: op, ID: "id", Actor: &actor{"owner", "1a"}, Target: "2b", Payload: encode(t, payload)})
}

func testFileSession(t *testing.T, cfg config.Config, protocol string) *session {
	t.Helper()
	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	store, err := receipt.NewFileStore(cfg.StateDir, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(cfg, "owner", "2b", "binding", protocol, root, store, nil, nil, nil)
	s.acceptTools(s.offeredTools())
	return s
}

func TestFileToolPolicies(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Workspace.Read.Enabled = new(false)
	cfg.Workspace.Search.Enabled = true
	cfg.Workspace.Search.RipgrepPath = cfg.StateDir + "/missing"
	if !cfg.WantsExecProtocol() {
		t.Fatal("search-only must request exec protocol")
	}
	s := testFileSession(t, cfg, ExecProtocol)
	if len(s.enabledTools()) != 0 || !bytes.Contains(encode(t, frame{Tools: s.offeredTools()}), []byte(`"tools":[]`)) {
		t.Fatal("must explicitly offer empty list")
	}
	cfg.Workspace.Edit.Enabled = true
	cfg.Workspace.Search.Enabled = false
	if !cfg.WantsExecProtocol() {
		t.Fatal("edit-only must request exec protocol")
	}
	s = testFileSession(t, cfg, ExecProtocol)
	if !slices.Equal(s.enabledTools(), []string{"file_edit"}) {
		t.Fatal(s.enabledTools())
	}
	cfg.Workspace.Read.Enabled = new(true)
	s = testFileSession(t, cfg, ReadProtocol)
	if !slices.Equal(s.enabledTools(), []string{"file_read"}) {
		t.Fatal(s.enabledTools())
	}
	cfg.Exec.Enabled = true
	cfg.Exec.Sandbox.Policy = config.SandboxPolicyOff
	runner := execrunner.New(cfg.Exec, cfg.Workspace.Root, cfg.StateDir, "")
	s = newSession(cfg, "owner", "2b", "binding", ExecProtocol, nil, nil, runner, nil, nil)
	s.acceptTools([]string{"bash"})
	if len(s.enabledTools()) != 0 || runner.Facts().Sandbox.FSReadIsolated {
		t.Fatal("unsafe shell negotiated")
	}
}

func TestSearchWire(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep unavailable")
	}
	cfg := sampleConfig(t)
	cfg.Workspace.Read.Enabled = new(false)
	cfg.Workspace.Search.Enabled = true
	s := testFileSession(t, cfg, RemoteProtocol)
	if !slices.Equal(s.enabledTools(), []string{"file_glob", "file_grep"}) {
		t.Fatal(s.enabledTools())
	}
	if err := s.root.WriteFile("file.txt", []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for tool, pattern := range map[string]string{"file_glob": "*.txt", "file_grep": "abc"} {
		call := invocation{Tool: tool, RunID: "r", ToolCallID: tool, WorkspaceID: "demo", BindingID: s.binding, Arguments: encode(t, map[string]string{"pattern": pattern})}
		got := toolRequest(t, s, opInvoke, call)
		if got.Frame != "response" || !bytes.Contains(got.Data, []byte(`"results":["file.txt"]`)) || bytes.Contains(got.Data, []byte("fileSnapshot")) {
			t.Fatal(got.Type, string(got.Data))
		}
		if _, ok, err := s.receipts.Lookup(s.receiptKey("1a", "r", tool)); err != nil || ok {
			t.Fatal("search registered receipt")
		}
		call.Arguments = encode(t, map[string]string{"pattern": strings.Repeat("a", maxInvokePayloadBytes)})
		if res := toolRequest(t, s, opInvoke, call); res.Code != 413 {
			t.Fatal(res.Type)
		}
	}
}

func TestEditWirePreviewAndReceipts(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Workspace.Edit.Enabled = true
	s := testFileSession(t, cfg, ExecProtocol)
	if err := s.root.WriteFile("note", []byte("private\ntarget\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snap := workspace.Read(s.root, workspace.ReadArgs{FilePath: "note"}).Snapshot
	a := workspace.EditArgs{FilePath: snap.Path, OldString: "target", NewString: strings.Repeat("y", 40<<10), ExpectedFile: &workspace.ExpectedFile{Path: snap.Path, SHA256: snap.SHA256}}
	call := invocation{Tool: "file_edit", RunID: "run", ToolCallID: "edit", WorkspaceID: "demo", BindingID: s.binding, Arguments: encode(t, a.Mutation().PreviewArgs)}
	ref := callRefPayload{RunID: "run", ToolCallID: "edit", WorkspaceID: "demo"}
	got := toolRequest(t, s, opPreview, call)
	var pre struct{ Preview workspace.Preview }
	if json.Unmarshal(got.Data, &pre) != nil || pre.Preview.PreviewDigest == "" || pre.Preview.SHA256 != snap.SHA256 || strings.Contains(pre.Preview.Diff, "private") {
		t.Fatal("bad preview", got.Type)
	}
	if res := toolRequest(t, s, opStatus, ref); !bytes.Contains(res.Data, []byte("not_found")) {
		t.Fatal("preview registered a receipt")
	}
	a.PreviewDigest = pre.Preview.PreviewDigest
	a.ReadRanges = []workspace.LineRange{{Start: 2, End: 2}}
	call.Arguments = encode(t, a)
	if got := toolRequest(t, s, opInvoke, call); got.Type != "invalid_request" {
		t.Fatal("missing issue time accepted")
	}
	call.IssuedAtUnix = time.Now().Unix()
	first := toolRequest(t, s, opInvoke, call)
	retry := toolRequest(t, s, opInvoke, call)
	if !bytes.Equal(first.Data, retry.Data) || !bytes.Contains(first.Data, []byte(`"replacements":1`)) ||
		!bytes.Contains(first.Data, []byte(`"newLineCount":1`)) || bytes.Contains(first.Data, []byte("yyyyy")) {
		t.Fatal("bad edit replay", first.Type, string(first.Data))
	}
	if data, err := s.root.ReadFile("note"); err != nil || string(data) != "private\n"+a.NewString+"\n" {
		t.Fatal("bad edited content")
	}
	a.NewString = "different"
	call.Arguments = encode(t, a)
	if r := toolRequest(t, s, opInvoke, call); !bytes.Contains(r.Data, []byte("idempotency_conflict")) {
		t.Fatal("missing idempotency conflict")
	}
	call.ToolCallID = "expired"
	call.IssuedAtUnix = time.Now().Add(-2 * time.Hour).Unix()
	if r := toolRequest(t, s, opInvoke, call); !bytes.Contains(r.Data, []byte("request_expired")) {
		t.Fatal("missing request expiration")
	}
	s.binding = "new"
	if got := toolRequest(t, s, opStatus, ref); !bytes.Contains(got.Data, []byte("completed")) || !bytes.Contains(got.Data, []byte("lineStats")) {
		t.Fatal("missing status after reconnect")
	}
	if got := toolRequest(t, s, opInvoke, call); got.Type != "binding_changed" {
		t.Fatal("old binding allowed")
	}
	if got := toolRequest(t, s, opPreview, call); got.Type != "binding_changed" {
		t.Fatal("old preview binding allowed")
	}
	s.cfg.AllowedDevices = nil
	if got := toolRequest(t, s, opStatus, ref); got.Type != "forbidden" {
		t.Fatal("revoked controller allowed")
	}
}

func TestMutationCancellationWhileQueued(t *testing.T) {
	for _, tool := range []string{"file_write", "file_edit"} {
		cfg := sampleConfig(t)
		cfg.Workspace.Edit.Enabled = true
		cfg.Workspace.Write.Enabled = true
		s := testFileSession(t, cfg, ExecProtocol)
		args := encode(t, workspace.WriteArgs{FilePath: "new", IfAbsent: true, Content: "text"})
		if tool == "file_edit" {
			args = encode(t, workspace.EditArgs{FilePath: "new", IfAbsent: true, NewString: "text"})
		}
		call := invocation{Tool: tool, RunID: "r", ToolCallID: "t", WorkspaceID: "demo", BindingID: s.binding, Arguments: args, IssuedAtUnix: time.Now().Unix()}
		ref := callRefPayload{RunID: "r", ToolCallID: "t", WorkspaceID: "demo"}
		mu := s.pathMutex("new")
		mu.Lock()
		done := make(chan frame, 1)
		go func() { done <- toolRequest(t, s, opInvoke, call) }()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if got := toolRequest(t, s, opCancel, ref); bytes.Contains(got.Data, []byte("cancelling")) {
				break
			}
			if time.Now().After(deadline) {
				mu.Unlock()
				t.Fatal("never cancellable")
			}
			time.Sleep(time.Millisecond)
		}
		mu.Unlock()
		if got := <-done; !bytes.Contains(got.Data, []byte("exec_cancelled")) {
			t.Fatal(got.Type, string(got.Data))
		}
		if got := toolRequest(t, s, opStatus, ref); !bytes.Contains(got.Data, []byte("cancelled")) {
			t.Fatal("missing cancel receipt")
		}
		if _, err := s.root.Stat("new"); !os.IsNotExist(err) {
			t.Fatal("cancelled file was created")
		}
	}
}

func TestEditAndPreviewGuards(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Workspace.Edit.Enabled = true
	cfg.Workspace.Write.Enabled = true
	s := testFileSession(t, cfg, ExecProtocol)
	call := invocation{Tool: "file_edit", RunID: "r", ToolCallID: "t", WorkspaceID: "demo", BindingID: s.binding}
	call.IssuedAtUnix = time.Now().Unix()
	for _, raw := range []string{`{"filePath":"f","oldString":"x"}`, `{"filePath":"f","oldString":"x","newString":null}`} {
		call.Arguments = json.RawMessage(raw)
		if got := toolRequest(t, s, opInvoke, call); got.Type != "invalid_arguments" {
			t.Fatal("missing replacement accepted")
		}
	}
	call.IssuedAtUnix = 0
	call.Arguments = encode(t, workspace.PreviewArgs{Tool: "file_write", FilePath: "f", CheckAbsent: true})
	if res := toolRequest(t, s, opPreview, call); res.Type != "invalid_arguments" {
		t.Fatal(res.Type)
	}
	call.Arguments = encode(t, workspace.EditArgs{FilePath: "f", NewString: strings.Repeat("a", maxEditPayloadBytes), IfAbsent: true})
	for _, op := range []string{opInvoke, opPreview} {
		if res := toolRequest(t, s, op, call); res.Code != 413 {
			t.Fatal("oversize edit accepted", res.Type)
		}
	}
	call.Tool = "file_write"
	call.Arguments = encode(t, workspace.PreviewArgs{Tool: call.Tool, FilePath: "f", CheckAbsent: true, Content: strings.Repeat("a", maxInvokePayloadBytes)})
	if res := toolRequest(t, s, opPreview, call); res.Code != 413 {
		t.Fatal("oversize checkAbsent")
	}
}

func TestNegotiatedShellFactsAndReceipt(t *testing.T) {
	cfg := sampleConfig(t)
	cfg.Exec.Enabled = true
	cfg.Exec.MaxOutputBytes = 1 << 20
	cfg.Exec.Sandbox.Policy = config.SandboxPolicyRequired
	cfg.Workspace.Write.MaxFileBytes = 2048
	s := testFileSession(t, cfg, ExecProtocol)
	s.runner = execrunner.New(cfg.Exec, cfg.Workspace.Root, cfg.StateDir, "")
	s.acceptTools([]string{"bash"})
	if !s.runner.RemoteAvailable() {
		if len(s.enabledTools()) != 0 {
			t.Fatal("unavailable shell exposed")
		}
		return
	}
	var desc struct{ Runtime execrunner.RuntimeFacts }
	res := toolRequest(t, s, opDescribe, struct{}{})
	if json.Unmarshal(res.Data, &desc) != nil || !desc.Runtime.Sandbox.FSReadIsolated || !desc.Runtime.Sandbox.FSWriteIsolated ||
		desc.Runtime.MaxWriteBytes != 2048 || desc.Runtime.MaxOutputBytes != 256<<10 || desc.Runtime.MaxConcurrency != 1 ||
		cap(s.execSem) != 1 || !slices.Equal(s.enabledTools(), []string{"bash"}) {
		t.Fatal(string(res.Data))
	}
	call := invocation{Tool: "bash", RunID: "r", ToolCallID: "cmd", WorkspaceID: "demo", BindingID: s.binding, IssuedAtUnix: time.Now().Unix(),
		Arguments: encode(t, execrunner.ExecArgs{Command: "printf sandbox-ok", CWD: "@workspace"})}
	got := toolRequest(t, s, opInvoke, call)
	if !bytes.Contains(got.Data, []byte(`"output":"sandbox-ok"`)) {
		t.Fatal(got.Type, string(got.Data))
	}
	if retry := toolRequest(t, s, opInvoke, call); !bytes.Equal(got.Data, retry.Data) {
		t.Fatal("command replay mismatch")
	}
}
