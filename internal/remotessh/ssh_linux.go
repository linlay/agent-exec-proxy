//go:build linux

package remotessh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/streamrelay"
)

func platformSupported() bool { return true }

func (m *Manager) openPlatformSession(ctx context.Context, authReq consent.AuthRequest, grantID string, req OpenRequest) (OpenResult, error) {
	wsConn, err := streamrelay.DialWSS(ctx, m.gatewayURL, req.TicketURL, m.httpClient)
	if err != nil {
		return OpenResult{}, err
	}

	if req.Mode == config.SSHModeSSHD || req.Mode == "" {
		localConn, err := net.DialTimeout("tcp", m.cfg.SSHDAddress, 5*time.Second)
		if err != nil {
			_ = wsConn.CloseNow()
			return OpenResult{}, errors.New("sshd_unavailable")
		}
		sessCtx, snap, finish := m.startSession(ctx, authReq, grantID, func() {
			_ = localConn.Close()
			_ = wsConn.CloseNow()
		})
		go func() {
			defer func() { <-m.sem }()
			defer finish("sshd_closed")
			defer localConn.Close()
			defer wsConn.CloseNow()
			_ = streamrelay.BridgeConn(sessCtx, wsConn, localConn)
		}()
		return OpenResult{
			SessionID:     snap.ID,
			Mode:          config.SSHModeSSHD,
			User:          req.User,
			ExpiresAtUnix: snap.ExpiresAtUnix,
		}, nil
	}

	// Built-in restricted non-root Linux PTY session.
	ptmx, cmd, err := startRestrictedPTY(req.User, req.Cols, req.Rows)
	if err != nil {
		_ = wsConn.CloseNow()
		return OpenResult{}, err
	}
	pgid := cmd.Process.Pid
	sessCtx, snap, finish := m.startSession(ctx, authReq, grantID, func() {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		_ = ptmx.Close()
		_ = wsConn.CloseNow()
	})
	go func() {
		defer func() { <-m.sem }()
		defer finish("pty_closed")
		defer ptmx.Close()
		defer wsConn.CloseNow()
		_ = bridgePTY(sessCtx, wsConn, ptmx)
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-done
		}
	}()
	return OpenResult{
		SessionID:     snap.ID,
		Mode:          config.SSHModePTY,
		User:          req.User,
		ExpiresAtUnix: snap.ExpiresAtUnix,
	}, nil
}

func (m *Manager) startSession(ctx context.Context, authReq consent.AuthRequest, grantID string, onKick func()) (context.Context, consent.SessionSnapshot, func(string)) {
	if m.consent != nil {
		return m.consent.StartSession(ctx, authReq, grantID, onKick)
	}
	sessCtx, cancel := context.WithTimeout(ctx, authReq.Duration)
	return sessCtx, consent.SessionSnapshot{
		ID:            "ssh-local",
		ExpiresAtUnix: time.Now().Add(authReq.Duration).Unix(),
	}, func(string) { cancel() }
}

func startRestrictedPTY(username string, cols, rows uint16) (*os.File, *exec.Cmd, error) {
	u, err := user.Lookup(username)
	if err != nil {
		return nil, nil, errors.New("ssh_user_not_found")
	}
	uid64, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil || uid64 == 0 {
		return nil, nil, errors.New("ssh_user_forbidden")
	}
	gid64, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, nil, errors.New("ssh_user_forbidden")
	}
	currentUID := uint64(os.Geteuid())
	if currentUID != 0 && currentUID != uid64 {
		// Unprivileged proxy must never attempt privilege escalation or user switching.
		return nil, nil, errors.New("ssh_privilege_mismatch")
	}

	ptmx, slave, err := openLinuxPTY(cols, rows)
	if err != nil {
		return nil, nil, errors.New("pty_alloc_failed")
	}
	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell, "-l")
	cmd.Dir = u.HomeDir
	cmd.Env = []string{
		"HOME=" + u.HomeDir,
		"USER=" + u.Username,
		"LOGNAME=" + u.Username,
		"SHELL=" + shell,
		"TERM=xterm-256color",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	attr := &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}
	if currentUID == 0 {
		attr.Credential = &syscall.Credential{
			Uid: uint32(uid64),
			Gid: uint32(gid64),
		}
	}
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		_ = ptmx.Close()
		return nil, nil, errors.New("pty_start_failed")
	}
	_ = slave.Close()
	return ptmx, cmd, nil
}

func openLinuxPTY(cols, rows uint16) (ptmx *os.File, slave *os.File, err error) {
	ptmx, err = os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	var ptyNum uint32
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, ptmx.Fd(), unix.TIOCGPTN, uintptr(unsafe.Pointer(&ptyNum))); errno != 0 {
		_ = ptmx.Close()
		return nil, nil, errno
	}
	var unlock int32
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, ptmx.Fd(), unix.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		_ = ptmx.Close()
		return nil, nil, errno
	}
	slavePath := fmt.Sprintf("/dev/pts/%d", ptyNum)
	slave, err = os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = ptmx.Close()
		return nil, nil, err
	}
	if cols > 0 && rows > 0 {
		_ = setPTYSize(ptmx, cols, rows)
	}
	return ptmx, slave, nil
}

func setPTYSize(ptmx *os.File, cols, rows uint16) error {
	ws := &unix.Winsize{Row: rows, Col: cols}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, ptmx.Fd(), unix.TIOCSWINSZ, uintptr(unsafe.Pointer(ws)))
	if errno != 0 {
		return errno
	}
	return nil
}

// bridgePTY relays binary terminal I/O frames and JSON text resize control frames.
func bridgePTY(ctx context.Context, wsConn *websocket.Conn, ptmx *os.File) error {
	bCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 2)
	// PTY -> WebSocket binary frames.
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if wErr := wsConn.Write(bCtx, websocket.MessageBinary, buf[:n]); wErr != nil {
					cancel()
					errCh <- wErr
					return
				}
			}
			if err != nil {
				cancel()
				errCh <- err
				return
			}
		}
	}()

	// WebSocket -> PTY (binary = stdin bytes, text = JSON control such as resize).
	go func() {
		for {
			msgType, data, err := wsConn.Read(bCtx)
			if err != nil {
				cancel()
				errCh <- err
				return
			}
			switch msgType {
			case websocket.MessageBinary:
				if _, wErr := ptmx.Write(data); wErr != nil {
					cancel()
					errCh <- wErr
					return
				}
			case websocket.MessageText:
				var ctrl struct {
					Type string `json:"type"`
					Cols uint16 `json:"cols"`
					Rows uint16 `json:"rows"`
				}
				if json.Unmarshal(data, &ctrl) == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
					_ = setPTYSize(ptmx, ctrl.Cols, ctrl.Rows)
				}
			}
		}
	}()

	err1 := <-errCh
	<-errCh
	if errors.Is(err1, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return err1
}
