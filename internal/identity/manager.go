package identity

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

type Status string

const (
	StatusSignedOut              Status = "signed_out"
	StatusAuthenticated          Status = "authenticated"
	StatusTemporarilyUnavailable Status = "temporarily_unavailable"
)

type Snapshot struct {
	Status        Status `json:"status"`
	Subject       string `json:"subject,omitempty"`
	Name          string `json:"name,omitempty"`
	Email         string `json:"email,omitempty"`
	Issuer        string `json:"issuer,omitempty"`
	ExpiresAtUnix int64  `json:"expiresAtUnix,omitempty"`
	HasRefresh    bool   `json:"hasRefreshToken"`
}

// Manager owns runtime credential restoration, single-flight proactive renewal,
// expiry withdrawal, and change notifications for the Link client.
type Manager struct {
	authCfg         config.AuthConfig
	expectedSubject string
	store           *CredentialStore
	httpClient      *http.Client
	logger          *slog.Logger
	now             func() time.Time

	mu      sync.Mutex
	status  Status
	current *Credentials
	flight  *refreshFlight
	changes chan struct{}
}

type refreshFlight struct {
	done  chan struct{}
	creds Credentials
	err   error
}

type ManagerOptions struct {
	HTTPClient      *http.Client
	ExpectedSubject string
	Logger          *slog.Logger
	Now             func() time.Time
}

func NewManager(authCfg config.AuthConfig, store *CredentialStore, opts ManagerOptions) *Manager {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		authCfg:         authCfg,
		expectedSubject: opts.ExpectedSubject,
		store:           store,
		httpClient:      noRedirectClient(opts.HTTPClient),
		logger:          logger,
		now:             nowFn,
		status:          StatusSignedOut,
		changes:         make(chan struct{}, 1),
	}
}

func (m *Manager) Changes() <-chan struct{} { return m.changes }

func (m *Manager) notify() {
	select {
	case m.changes <- struct{}{}:
	default:
	}
}

// Restore loads persisted credentials and ensures a non-expired business access token.
func (m *Manager) Restore(ctx context.Context) error {
	creds, err := m.store.Read(Authority(m.authCfg))
	if err != nil {
		m.mu.Lock()
		m.status = StatusSignedOut
		m.current = nil
		m.mu.Unlock()
		return err
	}
	if m.expectedSubject != "" && creds.Subject != m.expectedSubject {
		m.mu.Lock()
		m.status = StatusSignedOut
		m.current = nil
		m.mu.Unlock()
		return ErrSubjectMismatch
	}
	m.mu.Lock()
	m.current = creds
	now := m.now()
	expired := creds.ExpiresAtUnix <= now.Unix()
	nearExpiry := renewalAt(*creds, now).Before(now) || renewalAt(*creds, now).Equal(now)
	if !expired {
		m.status = StatusAuthenticated
	} else {
		m.status = StatusTemporarilyUnavailable
	}
	m.mu.Unlock()

	if expired || nearExpiry {
		if creds.RefreshToken != "" {
			if _, err := m.Refresh(ctx); err != nil {
				if expired {
					return err
				}
				// Still valid until exp; keep current token active and retry in background.
				return nil
			}
		} else if expired {
			m.signOut(false)
			return ErrSessionRevoked
		}
	}
	return nil
}

// RunMaintenance proactively renews credentials before expiry and withdraws expired tokens.
func (m *Manager) RunMaintenance(ctx context.Context) {
	for {
		wait, action := m.nextSchedule()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			switch action {
			case "renew":
				if _, err := m.Refresh(ctx); err != nil {
					m.logger.Warn("SSO background renewal failed", "status", m.Snapshot().Status)
				}
			case "expire":
				m.withdrawIfExpired()
			case "retry":
				if _, err := m.Refresh(ctx); err != nil {
					m.logger.Warn("SSO recovery retry failed", "status", m.Snapshot().Status)
				}
			}
		}
	}
}

func (m *Manager) nextSchedule() (time.Duration, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.current == nil {
		return 30 * time.Second, "idle"
	}
	exp := time.Unix(m.current.ExpiresAtUnix, 0)
	if !exp.After(now) {
		if m.status == StatusAuthenticated {
			return time.Millisecond, "expire"
		}
		if m.current.RefreshToken != "" && m.status == StatusTemporarilyUnavailable {
			return 15 * time.Second, "retry"
		}
		return 30 * time.Second, "idle"
	}
	renewAt := renewalAt(*m.current, now)
	if m.current.RefreshToken != "" && renewAt.After(now) {
		return renewAt.Sub(now), "renew"
	}
	if m.current.RefreshToken != "" && !renewAt.After(now) {
		return 15 * time.Second, "renew"
	}
	return exp.Sub(now), "expire"
}

