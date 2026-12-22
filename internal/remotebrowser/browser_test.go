package remotebrowser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

type mockWorker struct {
	pngBytes []byte
}

func (m *mockWorker) OpenSession(_ context.Context, req OpenRequest) (Connection, error) {
	return Connection{Protocol: ProtocolVersion, ResourceID: "res-" + req.Session.ID, Generation: "gen-1", Operations: []string{"observe", "screenshot"}}, nil
}

func (m *mockWorker) Execute(_ context.Context, req Request) (Result, error) {
	return Result{
		RequestID:  req.ID,
		LeaseID:    req.Lease.ID,
		Generation: "gen-1",
		Action:     Action{Outcome: OutcomeComplete},
		RawPNG:     m.pngBytes,
	}, nil
}

func (m *mockWorker) Cancel(_ context.Context, _ CancelRequest) (bool, error)     { return true, nil }
func (m *mockWorker) EndLease(_ context.Context, _ EndLeaseRequest) (bool, error) { return true, nil }
func (m *mockWorker) CloseSession(_ context.Context, _ string) error              { return nil }
func (m *mockWorker) Close() error                                                { return nil }

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVerifyHeadlessBundleIntegrity(t *testing.T) {
	dir := t.TempDir()
	entry := []byte("console.log('worker');\n")
	node := []byte("#!/bin/sh\n")
	if err := os.WriteFile(filepath.Join(dir, "worker.cjs"), entry, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node.exe"), node, 0o755); err != nil {
		t.Fatal(err)
	}
	hash := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	manifest, _ := json.Marshal(BundleManifest{
		Kind:       "headless",
		Protocol:   ProtocolVersion,
		Version:    "1.0.0",
		NodeSource: "bundled",
		NodeBin:    "node.exe",
		Entrypoint: "worker.cjs",
		Files: map[string]string{
			"worker.cjs": hash(entry),
			"node.exe":   hash(node),
		},
	})
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := VerifyHeadlessBundle(dir); err != nil {
		t.Fatalf("expected valid bundle, got %v", err)
	}
	var incomplete BundleManifest
	if err := json.Unmarshal(manifest, &incomplete); err != nil {
		t.Fatal(err)
	}
	delete(incomplete.Files, "node.exe")
	bad, _ := json.Marshal(incomplete)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), bad, 0600); err != nil {
		t.Fatal(err)
	}
	h := NewHost("", config.BrowserConfig{Enabled: true, HeadlessDir: dir}, nil, nil, nil)
	if d := h.Describe(); d.HeadlessReady || len(d.Backends) != 0 || d.HeadlessDetail == "" {
		t.Fatalf("unverified runtime advertised as ready: %+v", d)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	// Tamper with worker.cjs -> MUST fail integrity verification.
	if err := os.WriteFile(filepath.Join(dir, "worker.cjs"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyHeadlessBundle(dir); err == nil {
		t.Fatal("expected tampered bundle rejection")
	}
}

func TestBrowserHostLeasesScreenshotAndIsolation(t *testing.T) {
	var uploadedPNG []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploadedPNG, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	grants := consent.NewGrantStore(stateDir, nil)
	audit := consent.NewAuditLogger(stateDir, nil)
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{RequireExplicitGrant: true})
	if _, err := grants.Add(consent.Grant{Kind: consent.KindBrowser, DeviceID: "1a", Mode: "headless"}, time.Hour); err != nil {
		t.Fatal(err)
	}

	samplePNG := makeTestPNG(t, 64, 48)
	host := NewHost(srv.URL, config.BrowserConfig{Enabled: true, MaxSessionMinutes: 15}, ctrl, srv.Client(), &mockWorker{pngBytes: samplePNG})
	actor := Actor{Subject: "sub-1", DeviceID: "1a"}
	sess := Session{ID: "bs-1", InstanceID: "inst-a", Subject: "sub-1", ChatID: "chat-1", Backend: BackendHeadless}

	opened, err := host.Open(t.Context(), actor, OpenRequest{Session: sess, RunID: "run-1", LeaseID: "lease-1"})
	if err != nil || opened.Lease.ID != "lease-1" {
		t.Fatalf("open failed: %+v %v", opened, err)
	}

	// Second Run cannot steal occupied lease before EndLease drain.
	if _, err := host.Open(t.Context(), actor, OpenRequest{Session: sess, RunID: "run-2", LeaseID: "lease-2"}); err == nil {
		t.Fatal("expected lease_occupied")
	}

	// Execute screenshot uploads verified PNG via same-origin ticket channel.
	res, err := host.Execute(t.Context(), actor, Request{
		ID:                  "req-1",
		Lease:               opened.Lease,
		Command:             Command{Operation: "screenshot"},
		TimeoutMS:           5000,
		ScreenshotTicketURL: srv.URL + "/ticket/shot-1",
	})
	if err != nil || res.Screenshot == nil || res.Screenshot.Width != 64 || res.Screenshot.Height != 48 || !bytes.Equal(uploadedPNG, samplePNG) {
		t.Fatalf("screenshot execute failed: %+v err=%v", res, err)
	}

	// Different controller device cannot access session.
	if _, err := host.EndLease(t.Context(), Actor{Subject: "sub-1", DeviceID: "9z"}, EndLeaseRequest{SessionID: "bs-1", ExpectedLeaseID: "lease-1"}); err == nil {
		t.Fatal("expected browser_session_forbidden")
	}

	// Drain lease -> new Run can acquire cleanly.
	drained, err := host.EndLease(t.Context(), actor, EndLeaseRequest{SessionID: "bs-1", ExpectedLeaseID: "lease-1"})
	if err != nil || !drained.Drained {
		t.Fatalf("end lease failed: %+v %v", drained, err)
	}
	if _, err := host.Open(t.Context(), actor, OpenRequest{Session: sess, RunID: "run-2", LeaseID: "lease-2"}); err != nil {
		t.Fatalf("re-acquire after drain failed: %v", err)
	}
	if closed, err := host.CloseSession(t.Context(), actor, CloseSessionRequest{SessionID: "bs-1"}); err != nil || !closed.Closed {
		t.Fatalf("close session failed: %+v %v", closed, err)
	}
}

type discardPipe struct{ io.Writer }

func (discardPipe) Close() error { return nil }

func TestProcessWorkerConcurrentIDs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewProcessWorker("")
		p.cmd = &exec.Cmd{}
		p.stdin = discardPipe{io.Discard}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for range 64 {
			go p.call(ctx, "execute", nil, nil)
		}
		synctest.Wait()
		if len(p.pending) != 64 {
			t.Fatalf("only %d distinct pending requests", len(p.pending))
		}
		cancel()
		synctest.Wait()
		if len(p.pending) != 0 {
			t.Fatal("pending requests after cancellation")
		}
	})
}

