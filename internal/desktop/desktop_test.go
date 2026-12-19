package desktop

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

func TestRFBViewOnlyFilterDropsKeyPointerAndClipboard(t *testing.T) {
	var in bytes.Buffer
	// Handshake: Version(12B) + SecType(1=None) + ClientInit(1B)
	in.WriteString("RFB 003.008\n")
	in.WriteByte(1)
	in.WriteByte(1)
	// FramebufferUpdateRequest (type 3 + 9 bytes) -> MUST pass.
	fbReq := []byte{3, 0, 0, 0, 0, 0, 0, 10, 0, 10}
	in.Write(fbReq)
	// KeyEvent (type 4 + 7 bytes) -> MUST be dropped in view_only.
	in.Write([]byte{4, 1, 0, 0, 0, 0, 0, 'a'})
	// PointerEvent (type 5 + 5 bytes) -> MUST be dropped in view_only.
	in.Write([]byte{5, 1, 0, 50, 0, 60})
	// ClientCutText (type 6 + 3 pad + 4 len=4 + "evil") -> MUST be dropped when clipboard=false.
	in.Write([]byte{6, 0, 0, 0, 0, 0, 0, 4, 'e', 'v', 'i', 'l'})
	// Second FramebufferUpdateRequest -> MUST pass.
	in.Write(fbReq)

	var out bytes.Buffer
	if err := copyFilteredRFBClientToServer(&out, &in, false, false); err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	want.WriteString("RFB 003.008\n")
	want.WriteByte(1)
	want.WriteByte(1)
	want.Write(fbReq)
	want.Write(fbReq)
	if !bytes.Equal(out.Bytes(), want.Bytes()) {
		t.Fatalf("filtered RFB output mismatch:\ngot:  %x\nwant: %x", out.Bytes(), want.Bytes())
	}
}

func TestDesktopControlSessionPreemptionAndKillSwitch(t *testing.T) {
	rfbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer rfbLn.Close()
	go func() {
		conn, err := rfbLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()

	wsConnected := make(chan *websocket.Conn, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		wsConnected <- conn
		<-r.Context().Done()
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	grants := consent.NewGrantStore(stateDir, nil)
	audit := consent.NewAuditLogger(stateDir, nil)
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{RequireExplicitGrant: true})
	if _, err := grants.Add(consent.Grant{Kind: consent.KindDesktop, DeviceID: "1a", Mode: "control"}, time.Hour); err != nil {
		t.Fatal(err)
	}

	var preempted atomic.Bool
	mgr := NewManager(srv.URL, config.DesktopConfig{
		ViewEnabled:       true,
		ControlEnabled:    true,
		ClipboardEnabled:  true,
		RFBAddress:        rfbLn.Addr().String(),
		MaxSessionMinutes: 10,
	}, ctrl, srv.Client(), func(string) {
		preempted.Store(true)
	})

	res, err := mgr.Open(t.Context(), Actor{Subject: "sub-1", DeviceID: "1a"}, OpenRequest{
		TicketURL: srv.URL + "/remote-stream?ticket=vnc-1",
		Mode:      "control",
		Clipboard: true,
	})
	if err != nil || res.SessionID == "" || !preempted.Load() {
		t.Fatalf("desktop open failed: res=%+v err=%v preempted=%t", res, err, preempted.Load())
	}
	ws := <-wsConnected
	defer ws.CloseNow()

	// Concurrent second interactive control session must be rejected while busy.
	if _, err := mgr.Open(t.Context(), Actor{Subject: "sub-1", DeviceID: "1a"}, OpenRequest{
		TicketURL: srv.URL + "/remote-stream?ticket=vnc-2",
		Mode:      "control",
	}); err == nil {
		t.Fatal("expected desktop_control_busy for second interactive session")
	}

	// Kill switch terminates the session cleanly.
	if n := ctrl.KickAll("user_stop"); n != 1 {
		t.Fatalf("expected 1 kicked desktop session, got %d", n)
	}
}