func renewalAt(creds Credentials, now time.Time) time.Time {
	exp := time.Unix(creds.ExpiresAtUnix, 0)
	lifetime := 75 * time.Minute
	if claims, err := ParseClaimsUnverified(creds.AccessToken); err == nil && claims.HasIAT && claims.IssuedAt < creds.ExpiresAtUnix {
		lifetime = time.Duration(creds.ExpiresAtUnix-claims.IssuedAt) * time.Second
	}
	skew := min(15*time.Minute, time.Duration(float64(lifetime)*0.2))
	if skew < time.Second {
		skew = time.Second
	}
	_ = now
	return exp.Add(-skew)
}

func (m *Manager) withdrawIfExpired() {
	m.mu.Lock()
	changed := false
	if m.current != nil && m.current.ExpiresAtUnix <= m.now().Unix() && m.status == StatusAuthenticated {
		if m.current.RefreshToken == "" {
			m.status = StatusSignedOut
			m.current = nil
		} else {
			m.status = StatusTemporarilyUnavailable
		}
		changed = true
	}
	m.mu.Unlock()
	if changed {
		m.notify()
	}
}

// CurrentToken returns the active non-expired business access token and subject.
func (m *Manager) CurrentToken() (accessToken, subject string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status != StatusAuthenticated || m.current == nil {
		return "", "", false
	}
	if m.current.ExpiresAtUnix <= m.now().Unix() {
		return "", "", false
	}
	return m.current.AccessToken, m.current.Subject, true
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := Snapshot{Status: m.status}
	if m.current != nil {
		snap.Subject = m.current.Subject
		snap.Name = m.current.Name
		snap.Email = m.current.Email
		snap.Issuer = m.current.Issuer
		snap.ExpiresAtUnix = m.current.ExpiresAtUnix
		snap.HasRefresh = m.current.RefreshToken != ""
	}
	return snap
}

// Refresh executes a single-flight token renewal.
func (m *Manager) Refresh(ctx context.Context) (Credentials, error) {
	m.mu.Lock()
	if m.flight != nil {
		f := m.flight
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return Credentials{}, ctx.Err()
		case <-f.done:
			return f.creds, f.err
		}
	}
	var prev *Credentials
	if loaded, readErr := m.store.Read(Authority(m.authCfg)); readErr == nil {
		prev = loaded
	} else if m.current != nil {
		cp := *m.current
		prev = &cp
	}
	f := &refreshFlight{done: make(chan struct{})}
	m.flight = f
	m.mu.Unlock()

	next, err := refreshTokens(ctx, m.httpClient, m.store, m.authCfg, m.expectedSubject, prev, m.now())

	m.mu.Lock()
	if err == nil {
		cp := next
		m.current = &cp
		m.status = StatusAuthenticated
	} else if errors.Is(err, ErrSessionRevoked) || errors.Is(err, ErrSubjectMismatch) || errors.Is(err, ErrIdentityChanged) {
		m.current = nil
		m.status = StatusSignedOut
		_ = m.store.Clear()
	} else {
		// Transient failure: keep any rotated refresh token saved in store, withdraw only if access token already expired.
		if latest, readErr := m.store.Read(Authority(m.authCfg)); readErr == nil && m.current != nil && latest.RefreshToken != "" {
			m.current.RefreshToken = latest.RefreshToken
		}
		if m.current == nil || m.current.ExpiresAtUnix <= m.now().Unix() {
			m.status = StatusTemporarilyUnavailable
		}
	}
	f.creds, f.err = next, err
	close(f.done)
	m.flight = nil
	m.mu.Unlock()

	m.notify()
	return next, err
}

func (m *Manager) signOut(clearDisk bool) {
	m.mu.Lock()
	m.status = StatusSignedOut
	m.current = nil
	m.mu.Unlock()
	if clearDisk {
		_ = m.store.Clear()
	}
	m.notify()
}

// Logout revokes the remote refresh token when configured and clears local credentials.
func (m *Manager) Logout(ctx context.Context) error {
	var rt string
	m.mu.Lock()
	if m.current != nil {
		rt = m.current.RefreshToken
	}
	m.mu.Unlock()
	if rt == "" {
		if stored, err := m.store.Read(Authority(m.authCfg)); err == nil {
			rt = stored.RefreshToken
		}
	}
	revokeErr := revokeRefreshToken(ctx, m.httpClient, m.authCfg, rt)
	m.signOut(true)
	return revokeErr
}
