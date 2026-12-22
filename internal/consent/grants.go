// Package consent implements three-layer authorization, time-bounded local grants,
// active remote session tracking with millisecond kill-switch, local control IPC,
// and sanitized audit logging for Phase 2-4 remote capabilities.
package consent

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

type Kind string

const (
	KindDesktop  Kind = "desktop"
	KindTransfer Kind = "transfer"
	KindSSH      Kind = "ssh"
	KindBrowser  Kind = "browser"
	KindComputer Kind = "computer"
)

func ValidKind(k Kind) bool {
	return slices.Contains([]Kind{KindDesktop, KindTransfer, KindSSH, KindBrowser, KindComputer}, k)
}

type Grant struct {
	ID            string `json:"id"`
	Kind          Kind   `json:"kind"`
	DeviceID      string `json:"deviceId"`
	Mode          string `json:"mode,omitempty"`
	User          string `json:"user,omitempty"`
	App           string `json:"app,omitempty"`
	CreatedAtUnix int64  `json:"createdAtUnix"`
	ExpiresAtUnix int64  `json:"expiresAtUnix"`
	Note          string `json:"note,omitempty"`
}

type grantFile struct {
	SchemaVersion int     `json:"schemaVersion"`
	Grants        []Grant `json:"grants"`
}

type GrantStore struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

func NewGrantStore(stateDir string, now func() time.Time) *GrantStore {
	if now == nil {
		now = time.Now
	}
	return &GrantStore{
		path: filepath.Join(stateDir, "grants.json"),
		now:  now,
	}
}

func (s *GrantStore) loadLocked() ([]Grant, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc grantFile
	if err := jsonutil.StrictDecode(data, &doc); err != nil || doc.SchemaVersion != 1 {
		return nil, errors.New("corrupt grants store")
	}
	return doc.Grants, nil
}

func (s *GrantStore) saveLocked(grants []Grant) error {
	doc := grantFile{SchemaVersion: 1, Grants: grants}
	if doc.Grants == nil {
		doc.Grants = []Grant{}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return state.WritePrivateFile(s.path, raw)
}

func (s *GrantStore) Add(g Grant, ttl time.Duration) (Grant, error) {
	if g.Kind == KindSSH && (g.User == "" || g.User == "root" || (g.Mode != "" && g.Mode != "pty")) {
		return Grant{}, errors.New("PTY grant requires a non-root user and mode pty")
	}
	if !ValidKind(g.Kind) || !jsonutil.ValidDeviceID(g.DeviceID) || ttl <= 0 || ttl > 7*24*time.Hour {
		return Grant{}, errors.New("invalid grant parameters")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grants, err := s.loadLocked()
	if err != nil {
		return Grant{}, err
	}
	now := s.now()
	g.ID = "gr-" + rand.Text()[:12]
	g.CreatedAtUnix = now.Unix()
	g.ExpiresAtUnix = now.Add(ttl).Unix()
	grants = append(grants, g)
	if err := s.saveLocked(grants); err != nil {
		return Grant{}, err
	}
	return g, nil
}

func (s *GrantStore) Revoke(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grants, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	before := len(grants)
	grants = slices.DeleteFunc(grants, func(g Grant) bool { return g.ID == id })
	if len(grants) == before {
		return false, nil
	}
	return true, s.saveLocked(grants)
}

func (s *GrantStore) List(includeExpired bool) ([]Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grants, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	now := s.now().Unix()
	out := make([]Grant, 0, len(grants))
	for _, g := range grants {
		if !includeExpired && g.ExpiresAtUnix <= now {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

func (s *GrantStore) Match(req AuthRequest) (Grant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grants, err := s.loadLocked()
	if err != nil {
		return Grant{}, false
	}
	now := s.now().Unix()
	for _, g := range grants {
		if g.ExpiresAtUnix <= now {
			continue
		}
		if g.Kind != req.Kind || g.DeviceID != req.DeviceID {
			continue
		}
		if !modeMatches(g.Kind, g.Mode, req.Mode) {
			continue
		}
		if g.User != "" && g.User != req.User {
			continue
		}
		if g.Kind == KindSSH && g.User != req.User {
			continue
		}
		if g.App != "" && g.App != req.App {
			continue
		}
		return g, true
	}
	return Grant{}, false
}

func modeMatches(kind Kind, granted, requested string) bool {
	if granted == "" || granted == requested {
		return true
	}
	switch kind {
	case KindDesktop:
		// Control grant subsumes view_only.
		return granted == "control" && requested == "view_only"
	case KindTransfer:
		return granted == "both" && (requested == "upload" || requested == "download" || requested == "list")
	default:
		return false
	}
}
