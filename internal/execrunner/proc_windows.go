//go:build windows

package execrunner

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func runProcessTree(ctx context.Context, bin string, args []string, cwd string, env []string, output io.Writer) (exitCode int, timedOut, cancelled bool, err error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return -1, false, false, err
	}
	defer windows.CloseHandle(job)

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		return -1, false, false, err
	}

	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 3 * time.Second

	if err := cmd.Start(); err != nil {
		return -1, false, false, err
	}
	if procHandle, openErr := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); openErr == nil {
		_ = windows.AssignProcessToJobObject(job, procHandle)
		_ = windows.CloseHandle(procHandle)
	}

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
		_ = windows.TerminateJobObject(job, 1)
		_ = cmd.Process.Kill()
		waitErr = <-waitCh
	}

	// Ensure any surviving descendant processes in the Job Object are terminated.
	_ = windows.TerminateJobObject(job, 1)

	if waitErr == nil {
		return 0, timedOut, cancelled, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode(), timedOut, cancelled, nil
	}
	return -1, timedOut, cancelled, waitErr
}
