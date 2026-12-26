// Package execrunner executes bounded, non-interactive foreground shell commands
// confined to a workspace directory with cross-platform process-tree cleanup and OS sandboxing.
package execrunner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

const maxCommandChars = 16000

type ShellFacts struct {
	Dialect          string   `json:"dialect"`
	ExecutableName   string   `json:"executableName,omitempty"`
	ExecutableSHA256 string   `json:"executableSha256,omitempty"`
	Version          string   `json:"version,omitempty"`
	ArgsTemplate     []string `json:"argsTemplate,omitempty"`
	Available        bool     `json:"available"`
}

type SandboxFacts struct {
	FSReadIsolated  bool   `json:"fsReadIsolated"`
	FSWriteIsolated bool   `json:"fsWriteIsolated"`
	Backend         string `json:"backend"`
	Available       bool   `json:"available"`
	Policy          string `json:"policy"`
	Enforced        bool   `json:"enforced"`
	Detail          string `json:"detail,omitempty"`
}

type RuntimeFacts struct {
	OS             string       `json:"os"`
	Arch           string       `json:"arch"`
	DefaultCWD     string       `json:"defaultCwd"`
	Shell          ShellFacts   `json:"shell"`
	Sandbox        SandboxFacts `json:"sandbox"`
	MaxWriteBytes  int          `json:"maxWriteBytes,omitempty"`
	MaxTimeoutSecs int          `json:"maxTimeoutSeconds"`
	MaxOutputBytes int          `json:"maxOutputBytes"`
	MaxConcurrency int          `json:"maxConcurrency"`
}

type ExecArgs struct {
	Command        string `json:"command"`
	CWD            string `json:"cwd,omitempty"`
	TimeoutSeconds *int   `json:"timeoutSeconds,omitempty"`
}

type ExecResult struct {
	Result     workspace.Result `json:"result"`
	TimedOut   bool             `json:"timedOut,omitempty"`
	Cancelled  bool             `json:"cancelled,omitempty"`
	Truncated  bool             `json:"truncated,omitempty"`
	DurationMS int64            `json:"durationMs"`
	Shell      string           `json:"shell,omitempty"`
	Sandbox    string           `json:"sandbox,omitempty"`
	CWD        string           `json:"cwd,omitempty"`
}

type shellSpec struct {
	executable string
	facts      ShellFacts
}

type sandboxSpec struct {
	binary string
	facts  SandboxFacts
}

type Runner struct {
	cfg           config.ExecConfig
	workspaceRoot string
	stateDir      string
	configPath    string
	shell         shellSpec
	sandbox       sandboxSpec
}

func New(cfg config.ExecConfig, workspaceRoot, stateDir, configPath string) *Runner {
	if cfg.MaxTimeoutSeconds <= 0 {
		cfg.MaxTimeoutSeconds = config.DefaultExecTimeoutSeconds
	}
	if cfg.MaxOutputBytes <= 0 {
		cfg.MaxOutputBytes = config.DefaultExecOutputBytes
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = config.DefaultExecConcurrency
	}
	if cfg.Sandbox.Policy == "" {
		cfg.Sandbox.Policy = config.SandboxPolicyRequired
	}
	sh := probeShell(cfg.Shell)
	sb := probeSandbox(cfg.Sandbox.Policy)
	return &Runner{
		cfg:           cfg,
		workspaceRoot: workspaceRoot,
		stateDir:      stateDir,
		configPath:    configPath,
		shell:         sh,
		sandbox:       sb,
	}
}

func (r *Runner) Facts() RuntimeFacts {
	sandbox := r.sandbox.facts
	sandbox.FSReadIsolated = r.isolated()
	sandbox.FSWriteIsolated = r.isolated()
	return RuntimeFacts{
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		DefaultCWD:     "@workspace",
		Shell:          r.shell.facts,
		Sandbox:        sandbox,
		MaxTimeoutSecs: r.cfg.MaxTimeoutSeconds,
		MaxOutputBytes: r.cfg.MaxOutputBytes,
		MaxConcurrency: r.cfg.MaxConcurrency,
	}
}

func (r *Runner) isolated() bool {
	sb := r.sandbox.facts
	return sb.Available && sb.Enforced && sb.Policy == config.SandboxPolicyRequired &&
		(sb.Backend == "seatbelt" || sb.Backend == "bwrap")
}

// RemoteAvailable is stricter than legacy local policy. Never negotiate
// unsandboxed commands, or execute a shell changed since the runner probe.
func (r *Runner) RemoteAvailable() bool {
	ok, _ := r.Available()
	return ok && r.isolated() && r.shell.facts.ExecutableSHA256 != "" &&
		fileSHA256(r.shell.executable) == r.shell.facts.ExecutableSHA256
}

// Available reports whether foreground execution is enabled and satisfies local shell and sandbox policy.
func (r *Runner) Available() (bool, string) {
	if !r.cfg.Enabled {
		return false, "exec_disabled"
	}
	if !r.shell.facts.Available {
		return false, "shell_unavailable"
	}
	if r.cfg.Sandbox.Policy == config.SandboxPolicyRequired && !r.sandbox.facts.Available {
		return false, "sandbox_unavailable"
	}
	return true, ""
}

