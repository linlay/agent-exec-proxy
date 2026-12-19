package streamrelay

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"
)

func TestValidateTicketURLSameOrigin(t *testing.T) {
	gw := "https://gateway.example.com:8443"
	httpsU, wssU, err := ValidateTicketURL(gw, "https://gateway.example.com:8443/transfer?ticket=abc")
	if err != nil || httpsU != "https://gateway.example.com:8443/transfer?ticket=abc" || wssU != "wss://gateway.example.com:8443/transfer?ticket=abc" {
		t.Fatalf("unexpected valid result: %q %q %v", httpsU, wssU, err)
	}
	for _, bad := range []string{
		"http://gateway.example.com:8443/transfer?ticket=abc",
		"https://evil.example.com/transfer?ticket=abc",
		"https://gateway.example.com/transfer?ticket=abc",
		"https://user:pass@gateway.example.com:8443/transfer?ticket=abc",
		"https://gateway.example.com:8443/transfer#frag",
	} {
		if _, _, err := ValidateTicketURL(gw, bad); err == nil {
			t.Errorf("accepted invalid ticket URL %q", bad)
		}
	}
}

func TestBridgeConnFullDuplex(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("ticket WSS dial must not send Authorization header")
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		nc := websocket.NetConn(r.Context(), conn, websocket.MessageBinary)
		_, _ = io.Copy(nc, nc)
	}))
	defer srv.Close()

	wsConn, err := DialWSS(t.Context(), srv.URL, srv.URL+"/stream?ticket=1", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	defer wsConn.CloseNow()

	localEnd, peerEnd := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- BridgeConn(t.Context(), wsConn, localEnd)
	}()

	payload := []byte("hello-binary-stream")
	if _, err := peerEnd.Write(payload); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(peerEnd, buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatalf("echo mismatch: %q", buf)
	}
	_ = peerEnd.Close()
	<-done
}
