package consent

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/state"
)

const auditMaxBytes = 8 << 20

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
	if len(raw) >= auditMaxBytes {
		return
	}
	raw = append(raw, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := state.EnsurePrivateDir(filepath.Dir(a.path)); err != nil {
		return
	}
	// Keep one generation. Rename before opening so CLI readers see complete lines.
	if st, err := os.Stat(a.path); err == nil && st.Size()+int64(len(raw)) > auditMaxBytes {
		if err := os.Rename(a.path, a.path+".1"); err != nil {
			return
		}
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
	var entries []AuditEntry
	// Scan oldest first and retain only the requested suffix in a ring.
	next := 0
	for _, path := range []string{a.path + ".1", a.path} {
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 4096), auditMaxBytes)
		for scanner.Scan() {
			var item AuditEntry
			if json.Unmarshal(scanner.Bytes(), &item) != nil {
				continue
			}
			if len(entries) < limit {
				entries = append(entries, item)
			} else {
				entries[next] = item
				next = (next + 1) % limit
			}
		}
		_ = f.Close()
		if err := scanner.Err(); err != nil {
			return nil, err
		}
	}
	if next != 0 {
		slices.Reverse(entries[:next])
		slices.Reverse(entries[next:])
		slices.Reverse(entries)
	}
	return entries, nil
}
