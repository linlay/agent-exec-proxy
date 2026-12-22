package consent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type mockPrompter struct {
	approve bool
	delay   time.Duration
}

func (m mockPrompter) Prompt(ctx context.Context, _ AuthRequest) (bool, error) {
	if m.delay > 0 {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(m.delay):
		}
	}
	return m.approve, nil
}

func TestGrantsConsentKillSwitchAuditAndIPC(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }

	grants := NewGrantStore(dir, clock)
	audit := NewAuditLogger(dir, clock)

	// 1. Fail closed when no grant and no prompter.
	ctrl := NewController(grants, audit, ControllerOptions{RequireExplicitGrant: true, Now: clock})
	req := AuthRequest{Kind: KindDesktop, Subject: "sub-1", DeviceID: "1a", Mode: "view_only"}
	if _, err := ctrl.Authorize(t.Context(), req); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("expected ErrConsentRequired, got %v", err)
	}

	// 2. Grant for desktop control also authorizes view_only.
	g, err := grants.Add(Grant{Kind: KindDesktop, DeviceID: "1a", Mode: "control"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	gid, err := ctrl.Authorize(t.Context(), req)
	if err != nil || gid != g.ID {
		t.Fatalf("expected grant %s, got %q err=%v", g.ID, gid, err)
	}

	// 3. Expired grant fails closed again.
	now = now.Add(2 * time.Hour)
	if _, err := ctrl.Authorize(t.Context(), req); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("expected expired grant denied, got %v", err)
	}

	// 4. Interactive prompter approve / reject / timeout.
	ctrlPrompt := NewController(grants, audit, ControllerOptions{
		RequireExplicitGrant: true,
		PromptTimeout:        50 * time.Millisecond,
		Prompter:             mockPrompter{approve: true},
		Now:                  clock,
	})
	if _, err := ctrlPrompt.Authorize(t.Context(), req); err != nil {
		t.Fatalf("expected prompt approval, got %v", err)
	}
	ctrlReject := NewController(grants, audit, ControllerOptions{
		RequireExplicitGrant: true,
		Prompter:             mockPrompter{approve: false},
		Now:                  clock,
	})
	if _, err := ctrlReject.Authorize(t.Context(), req); !errors.Is(err, ErrUserRejected) {
		t.Fatalf("expected ErrUserRejected, got %v", err)
	}
	ctrlTimeout := NewController(grants, audit, ControllerOptions{
		RequireExplicitGrant: true,
		PromptTimeout:        25 * time.Millisecond,
		Prompter:             mockPrompter{approve: true, delay: 200 * time.Millisecond},
		Now:                  clock,
	})
	if _, err := ctrlTimeout.Authorize(t.Context(), req); !errors.Is(err, ErrConsentTimeout) {
		t.Fatalf("expected ErrConsentTimeout, got %v", err)
	}

	// 5. Active session + local IPC control socket kill-switch.
	stopIPC, err := StartControlServer(t.Context(), dir, ctrlPrompt)
	if err != nil {
		t.Fatal(err)
	}
	defer stopIPC()

	var kicked atomic.Bool
	sessCtx, snap, finish := ctrlPrompt.StartSession(t.Context(), req, "gr-1", func() {
		kicked.Store(true)
	})
	defer finish("test_cleanup")

	listResp, err := SendControlRequest(dir, ControlRequest{Action: "sessions"})
	if err != nil || !listResp.OK || len(listResp.Sessions) != 1 || listResp.Sessions[0].ID != snap.ID {
		t.Fatalf("unexpected IPC sessions response: %+v %v", listResp, err)
	}

	kickResp, err := SendControlRequest(dir, ControlRequest{Action: "kick", All: true, Reason: "emergency"})
	if err != nil || !kickResp.OK || kickResp.Kicked != 1 || !kicked.Load() || sessCtx.Err() == nil {
		t.Fatalf("expected immediate IPC kick, got %+v err=%v kicked=%t", kickResp, err, kicked.Load())
	}

	entries, err := audit.Tail(20)
	if err != nil || len(entries) < 4 {
		t.Fatalf("expected audit trail recorded, got len=%d err=%v", len(entries), err)
	}
}

func TestSessionTimeoutAndParentCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewController(nil, nil, ControllerOptions{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var kicked atomic.Int32
		start := func(d time.Duration) func(string) {
			_, _, finish := c.StartSession(ctx, AuthRequest{Duration: d}, "", func() { kicked.Add(1) })
			return finish
		}
		normal := start(time.Minute)
		expired := start(time.Minute)
		disconnected := start(time.Hour)
		normal("closed")
		time.Sleep(time.Minute)
		synctest.Wait()
		if kicked.Load() != 1 || len(c.ActiveSessions()) != 1 {
			t.Fatal("timeout failed")
		}
		cancel()
		synctest.Wait()
		expired("closed")
		disconnected("closed")
		if kicked.Load() != 2 || len(c.ActiveSessions()) != 0 {
			t.Fatal("duplicate or missing kick")
		}
	})
}

func TestAuditRotationAndTail(t *testing.T) {
	a := NewAuditLogger(t.TempDir(), nil)
	a.Record(AuditEntry{Event: "first"})
	f, err := os.OpenFile(a.Path(), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{'\n'}, auditMaxBytes-1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	a.Record(AuditEntry{Event: "second"})
	a.Record(AuditEntry{Event: "third"})
	tail, err := a.Tail(3)
	if err != nil || len(tail) != 3 || tail[0].Event != "first" || tail[2].Event != "third" {
		t.Fatalf("rotated tail %v %v", tail, err)
	}
	tail, err = a.Tail(2)
	if err != nil || len(tail) != 2 || tail[0].Event != "second" || tail[1].Event != "third" {
		t.Fatalf("tail %v %v", tail, err)
	}
}

func TestLinuxLongControlSocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux procfs")
	}
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 120))
	stop, err := StartControlServer(t.Context(), dir, NewController(nil, nil, ControllerOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	path := filepath.Join(dir, "control.sock")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if resp, err := SendControlRequest(dir, ControlRequest{Action: "sessions"}); err != nil || !resp.OK {
		t.Fatal(resp, err)
	}
	stop()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("socket not cleaned up", err)
	}
}

func TestPTYGrantsAreUserSpecific(t *testing.T) {
	s := NewGrantStore(t.TempDir(), nil)
	for _, g := range []Grant{{Kind: KindSSH, DeviceID: "1a"}, {Kind: KindSSH, DeviceID: "1a", User: "root"}, {Kind: KindSSH, DeviceID: "1a", User: "alice", Mode: "tunnel"}} {
		if _, err := s.Add(g, time.Hour); err == nil {
			t.Fatal("accepted invalid grant", g)
		}
	}
	if _, err := s.Add(Grant{Kind: KindSSH, DeviceID: "1a", User: "alice", Mode: "pty"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Match(AuthRequest{Kind: KindSSH, DeviceID: "1a", User: "bob", Mode: "pty"}); ok {
		t.Fatal("grant authorized unrelated user")
	}
}
