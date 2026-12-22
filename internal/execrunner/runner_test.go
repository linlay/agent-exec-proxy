package execrunner

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func TestRunnerDisabledAndValidation(t *testing.T) {
	ws := t.TempDir()
	st := t.TempDir()
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	disabled := New(config.ExecConfig{Enabled: false}, ws, st, "")
	if ok, code := disabled.Available(); ok || code != "exec_disabled" {
		t.Fatalf("expected exec_disabled, got ok=%t code=%q", ok, code)
	}
	if res := disabled.Execute(t.Context(), root, ExecArgs{Command: "echo hi"}); res.Result.Error != "exec_disabled" {
		t.Fatalf("expected exec_disabled, got %+v", res)
	}

	runner := New(config.ExecConfig{
		Enabled:           true,
		MaxTimeoutSeconds: 10,
		MaxOutputBytes:    4096,
		Sandbox:           config.SandboxConfig{Policy: config.SandboxPolicyBestEffort},
	}, ws, st, "")
	if res := runner.Execute(t.Context(), root, ExecArgs{Command: "   "}); res.Result.Error != "missing_command" {
		t.Fatalf("expected missing_command, got %+v", res)
	}
	if res := runner.Execute(t.Context(), root, ExecArgs{Command: "echo \u202e"}); res.Result.Error != "command_security_blocked" {
		t.Fatalf("expected command_security_blocked, got %+v", res)
	}
	if res := runner.Execute(t.Context(), root, ExecArgs{Command: "echo hi", CWD: "../"}); res.Result.Error != "invalid_cwd" {
		t.Fatalf("expected invalid_cwd, got %+v", res)
	}
}

func TestRunnerExecuteOutputTruncationCancelAndSanitizedEnv(t *testing.T) {
	ws := t.TempDir()
	st := t.TempDir()
	secretFile := filepath.Join(st, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUPER_SECRET_API_KEY", "should-not-leak")

	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	policy := config.SandboxPolicyBestEffort
	if runtime.GOOS == "darwin" {
		policy = config.SandboxPolicyRequired
	}
	runner := New(config.ExecConfig{
		Enabled:           true,
		MaxTimeoutSeconds: 10,
		MaxOutputBytes:    128,
		Sandbox:           config.SandboxConfig{Policy: policy},
	}, ws, st, "")

	// 1. Basic command + env sanitization.
	cmd := "printf 'hello-%s' \"${SUPER_SECRET_API_KEY:-none}\""
	if runtime.GOOS == "windows" {
		cmd = "Write-Output \"hello-$($env:SUPER_SECRET_API_KEY)\""
	}
	res := runner.Execute(t.Context(), root, ExecArgs{Command: cmd})
	if res.Result.ExitCode != 0 || strings.Contains(res.Result.Output, "should-not-leak") || !strings.Contains(res.Result.Output, "hello-") {
		t.Fatalf("unexpected basic exec result: %+v", res)
	}

	// 2. Output truncation bounded to MaxOutputBytes.
	truncCmd := "i=0; while [ $i -lt 50 ]; do printf '0123456789'; i=$((i+1)); done"
	if runtime.GOOS == "windows" {
		truncCmd = "'0123456789' * 50"
	}
	trunc := runner.Execute(t.Context(), root, ExecArgs{Command: truncCmd})
	if !trunc.Truncated || len(trunc.Result.Output) > 128 {
		t.Fatalf("expected truncated output <= 128 bytes, got len=%d truncated=%t", len(trunc.Result.Output), trunc.Truncated)
	}

	// 3. Cancellation terminates process tree promptly.
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	sleepCmd := "sleep 10"
	if runtime.GOOS == "windows" {
		sleepCmd = "Start-Sleep -Seconds 10"
	}
	start := time.Now()
	cancelled := runner.Execute(ctx, root, ExecArgs{Command: sleepCmd})
	if !cancelled.Cancelled || cancelled.Result.Error != "exec_cancelled" || time.Since(start) > 5*time.Second {
		t.Fatalf("expected prompt cancellation, got %+v in %s", cancelled, time.Since(start))
	}

	// Exercise the actual enforced sandbox, using only temporary fixture files.
	if runner.Facts().Sandbox.Enforced {
		inside := runner.Execute(t.Context(), root, ExecArgs{Command: "printf OK > inside.txt && cat inside.txt"})
		if inside.Result.ExitCode != 0 || !strings.Contains(inside.Result.Output, "OK") {
			t.Fatalf("workspace unavailable: %+v", inside)
		}
		if runtime.GOOS == "darwin" {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			testPort := listener.Addr().(*net.TCPAddr).Port
			res := runner.Execute(t.Context(), root, ExecArgs{Command: fmt.Sprintf("/usr/bin/nc -z -w 1 127.0.0.1 %d", testPort)})
			if res.Result.ExitCode == 0 {
				t.Fatal("sandbox allowed local TCP")
			}
		}
		readSecret := runner.Execute(t.Context(), root, ExecArgs{Command: "cat " + secretFile})
		if readSecret.Result.ExitCode == 0 || strings.Contains(readSecret.Result.Output, "TOP_SECRET") {
			t.Fatalf("sandbox failed to block reading stateDir: %+v", readSecret)
		}
		outsidePath := filepath.Join(t.TempDir(), "outside.txt")
		if err := os.WriteFile(outsidePath, []byte("OUTSIDE_MARKER"), 0600); err != nil {
			t.Fatal(err)
		}
		read := runner.Execute(t.Context(), root, ExecArgs{Command: "cat " + outsidePath})
		if read.Result.ExitCode == 0 || strings.Contains(read.Result.Output, "OUTSIDE_MARKER") {
			t.Fatal("sandbox allowed reading a file outside workspace")
		}
		writeOutside := runner.Execute(t.Context(), root, ExecArgs{Command: "echo nope > " + outsidePath})
		if writeOutside.Result.ExitCode == 0 {
			t.Fatalf("sandbox failed to block writing outside workspace: %+v", writeOutside)
		}
	}
}
