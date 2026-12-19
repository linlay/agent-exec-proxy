package consent

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/state"
)

// AuditEntry records sanitized security metadata without secrets, keystrokes, or file content.
type AuditEntry struct {
	Timestamp string `json:"timestamp"`
	Event     string `json:"event"`
	Kind      Kind   `json:"kind,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	GrantID   string `json:"grantId,omitempty"`
	Subject   string `json:"subject,omitempty"`
	DeviceID  string `json:"deviceId,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Target    string `json:"target,omitempty"`
	Outcome   string `json:"outcome"`
	Detail    string `json:"detail,omitempty"`
}

type AuditLogger struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

func NewAuditLogger(stateDir string, now func() time.Time) *AuditLogger {
	if now == nil {
		now = time.Now
	}
	return &AuditLogger{
		path: filepath.Join(stateDir, "audit", "audit.jsonl"),
		now:  now,
	}
}

func (a *AuditLogger) Path() string { return a.path }

func (a *AuditLogger) Record(e AuditEntry) {
	if a == nil {
		return
	}
	if e.Timestamp == "" {
		e.Timestamp = a.now().UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := state.EnsurePrivateDir(filepath.Dir(a.path)); err != nil {
		return
	}
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(raw)
	_ = f.Close()
	_ = state.RestrictFileOwner(a.path)
}

func (a *AuditLogger) Tail(limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.Open(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return []AuditEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []AuditEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	for scanner.Scan() {
		var item AuditEntry
		if json.Unmarshal(scanner.Bytes(), &item) == nil {
			entries = append(entries, item)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}
