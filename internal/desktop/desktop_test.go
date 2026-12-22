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
	if err := (&rfbFilter{}).clientMessages(&out, &in, false); err != io.EOF {
		t.Fatal(err)
	}
	var want bytes.Buffer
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

type rfbSide struct {
	io.Reader
	io.Writer
}

func TestFilteredHandshakeAndClipboard(t *testing.T) {
	for _, tc := range []struct{ version, serverAuth, clientAuth string }{
		{"003", "\x00\x00\x00\x01", ""},
		{"003", "\x00\x00\x00\x02" + "0123456789abcdef" + "\x00\x00\x00\x00", "0123456789abcdef"},
		{"007", "\x01\x01", "\x01"},
		{"008", "\x01\x01\x00\x00\x00\x00", "\x01"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			version := "RFB 003." + tc.version + "\n"
			init := make([]byte, 24)
			init[4] = 32
			init[23] = 3
			clientHello := version + tc.clientAuth + "\x01"
			serverHello := version + tc.serverAuth + string(init) + "vnc"
			// A raw pixel with value 3 must not be confused with ServerCutText.
			update := []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0, 3, 0, 1, 2}
			cut := []byte{3, 0, 0, 0, 0, 0, 0, 3, 'a', 'b', 'c'}
			var toClient, toServer bytes.Buffer
			client := rfbSide{bytes.NewBufferString(clientHello), &toClient}
			server := rfbSide{bytes.NewBufferString(serverHello + string(update) + string(cut) + "\x02"), &toServer}
			var f rfbFilter
			if err := f.handshake(client, server); err != nil {
				t.Fatal(err)
			}
			if err := f.serverMessages(client, server); err != io.EOF {
				t.Fatal(err)
			}
			if toServer.String() != clientHello || toClient.String() != serverHello+string(update)+"\x02" {
				t.Fatal("unexpected handshake, clipboard, or frame corruption")
			}
		})
	}
}

func TestFilteredControl(t *testing.T) {
	var f rfbFilter
	var out bytes.Buffer
	// Tight is unsupported. Keep raw, control inputs, and no clipboard.
	enc := []byte{2, 0, 0, 2, 0, 0, 0, 7, 0, 0, 0, 0}
	key := []byte{4, 1, 0, 0, 0, 0, 0, 'x'}
	text := []byte{6, 0, 0, 0, 0, 0, 0, 1, 'y'}
	if err := f.clientMessages(&out, bytes.NewReader(append(append(enc, key...), text...)), true); err != io.EOF {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), append([]byte{2, 0, 0, 1, 0, 0, 0, 0}, key...)) {
		t.Fatal(out.Bytes())
	}
	m := NewManager("", config.DesktopConfig{ViewEnabled: true, ClipboardEnabled: true}, nil, nil, nil)
	if _, err := m.Open(t.Context(), Actor{}, OpenRequest{Mode: "view_only", Clipboard: true}); err == nil || err.Error() != "desktop_clipboard_disabled" {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{{3, 0, 0, 0, 255, 255, 255, 255}, {99}, {0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 7}} {
		if f.serverMessages(io.Discard, bytes.NewReader(bad)) != errRFB {
			t.Fatal("accepted unsupported message")
		}
	}
}

func TestFilteredRFBRejectsVersionMismatch(t *testing.T) {
	var sent bytes.Buffer
	client := rfbSide{bytes.NewBufferString("RFB 003.008\n"), io.Discard}
	server := rfbSide{bytes.NewBufferString("RFB 003.003\n"), &sent}
	if err := (&rfbFilter{}).handshake(client, server); err != errRFB || sent.Len() != 0 {
		t.Fatalf("forwarded inconsistent negotiation: %q %v", sent.String(), err)
	}
}
