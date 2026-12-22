//go:build linux

package remotessh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
	"time"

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

	ptmx, cmd, err := startRestrictedPTY(req.User, req.Cols, req.Rows)
	if err != nil {
		_ = wsConn.CloseNow()
		return OpenResult{}, err
	}
	sessCtx, snap, finish := m.startSession(ctx, authReq, grantID)
	go func() {
		defer func() { <-m.sem }()
		defer finish("pty_closed")
		_ = bridgePTY(sessCtx, wsConn, ptmx)
		// Interactive shells can ignore SIGTERM. Always reap the session leader.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()
	return OpenResult{
		SessionID:     snap.ID,
		Mode:          config.SSHModePTY,
		User:          req.User,
		ExpiresAtUnix: snap.ExpiresAtUnix,
	}, nil
}

func (m *Manager) startSession(ctx context.Context, authReq consent.AuthRequest, grantID string) (context.Context, consent.SessionSnapshot, func(string)) {
	if m.consent != nil {
		return m.consent.StartSession(ctx, authReq, grantID, nil)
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
		// Assign the slave before dropping privileges. Start with no supplementary groups.
		if err := slave.Chown(int(uid64), int(gid64)); err != nil {
			_ = slave.Close()
			_ = ptmx.Close()
			return nil, nil, errors.New("pty_owner_failed")
		}
		attr.Credential = &syscall.Credential{
			Uid:    uint32(uid64),
			Gid:    uint32(gid64),
			Groups: []uint32{},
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
	// Keep the master pollable even after Fd() for ioctl so Close interrupts Read/Write.
	ptmx, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	ptyNum, err := unix.IoctlGetUint32(int(ptmx.Fd()), unix.TIOCGPTN)
	if err == nil {
		err = unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0)
	}
	if err != nil {
		_ = ptmx.Close()
		return nil, nil, err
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
	conn, err := ptmx.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	err = conn.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
	})
	if err != nil {
		return err
	}
	return ioctlErr
}

// bridgePTY relays binary terminal I/O frames and JSON text resize control frames.
func bridgePTY(ctx context.Context, wsConn *websocket.Conn, ptmx *os.File) error {
	bCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(bCtx, func() {
		_ = ptmx.Close()
		_ = wsConn.CloseNow()
	})

	errCh := make(chan error, 2)
	// PTY -> WebSocket binary frames.
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if wErr := wsConn.Write(bCtx, websocket.MessageBinary, buf[:n]); wErr != nil {
					errCh <- wErr
					return
				}
			}
			if err != nil {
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
				errCh <- err
				return
			}
			switch msgType {
			case websocket.MessageBinary:
				if _, wErr := ptmx.Write(data); wErr != nil {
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
	cancel()
	<-errCh
	if errors.Is(err1, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return err1
}
