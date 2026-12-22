package consent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/state"
)

const maxUnixSocketPathBytes = 96

type ControlRequest struct {
	Action    string `json:"action"` // "sessions" | "kick"
	SessionID string `json:"sessionId,omitempty"`
	All       bool   `json:"all,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type ControlResponse struct {
	OK       bool              `json:"ok"`
	Error    string            `json:"error,omitempty"`
	Kicked   int               `json:"kicked,omitempty"`
	Sessions []SessionSnapshot `json:"sessions,omitempty"`
}

// ControlSocketPath returns the AF_UNIX control socket path for stateDir.
// Long Linux paths stay under stateDir even with systemd PrivateTmp.
func ControlSocketPath(stateDir string) string {
	canonical := stateDir
	if abs, err := filepath.Abs(stateDir); err == nil {
		canonical = abs
	}
	if resolved, err := filepath.EvalSymlinks(canonical); err == nil {
		canonical = resolved
	}
	direct := filepath.Join(canonical, "control.sock")
	if runtime.GOOS == "linux" || len(direct) <= maxUnixSocketPathBytes {
		return direct
	}
	sum := sha256.Sum256([]byte(canonical))
	tag := "aep-" + hex.EncodeToString(sum[:6])
	cand := filepath.Join(os.TempDir(), tag, "c.sock")
	if len(cand) <= maxUnixSocketPathBytes {
		return cand
	}
	if runtime.GOOS != "windows" {
		return filepath.Join("/tmp", tag, "c.sock")
	}
	return direct
}

// Linux can resolve a short /proc alias relative to an open directory descriptor.
// Hold it through bind/dial only. The socket itself remains in stateDir.
func unixAddress(path string) (string, func(), error) {
	if runtime.GOOS != "linux" || len(path) <= maxUnixSocketPathBytes {
		return path, func() {}, nil
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d/control.sock", dir.Fd()), func() { _ = dir.Close() }, nil
}

// StartControlServer binds an owner-only local AF_UNIX socket for stateDir
// so local CLI commands (like `agent-exec-proxy kick`) can inspect or terminate
// active remote sessions without opening any network port.
func StartControlServer(ctx context.Context, stateDir string, ctrl *Controller) (func(), error) {
	sockPath := ControlSocketPath(stateDir)
	sockDir := filepath.Dir(sockPath)
	if err := state.EnsurePrivateDir(sockDir); err != nil {
		return nil, err
	}
	_ = os.Remove(sockPath)
	addr, release, err := unixAddress(sockPath)
	if err != nil {
		return nil, err
	}
	defer release()
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, err
	}
	// The fd number in addr may be reused by the time the listener closes.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := state.RestrictFileOwner(sockPath); err != nil {
		ln.Close()
		os.Remove(sockPath)
		return nil, err
	}

	cleanup := sync.OnceFunc(func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		if runtime.GOOS != "linux" && sockDir != stateDir {
			_ = os.Remove(sockDir)
		}
	})
	context.AfterFunc(ctx, cleanup)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleControlConn(conn, ctrl)
		}
	}()

	return cleanup, nil
}

func handleControlConn(conn net.Conn, ctrl *Controller) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var req ControlRequest
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(ControlResponse{OK: false, Error: "invalid_request"})
		return
	}
	switch req.Action {
	case "sessions":
		_ = json.NewEncoder(conn).Encode(ControlResponse{OK: true, Sessions: ctrl.ActiveSessions()})
	case "kick":
		reason := req.Reason
		if reason == "" {
			reason = "local_cli_kick"
		}
		if req.All || req.SessionID == "" {
			n := ctrl.KickAll(reason)
			_ = json.NewEncoder(conn).Encode(ControlResponse{OK: true, Kicked: n})
			return
		}
		kicked := 0
		if ctrl.Kick(req.SessionID, reason) {
			kicked = 1
		}
		_ = json.NewEncoder(conn).Encode(ControlResponse{OK: true, Kicked: kicked})
	default:
		_ = json.NewEncoder(conn).Encode(ControlResponse{OK: false, Error: "unknown_action"})
	}
}

func SendControlRequest(stateDir string, req ControlRequest) (ControlResponse, error) {
	sockPath := ControlSocketPath(stateDir)
	addr, release, err := unixAddress(sockPath)
	if err != nil {
		return ControlResponse{}, err
	}
	defer release()
	conn, err := net.DialTimeout("unix", addr, 3*time.Second)
	if err != nil {
		return ControlResponse{}, errors.New("proxy control socket unavailable (is agent-exec-proxy serve running?)")
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return ControlResponse{}, err
	}
	var resp ControlResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return ControlResponse{}, err
	}
	return resp, nil
}