func (r *Runner) Execute(ctx context.Context, root *os.Root, args ExecArgs) ExecResult {
	start := time.Now()
	if ok, code := r.Available(); !ok {
		return ExecResult{
			Result:     workspace.Result{ExitCode: -1, Error: code},
			DurationMS: time.Since(start).Milliseconds(),
		}
	}
	if errCode := validateCommandText(args.Command); errCode != "" {
		return ExecResult{
			Result:     workspace.Result{ExitCode: -1, Error: errCode},
			DurationMS: time.Since(start).Milliseconds(),
		}
	}
	hostCWD, logicalCWD, ok := workspace.ResolveSubdir(root, args.CWD)
	if !ok {
		return ExecResult{
			Result:     workspace.Result{ExitCode: -1, Error: "invalid_cwd"},
			DurationMS: time.Since(start).Milliseconds(),
		}
	}

	timeoutSecs := r.cfg.MaxTimeoutSeconds
	if args.TimeoutSeconds != nil {
		if *args.TimeoutSeconds < 1 {
			return ExecResult{
				Result:     workspace.Result{ExitCode: -1, Error: "invalid_timeout"},
				DurationMS: time.Since(start).Milliseconds(),
			}
		}
		timeoutSecs = min(timeoutSecs, *args.TimeoutSeconds)
	}
	timeoutSecs = min(timeoutSecs, config.MaxExecTimeoutSeconds)

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSecs)*time.Second)
	defer cancel()

	tempDir, err := os.MkdirTemp("", "exec-proxy-run-*")
	if err != nil {
		return ExecResult{
			Result:     workspace.Result{ExitCode: -1, Error: "exec_setup_failed"},
			DurationMS: time.Since(start).Milliseconds(),
		}
	}
	defer os.RemoveAll(tempDir)
	if resolved, err := filepath.EvalSymlinks(tempDir); err == nil {
		tempDir = resolved
	}

	execBin := r.shell.executable
	execArgs := append(append([]string(nil), r.shell.facts.ArgsTemplate...), args.Command)
	sandboxUsed := "none"
	if r.cfg.Sandbox.Policy != config.SandboxPolicyOff && r.sandbox.facts.Available {
		wrappedBin, wrappedArgs, err := r.wrapWithSandbox(execBin, execArgs, hostCWD, tempDir)
		if err != nil {
			if r.cfg.Sandbox.Policy == config.SandboxPolicyRequired {
				return ExecResult{
					Result:     workspace.Result{ExitCode: -1, Error: "sandbox_unavailable"},
					DurationMS: time.Since(start).Milliseconds(),
				}
			}
		} else {
			execBin, execArgs = wrappedBin, wrappedArgs
			sandboxUsed = r.sandbox.facts.Backend
		}
	}

	env := buildSanitizedEnv(tempDir)
	buf := newBoundedOutput(r.cfg.MaxOutputBytes)
	exitCode, timedOut, cancelled, runErr := runProcessTree(runCtx, execBin, execArgs, hostCWD, env, buf)
	output, truncated := buf.String()

	res := ExecResult{
		Result: workspace.Result{
			ExitCode: exitCode,
			Output:   output,
		},
		TimedOut:   timedOut,
		Cancelled:  cancelled,
		Truncated:  truncated,
		DurationMS: time.Since(start).Milliseconds(),
		Shell:      r.shell.facts.Dialect,
		Sandbox:    sandboxUsed,
		CWD:        logicalCWD,
	}
	switch {
	case timedOut:
		res.Result.ExitCode = -1
		res.Result.Error = "exec_timeout"
	case cancelled:
		res.Result.ExitCode = -1
		res.Result.Error = "exec_cancelled"
	case runErr != nil && exitCode == -1:
		res.Result.Error = "exec_failed"
	}
	return res
}

func validateCommandText(cmd string) string {
	if strings.TrimSpace(cmd) == "" {
		return "missing_command"
	}
	if len(cmd) > maxCommandChars {
		return "command_too_long"
	}
	if !utf8.ValidString(cmd) || strings.IndexByte(cmd, 0) >= 0 {
		return "invalid_command"
	}
	for _, r := range cmd {
		// Reject Unicode bidirectional override/isolate controls and dangerous control chars.
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F {
			return "command_security_blocked"
		}
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return "command_security_blocked"
		}
	}
	return ""
}

func buildSanitizedEnv(tempDir string) []string {
	allow := []string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "USER", "LOGNAME"}
	if runtime.GOOS == "windows" {
		allow = append(allow, "USERPROFILE", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "OS", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE")
	}
	env := make([]string, 0, len(allow)+4)
	for _, key := range allow {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	env = append(env,
		"HOME="+tempDir,
		"TMPDIR="+tempDir,
		"TEMP="+tempDir,
		"TMP="+tempDir,
	)
	return env
}

func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

type boundedOutput struct {
	mu        sync.Mutex
	max       int
	buf       bytes.Buffer
	truncated bool
}

func newBoundedOutput(maxBytes int) *boundedOutput {
	return &boundedOutput{max: maxBytes}
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.max - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *boundedOutput) String() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw := b.buf.Bytes()
	// Trim any trailing incomplete UTF-8 rune caused by truncation.
	for len(raw) > 0 && !utf8.Valid(raw) {
		raw = raw[:len(raw)-1]
		b.truncated = true
	}
	return string(raw), b.truncated
}

var _ = errors.New
var _ = fmt.Sprintf
