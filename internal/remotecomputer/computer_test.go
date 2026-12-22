package remotecomputer

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

type mockDriver struct {
	apps       []AppInfo
	pngBytes   []byte
	stepCount  atomic.Int32
	onStepHook func(idx int32)
}

func (m *mockDriver) Probe() DriverProbe {
	return DriverProbe{OS: "test", AccessibilityBackend: "mock", CaptureBackend: "mock", DriverAttached: true}
}
func (m *mockDriver) ListApps(context.Context) ([]AppInfo, error) { return m.apps, nil }
func (m *mockDriver) GetAppState(_ context.Context, app string, includeShot, _ bool, _ string) (AppStateOutput, error) {
	out := AppStateOutput{App: app, Tree: json.RawMessage(`{"nodes":[{"ref":"r1","role":"button"}]}`)}
	if includeShot {
		out.RawPNG = m.pngBytes
	}
	return out, nil
}
func (m *mockDriver) Query(_ context.Context, _, _, _ string, _ bool, _ int) (json.RawMessage, error) {
	return json.RawMessage(`[{"ref":"r1","text":"Save"}]`), nil
}
func (m *mockDriver) ExecuteStep(_ context.Context, _ string, _ StepCall) error {
	n := m.stepCount.Add(1)
	if m.onStepHook != nil {
		m.onStepHook(n)
	}
	return nil
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestComputerUseGuardrailsBlocklistAndHumanWins(t *testing.T) {
	var uploaded []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploaded, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	grants := consent.NewGrantStore(stateDir, nil)
	audit := consent.NewAuditLogger(stateDir, nil)
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{RequireExplicitGrant: true})
	if _, err := grants.Add(consent.Grant{Kind: consent.KindComputer, DeviceID: "1a", Mode: "computer_use"}, time.Hour); err != nil {
		t.Fatal(err)
	}

	shot := testPNG(t, 128, 96)
	drv := &mockDriver{
		apps: []AppInfo{
			{App: "Visual Studio Code", Active: true},
			{App: "1Password"},
			{App: "Keychain Access"},
		},
		pngBytes: shot,
	}
	host := NewHost(srv.URL, config.ComputerUseConfig{Enabled: true, MaxSessionMinutes: 15}, ctrl, srv.Client(), drv)
	actor := Actor{Subject: "sub-1", DeviceID: "1a"}

	// 1. Non-user automation/subagent caller rejected unconditionally.
	if _, err := host.Acquire(t.Context(), actor, AcquireRequest{RunID: "run-1", ChatID: "chat-1", CallerKind: "automation"}); err == nil || err.Error() != "main_run_only" {
		t.Fatalf("expected main_run_only rejection, got %v", err)
	}

	// 2. Acquire exclusive lease for direct user main run.
	acq, err := host.Acquire(t.Context(), actor, AcquireRequest{RunID: "run-1", ChatID: "chat-1", CallerKind: CallerKindUserMainRun})
	if err != nil || acq.LeaseID == "" {
		t.Fatalf("acquire failed: %+v %v", acq, err)
	}

	// 3. list_apps filters sensitive password managers out automatically.
	listed := host.Call(t.Context(), actor, CallRequest{
		LeaseID: acq.LeaseID, RunID: "run-1", CallerKind: CallerKindUserMainRun, Tool: "list_apps",
	})
	if listed.ExecutionState != "complete" {
		t.Fatalf("list_apps failed: %+v", listed)
	}
	apps := listed.Data.(map[string]any)["apps"].([]AppInfo)
	if len(apps) != 1 || apps[0].App != "Visual Studio Code" {
		t.Fatalf("sensitive apps leaked in list_apps: %+v", apps)
	}

	// 4. Direct call against sensitive app blocked.
	blocked := host.Call(t.Context(), actor, CallRequest{
		LeaseID: acq.LeaseID, RunID: "run-1", CallerKind: CallerKindUserMainRun, Tool: "get_app_state",
		Arguments: json.RawMessage(`{"app":"1Password"}`),
	})
	if blocked.ErrorCode != "app_forbidden" || blocked.ExecutionState != "not_started" {
		t.Fatalf("expected app_forbidden, got %+v", blocked)
	}

	// 5. get_app_state uploads PNG screenshot via same-origin ticket channel.
	stateRes := host.Call(t.Context(), actor, CallRequest{
		LeaseID: acq.LeaseID, RunID: "run-1", CallerKind: CallerKindUserMainRun, Tool: "get_app_state",
		Arguments:           json.RawMessage(`{"app":"Visual Studio Code","include_screenshot":true}`),
		ScreenshotTicketURL: srv.URL + "/ticket/cu-shot",
	})
	if stateRes.ExecutionState != "complete" || stateRes.Screenshot == nil || stateRes.Screenshot.Width != 128 || !bytes.Equal(uploaded, shot) {
		t.Fatalf("screenshot upload failed: %+v", stateRes)
	}

	// 6. Human-Wins preemption mid-batch aborts remaining steps immediately!
	drv.onStepHook = func(n int32) {
		if n == 1 {
			host.HumanInterrupt("human_remote_desktop_control")
		}
	}
	batchRes := host.Call(t.Context(), actor, CallRequest{
		LeaseID: acq.LeaseID, RunID: "run-1", CallerKind: CallerKindUserMainRun, Tool: "batch",
		Arguments: json.RawMessage(`{
			"app":"Visual Studio Code",
			"calls":[
				{"tool":"click","arguments":{"element_index":"r1"}},
				{"tool":"type","arguments":{"text":"should never execute"}}
			]
		}`),
	})
	if batchRes.ExecutionState != "interrupted_by_user" || drv.stepCount.Load() != 1 {
		t.Fatalf("expected human preemption after step 1, got %+v stepsExecuted=%d", batchRes, drv.stepCount.Load())
	}
}

func TestBatchStepIndex(t *testing.T) {
	h := NewHost("", config.ComputerUseConfig{Enabled: true}, nil, nil, &mockDriver{})
	a := Actor{Subject: "S", DeviceID: "1a"}
	r, err := h.Acquire(t.Context(), a, AcquireRequest{ChatID: "c", RunID: "r", CallerKind: CallerKindUserMainRun})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 9, 10, 19} {
		args := `{"app":"Test","calls":[` + strings.Repeat(`{"tool":"click","arguments":{"element_index":"r1"}},`, n) + `{"tool":"invalid","arguments":{}}]}`
		res := h.Call(t.Context(), a, CallRequest{RunID: "r", LeaseID: r.LeaseID, CallerKind: CallerKindUserMainRun, Tool: "batch", Arguments: json.RawMessage(args)})
		if !strings.HasSuffix(res.Message, " at step "+strconv.Itoa(n)) {
			t.Fatal(res)
		}
	}
}
