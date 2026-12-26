// Package identity implements ZenMind Desktop-aligned Native OIDC authentication,
// RFC 8628 headless device authorization, permission-protected credential storage,
// and single-flight background token renewal.
package identity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/state"
)

const credentialSchemaVersion = 1

var (
	ErrNoCredentials        = errors.New("not signed in")
	ErrCredentialCorrupt    = errors.New("stored credentials are invalid or mismatched")
	ErrSessionRevoked       = errors.New("session expired or revoked; sign in again")
	ErrTemporarilyDown      = errors.New("identity provider temporarily unavailable")
	ErrSubjectMismatch      = errors.New("authenticated subject does not match expectedSubject")
	ErrIdentityChanged      = errors.New("upstream identity changed during renewal")
	ErrInvalidTokenResponse = errors.New("invalid login token response")
)

type Credentials struct {
	SchemaVersion int    `json:"schemaVersion"`
	Authority     string `json:"authority"`
	Subject       string `json:"subject"`
	AccountID     string `json:"accountId,omitempty"`
	Issuer        string `json:"issuer"`
	Audience      string `json:"audience"`
	IDToken       string `json:"idToken"`
	AccessToken   string `json:"accessToken"`
	RefreshToken  string `json:"refreshToken,omitempty"`
	Name          string `json:"name,omitempty"`
	Email         string `json:"email,omitempty"`
	ExpiresAtUnix int64  `json:"expiresAtUnix"`
}

// Authority uniquely identifies the OIDC issuer, public client, and token endpoint,
// matching zenmind-desktop's nativeOidc credentialAuthority contract.
func Authority(cfg config.AuthConfig) string {
	if cfg.AuthMode == config.AuthCookieExchange {
		return cfg.BrowserOrigin
	}
	b, _ := json.Marshal([3]string{cfg.Issuer, cfg.ClientID, cfg.TokenURL})
	return string(b)
}

// CredentialStore persists owner-only credentials without invoking OS keychains
// so background system services recover cleanly across restarts.
type CredentialStore struct {
	mu      sync.Mutex
	path    string
	pending *Credentials
}

func NewCredentialStore(stateDir string) *CredentialStore {
	return &CredentialStore{
		path: filepath.Join(stateDir, "secrets", "sso-credentials.json"),
	}
}

func (s *CredentialStore) Path() string { return s.path }

func (s *CredentialStore) Read(authority string) (*Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil {
		if err := validateStoredCredentials(*s.pending, authority); err != nil {
			return nil, err
		}
		cp := *s.pending
		return &cp, nil
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoCredentials
	}
	if err != nil {
		return nil, ErrCredentialCorrupt
	}
	var creds Credentials
	if err := jsonutil.StrictDecode(data, &creds); err != nil {
		return nil, ErrCredentialCorrupt
	}
	if err := validateStoredCredentials(creds, authority); err != nil {
		return nil, err
	}
	return &creds, nil
}

// Save keeps a rotated credential in memory even if atomic disk persistence fails,
// preventing loss of a one-time refresh token.
func (s *CredentialStore) Save(creds Credentials) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	creds.SchemaVersion = credentialSchemaVersion
	cp := creds
	s.pending = &cp
	data, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := state.WritePrivateFile(s.path, data); err != nil {
		return err
	}
	s.pending = nil
	return nil
}

func (s *CredentialStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
	err := os.Remove(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func validateStoredCredentials(c Credentials, authority string) error {
	if c.SchemaVersion != credentialSchemaVersion ||
		c.Authority != authority ||
		!jsonutil.ValidText(c.Subject, 256) ||
		c.Issuer == "" ||
		c.Audience == "" ||
		c.IDToken == "" ||
		c.AccessToken == "" {
		return ErrCredentialCorrupt
	}
	return nil
}