type blockingWorker struct {
	mockWorker
	ready  chan struct{}
	closed int
}

func (w *blockingWorker) OpenSession(ctx context.Context, req OpenRequest) (Connection, error) {
	<-w.ready
	return w.mockWorker.OpenSession(ctx, req)
}

func (w *blockingWorker) Execute(ctx context.Context, _ Request) (Result, error) {
	<-ctx.Done()
	return Result{}, ctx.Err()
}

func (w *blockingWorker) CloseSession(context.Context, string) error {
	w.closed++
	return nil
}

func TestConcurrentOpenAndSessionExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctrl := consent.NewController(nil, nil, consent.ControllerOptions{})
		worker := &blockingWorker{ready: make(chan struct{})}
		host := NewHost("", config.BrowserConfig{Enabled: true, MaxSessionMinutes: 1}, ctrl, nil, worker)
		actor := Actor{Subject: "s", DeviceID: "a"}
		req := OpenRequest{Session: Session{ID: "session", Backend: BackendHeadless, Subject: "s"}, RunID: "run", LeaseID: "lease"}
		var first OpenResult
		var err error
		go func() { first, err = host.Open(t.Context(), actor, req) }()
		synctest.Wait()
		if _, e := host.Open(t.Context(), actor, req); e == nil || e.Error() != "browser_session_busy" {
			t.Fatalf("duplicate open: %v", e)
		}
		close(worker.ready)
		synctest.Wait()
		if err != nil || len(ctrl.ActiveSessions()) != 1 {
			t.Fatalf("open: %v, sessions %v", err, ctrl.ActiveSessions())
		}
		call := Request{Lease: first.Lease}
		done := make(chan struct{})
		go func() { defer close(done); _, _ = host.Execute(t.Context(), actor, call) }()
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("expired execution still running")
		}
		if _, err := host.Execute(t.Context(), actor, call); err == nil || len(ctrl.ActiveSessions()) != 0 || worker.closed != 1 || len(host.sessions) != 0 {
			t.Fatalf("expired lease still usable or leaked: %v, closed %d", err, worker.closed)
		}
	})
}
