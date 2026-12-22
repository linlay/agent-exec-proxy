// Package receipt persists side-effect idempotency records before execution,
// shares results across concurrent duplicate calls, rejects parameter conflicts,
// marks crash-interrupted operations unknown on restart, and blocks expired replays.
package receipt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

const receiptSchemaVersion = 1

// Keep only the replay guard through the longest permitted receipt lifetime.
// Older requests must be rejected by their original issue time, even after GC.
const maxReplayAge = config.MaxReceiptTTLHours * time.Hour
const clockSkewSeconds = 60

type Status string

const (
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
	StatusUnknown   Status = "unknown"
	StatusExpired   Status = "expired"
)

var (
	ErrConflict = errors.New("receipt conflict: same call key with different parameters")
	ErrExpired  = errors.New("receipt expired: replay rejected")
)

type Key struct {
	GatewayURL   string
	Subject      string
	SourceDevice string
	TargetDevice string
	WorkspaceID  string
	RunID        string
	ToolCallID   string
	IssuedAtUnix int64 // immutable across retries, not part of ID
}

func (k Key) ID() string {
	raw, _ := json.Marshal([7]string{
		k.GatewayURL,
		k.Subject,
		k.SourceDevice,
		k.TargetDevice,
		k.WorkspaceID,
		k.RunID,
		k.ToolCallID,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type Record struct {
	SchemaVersion int             `json:"schemaVersion"`
	KeyID         string          `json:"keyId"`
	ArgsSHA256    string          `json:"argsSha256"`
	Tool          string          `json:"tool"`
	Status        Status          `json:"status"`
	CreatedAtUnix int64           `json:"createdAtUnix"`
	UpdatedAtUnix int64           `json:"updatedAtUnix"`
	ExpiresAtUnix int64           `json:"expiresAtUnix"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	ErrorCode     string          `json:"errorCode,omitempty"`
}

type Store interface {
	Begin(ctx context.Context, key Key, tool, argsSHA256 string) (*Lease, *Record, error)
	Lookup(key Key) (Record, bool, error)
}

type inflightEntry struct {
	argsSHA256 string
	done       chan struct{}
	record     Record
	err        error
}

type Lease struct {
	store  *FileStore
	keyID  string
	record Record
	entry  *inflightEntry
	once   sync.Once
}

func (l *Lease) Finish(status Status, payload json.RawMessage, errCode string) (Record, error) {
	var out Record
	var finishErr error
	l.once.Do(func() {
		now := l.store.now().Unix()
		rec := l.record
		rec.Status = status
		rec.UpdatedAtUnix = now
		rec.Payload = append(json.RawMessage(nil), payload...)
		rec.ErrorCode = errCode

		l.store.mu.Lock()
		finishErr = l.store.writeRecordLocked(rec)
		if finishErr != nil {
			rec.Status = StatusUnknown
			rec.ErrorCode = "receipt_persist_failed"
		}
		l.entry.record = rec
		l.entry.err = finishErr
		delete(l.store.inflight, l.keyID)
		close(l.entry.done)
		l.store.mu.Unlock()
		out = rec
	})
	return out, finishErr
}

// FileStore is a pure-Go atomic per-key receipt ledger under stateDir/receipts/.
type FileStore struct {
	dir string
	ttl time.Duration
	now func() time.Time

	mu       sync.Mutex
	inflight map[string]*inflightEntry
}

func NewFileStore(stateDir string, ttl time.Duration, now func() time.Time) (*FileStore, error) {
	if ttl <= 0 {
		ttl = config.DefaultReceiptTTLHours * time.Hour
	}
	if now == nil {
		now = time.Now
	}
	dir := filepath.Join(stateDir, "receipts")
	if err := state.EnsurePrivateDir(dir); err != nil {
		return nil, fmt.Errorf("init receipt dir: %w", err)
	}
	s := &FileStore{
		dir:      dir,
		ttl:      min(ttl, maxReplayAge),
		now:      now,
		inflight: map[string]*inflightEntry{},
	}
	if err := s.sweep(context.Background(), true); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *FileStore) recordPath(keyID string) string {
	return filepath.Join(s.dir, "rcpt-"+keyID+".json")
}

// RunMaintenance bounds disk use without holding the ledger lock across a scan.
func (s *FileStore) RunMaintenance(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.sweep(ctx, false); err != nil && ctx.Err() == nil {
				slog.Warn("receipt cleanup failed", "error", err)
			}
		}
	}
}

func (s *FileStore) sweep(ctx context.Context, startup bool) error {
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		entries, err := d.ReadDir(128)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := e.Name()
			if !e.Type().IsRegular() || !strings.HasPrefix(name, "rcpt-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			id := name[5 : len(name)-5]
			if len(id) != 64 {
				continue
			}
			if err := s.maintainRecord(id, startup); err != nil {
				return err
			}
		}
	}
}

func (s *FileStore) maintainRecord(id string, startup bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] != nil {
		return nil
	}
	rec, found, err := s.readRecordLocked(id)
	// Preserve unreadable records so Begin still fails closed.
	if err != nil || !found {
		return nil
	}
	now := s.now()
	switch {
	case now.Unix() >= rec.ExpiresAtUnix && now.Unix() >= rec.CreatedAtUnix+int64(maxReplayAge/time.Second)+clockSkewSeconds:
		return os.Remove(s.recordPath(id))
	case now.Unix() >= rec.ExpiresAtUnix && rec.Status != StatusExpired:
		rec.Status = StatusExpired
		rec.Payload = nil
		rec.ErrorCode = "receipt_expired"
	case startup && rec.Status == StatusRunning:
		rec.Status = StatusUnknown
		rec.ErrorCode = "interrupted_by_restart"
	default:
		return nil
	}
	rec.UpdatedAtUnix = now.Unix()
	return s.writeRecordLocked(rec)
}

func (s *FileStore) readRecordLocked(keyID string) (Record, bool, error) {
	data, err := os.ReadFile(s.recordPath(keyID))
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var rec Record
	if err := jsonutil.StrictDecode(data, &rec); err != nil || rec.SchemaVersion != receiptSchemaVersion || rec.KeyID != keyID {
		return Record{}, false, errors.New("corrupt receipt record")
	}
	return rec, true, nil
}

func (s *FileStore) writeRecordLocked(rec Record) error {
	rec.SchemaVersion = receiptSchemaVersion
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return state.WritePrivateFile(s.recordPath(rec.KeyID), raw)
}

func (s *FileStore) Begin(ctx context.Context, key Key, tool, argsSHA256 string) (*Lease, *Record, error) {
	keyID := key.ID()
	s.mu.Lock()
	if in, ok := s.inflight[keyID]; ok {
		if in.argsSHA256 != argsSHA256 {
			s.mu.Unlock()
			return nil, nil, ErrConflict
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-in.done:
			if in.err != nil {
				return nil, nil, in.err
			}
			rec := in.record
			return nil, &rec, nil
		}
	}

	existing, found, err := s.readRecordLocked(keyID)
	if err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	now := s.now()
	if key.IssuedAtUnix <= now.Add(-s.ttl).Unix() || key.IssuedAtUnix > now.Unix()+clockSkewSeconds {
		s.mu.Unlock()
		return nil, nil, ErrExpired
	}
	if found {
		if existing.ArgsSHA256 != argsSHA256 {
			s.mu.Unlock()
			return nil, nil, ErrConflict
		}
		if existing.Status == StatusExpired || now.Unix() >= existing.ExpiresAtUnix {
			if existing.Status != StatusExpired {
				existing.Status = StatusExpired
				existing.Payload = nil
				existing.ErrorCode = "receipt_expired"
				existing.UpdatedAtUnix = now.Unix()
				_ = s.writeRecordLocked(existing)
			}
			s.mu.Unlock()
			return nil, nil, ErrExpired
		}
		s.mu.Unlock()
		return nil, &existing, nil
	}

	rec := Record{
		SchemaVersion: receiptSchemaVersion,
		KeyID:         keyID,
		ArgsSHA256:    argsSHA256,
		Tool:          tool,
		Status:        StatusRunning,
		CreatedAtUnix: now.Unix(),
		UpdatedAtUnix: now.Unix(),
		ExpiresAtUnix: now.Add(s.ttl).Unix(),
	}
	if err := s.writeRecordLocked(rec); err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	entry := &inflightEntry{
		argsSHA256: argsSHA256,
		done:       make(chan struct{}),
	}
	s.inflight[keyID] = entry
	s.mu.Unlock()

	return &Lease{
		store:  s,
		keyID:  keyID,
		record: rec,
		entry:  entry,
	}, nil, nil
}

func (s *FileStore) Lookup(key Key) (Record, bool, error) {
	keyID := key.ID()
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, found, err := s.readRecordLocked(keyID)
	if err != nil || !found {
		return Record{}, found, err
	}
	if _, active := s.inflight[keyID]; active {
		rec.Status = StatusRunning
		return rec, true, nil
	}
	if rec.Status != StatusExpired && s.now().Unix() >= rec.ExpiresAtUnix {
		rec.Status = StatusExpired
		rec.Payload = nil
		rec.ErrorCode = "receipt_expired"
	}
	return rec, true, nil
}
