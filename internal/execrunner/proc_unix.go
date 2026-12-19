//go:build unix

package execrunner

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"syscall"
	"time"
)

func runProcessTree(ctx context.Context, bin string, args []string, cwd string, env []string, output io.Writer) (exitCode int, timedOut, cancelled bool, err error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 3 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		return -1, false, false, err
	}
	pgid := cmd.Process.Pid
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancelled = errors.Is(ctx.Err(), context.Canceled)
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		grace := time.NewTimer(2 * time.Second)
		select {
		case waitErr = <-waitCh:
			grace.Stop()
		case <-grace.C:
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			waitErr = <-waitCh
		}
	}

	// Best-effort cleanup of any surviving descendant in the process group.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)

	if waitErr == nil {
		return 0, timedOut, cancelled, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode(), timedOut, cancelled, nil
	}
	return -1, timedOut, cancelled, waitErr
}
