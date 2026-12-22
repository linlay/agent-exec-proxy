package remotessh

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

func TestPTYTermination(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		u, err = user.Lookup("bin")
		if err != nil {
			t.Skip("requires non-root test user")
		}
	}
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("requires devpts")
	}
	for _, mode := range []string{"disconnect", "kick", "expiry", "parent"} {
		t.Run(mode, func(t *testing.T) {
			peers := make(chan *websocket.Conn, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				peers <- ws
			}))
			defer srv.Close()
			ctrl := consent.NewController(nil, nil, consent.ControllerOptions{})
			m := NewManager(srv.URL, config.SSHConfig{Enabled: true, AllowedUsers: []string{u.Username}, MaxConcurrency: 1}, ctrl, srv.Client())
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			// Exercise the real session deadline with a sub-minute test duration.
			req := OpenRequest{User: u.Username, Mode: "pty", TicketURL: srv.URL + "/test", Cols: 80, Rows: 24}
			var opened OpenResult
			var openErr error
			if mode == "expiry" {
				m.sem <- struct{}{}
				opened, openErr = m.openPlatformSession(ctx, consent.AuthRequest{Kind: consent.KindSSH, Duration: 250 * time.Millisecond}, "", req)
			} else {
				opened, openErr = m.Open(ctx, Actor{}, req)
			}
			if openErr != nil {
				t.Fatal(openErr)
			}
			peer := <-peers
			defer peer.CloseNow()
			if err := peer.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":100,"rows":25}`)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(30 * time.Millisecond)
			switch mode {
			case "disconnect":
				peer.CloseNow()
			case "parent":
				cancel()
			case "kick":
				if !m.Close(opened.SessionID) {
					t.Fatal("kick failed")
				}
			}
			select {
			case m.sem <- struct{}{}:
				<-m.sem
			case <-time.After(2 * time.Second):
				t.Fatal("PTY did not exit and release semaphore")
			}
			if len(ctrl.ActiveSessions()) != 0 {
				t.Fatal("stale active session")
			}
		})
	}
}
