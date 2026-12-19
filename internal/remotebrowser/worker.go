package remotebrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"
)

// WorkerBackend abstracts the browser worker process or extension bridge.
type WorkerBackend interface {
	OpenSession(ctx context.Context, req OpenRequest) (Connection, error)
	Execute(ctx context.Context, req Request) (Result, error)
	Cancel(ctx context.Context, req CancelRequest) (bool, error)
	EndLease(ctx context.Context, req EndLeaseRequest) (bool, error)
	CloseSession(ctx context.Context, sessionID string) error
	Close() error
}

type workerEnvelope struct {
	ID      string          `json:"id"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Failure        `json:"error,omitempty"`
}

// ProcessWorker manages a manifest-verified headless browser-worker process over private stdio NDJSON.
type ProcessWorker struct {
	bundleDir string

	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	pending map[string]chan workerEnvelope
	seq     int64
	closed  bool
}

func NewProcessWorker(bundleDir string) *ProcessWorker {
	return &ProcessWorker{
		bundleDir: bundleDir,
		pending:   map[string]chan workerEnvelope{},
	}
}

func (p *ProcessWorker) ensureStarted() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("browser worker closed")
	}
	if p.cmd != nil {
		return nil
	}
	verified, err := VerifyHeadlessBundle(p.bundleDir)
	if err != nil {
		return err
	}
	if verified.NodePath == "" {
		return errors.New("headless bundle requires bundled nodeBin")
	}
	cmd := exec.Command(verified.NodePath, verified.EntryPath)
	cmd.Dir = verified.Dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}
	p.cmd = cmd
	p.stdin = stdin
	go p.readLoop(stdout, cmd)
	return nil
}

func (p *ProcessWorker) readLoop(stdout io.Reader, cmd *exec.Cmd) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 8192), MaxScreenshotBytes+1<<20)
	for scanner.Scan() {
		var env workerEnvelope
		if json.Unmarshal(scanner.Bytes(), &env) != nil || env.ID == "" {
			continue
		}
		p.mu.Lock()
		ch := p.pending[env.ID]
		delete(p.pending, env.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- env
		}
	}
	_ = cmd.Wait()
	p.mu.Lock()
	if p.cmd == cmd {
		p.cmd = nil
		p.stdin = nil
	}
	for id, ch := range p.pending {
		ch <- workerEnvelope{ID: id, Error: &Failure{Code: "worker_exited", Message: "browser worker exited"}}
		delete(p.pending, id)
	}
	p.mu.Unlock()
}

func (p *ProcessWorker) call(ctx context.Context, method string, params any, out any) error {
	if err := p.ensureStarted(); err != nil {
		return err
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.stdin == nil {
		p.mu.Unlock()
		return errors.New("browser worker unavailable")
	}
	p.seq++
	id := "w-" + time.Now().Format("150405") + "-" + string(rune('a'+(p.seq%26)))
	ch := make(chan workerEnvelope, 1)
	p.pending[id] = ch
	line, err := json.Marshal(workerEnvelope{ID: id, Method: method, Params: rawParams})
	if err == nil {
		line = append(line, '\n')
		_, err = p.stdin.Write(line)
	}
	if err != nil {
		delete(p.pending, id)
		p.mu.Unlock()
		return err
	}
	p.mu.Unlock()

	select {
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return ctx.Err()
	case env := <-ch:
		if env.Error != nil {
			return errors.New(env.Error.Code + ": " + env.Error.Message)
		}
		if out != nil && len(env.Result) > 0 {
			return json.Unmarshal(env.Result, out)
		}
		return nil
	}
}

func (p *ProcessWorker) OpenSession(ctx context.Context, req OpenRequest) (Connection, error) {
	var conn Connection
	err := p.call(ctx, "openSession", req, &conn)
	return conn, err
}

func (p *ProcessWorker) Execute(ctx context.Context, req Request) (Result, error) {
	var res Result
	err := p.call(ctx, "execute", req, &res)
	return res, err
}

func (p *ProcessWorker) Cancel(ctx context.Context, req CancelRequest) (bool, error) {
	var ack CancelResult
	err := p.call(ctx, "cancel", req, &ack)
	return ack.Cancelled, err
}

func (p *ProcessWorker) EndLease(ctx context.Context, req EndLeaseRequest) (bool, error) {
	var ack EndLeaseResult
	err := p.call(ctx, "endLease", req, &ack)
	return ack.Drained, err
}

func (p *ProcessWorker) CloseSession(ctx context.Context, sessionID string) error {
	return p.call(ctx, "closeSession", CloseSessionRequest{SessionID: sessionID}, nil)
}

func (p *ProcessWorker) Close() error {
	p.mu.Lock()
	p.closed = true
	cmd := p.cmd
	stdin := p.stdin
	p.cmd = nil
	p.stdin = nil
	p.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return nil
}
