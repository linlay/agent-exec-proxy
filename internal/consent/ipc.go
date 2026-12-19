package consent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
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
// If stateDir/control.sock exceeds the portable AF_UNIX sun_path limit (104 bytes on macOS),
// it falls back to a deterministic owner-only directory derived from sha256(stateDir).
func ControlSocketPath(stateDir string) string {
	canonical := stateDir
	if abs, err := filepath.Abs(stateDir); err == nil {
		canonical = abs
	}
	if resolved, err := filepath.EvalSymlinks(canonical); err == nil {
		canonical = resolved
	}
	direct := filepath.Join(canonical, "control.sock")
	if len(direct) <= maxUnixSocketPathBytes {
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
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	_ = state.RestrictFileOwner(sockPath)

	cleanup := func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		if sockDir != stateDir {
			_ = os.Remove(sockDir)
		}
	}

	go func() {
		<-ctx.Done()
		cleanup()
	}()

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
	conn, err := net.DialTimeout("unix", sockPath, 3*time.Second)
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
