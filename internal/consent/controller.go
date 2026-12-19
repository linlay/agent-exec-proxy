package consent

import (
	"context"
	"crypto/rand"
	"errors"
	"sort"
	"sync"
	"time"
)

var (
	ErrConsentRequired = errors.New("explicit local user consent or pre-issued grant required")
	ErrUserRejected    = errors.New("remote request rejected by local user")
	ErrConsentTimeout  = errors.New("local user consent prompt timed out")
)

type AuthRequest struct {
	Kind       Kind
	Subject    string
	DeviceID   string
	DeviceName string
	Mode       string
	User       string
	App        string
	Target     string
	Duration   time.Duration
}

// Prompter requests live confirmation from the logged-in local user.
type Prompter interface {
	Prompt(ctx context.Context, req AuthRequest) (approved bool, err error)
}

type SessionSnapshot struct {
	ID            string `json:"sessionId"`
	Kind          Kind   `json:"kind"`
	Subject       string `json:"subject"`
	DeviceID      string `json:"deviceId"`
	Mode          string `json:"mode,omitempty"`
	Target        string `json:"target,omitempty"`
	GrantID       string `json:"grantId,omitempty"`
	StartedAtUnix int64  `json:"startedAtUnix"`
	ExpiresAtUnix int64  `json:"expiresAtUnix"`
}

type activeEntry struct {
	snap   SessionSnapshot
	cancel context.CancelFunc
	onKick func()
}

type ControllerOptions struct {
	RequireExplicitGrant bool
	PromptTimeout        time.Duration
	Prompter             Prompter
	Now                  func() time.Time
}

// Controller enforces consent/grants, tracks live remote sessions, exposes
// instant kill-switch termination, and records sanitized audit events.
type Controller struct {
	grants               *GrantStore
	audit                *AuditLogger
	requireExplicitGrant bool
	promptTimeout        time.Duration
	prompter             Prompter
	now                  func() time.Time

	mu       sync.Mutex
	sessions map[string]*activeEntry
}

func NewController(grants *GrantStore, audit *AuditLogger, opts ControllerOptions) *Controller {
	timeout := opts.PromptTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Controller{
		grants:               grants,
		audit:                audit,
		requireExplicitGrant: opts.RequireExplicitGrant,
		promptTimeout:        timeout,
		prompter:             opts.Prompter,
		now:                  nowFn,
		sessions:             map[string]*activeEntry{},
	}
}

func (c *Controller) Grants() *GrantStore { return c.grants }
func (c *Controller) Audit() *AuditLogger { return c.audit }

func (c *Controller) Authorize(ctx context.Context, req AuthRequest) (string, error) {
	if !c.requireExplicitGrant {
		c.audit.Record(AuditEntry{
			Event: "authorize", Kind: req.Kind, Subject: req.Subject, DeviceID: req.DeviceID,
			Mode: req.Mode, Target: req.Target, Outcome: "policy_allow",
		})
		return "policy", nil
	}
	if c.grants != nil {
		if g, ok := c.grants.Match(req); ok {
			c.audit.Record(AuditEntry{
				Event: "authorize", Kind: req.Kind, GrantID: g.ID, Subject: req.Subject,
				DeviceID: req.DeviceID, Mode: req.Mode, Target: req.Target, Outcome: "grant_approved",
			})
			return g.ID, nil
		}
	}
	if c.prompter == nil {
		c.audit.Record(AuditEntry{
			Event: "authorize", Kind: req.Kind, Subject: req.Subject, DeviceID: req.DeviceID,
			Mode: req.Mode, Target: req.Target, Outcome: "denied", Detail: "no_grant_or_prompter",
		})
		return "", ErrConsentRequired
	}
	pCtx, cancel := context.WithTimeout(ctx, c.promptTimeout)
	defer cancel()
	approved, err := c.prompter.Prompt(pCtx, req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(pCtx.Err(), context.DeadlineExceeded) {
			c.audit.Record(AuditEntry{
				Event: "authorize", Kind: req.Kind, Subject: req.Subject, DeviceID: req.DeviceID,
				Mode: req.Mode, Target: req.Target, Outcome: "timeout",
			})
			return "", ErrConsentTimeout
		}
		c.audit.Record(AuditEntry{
			Event: "authorize", Kind: req.Kind, Subject: req.Subject, DeviceID: req.DeviceID,
			Mode: req.Mode, Target: req.Target, Outcome: "error",
		})
		return "", ErrUserRejected
	}
	if !approved {
		c.audit.Record(AuditEntry{
			Event: "authorize", Kind: req.Kind, Subject: req.Subject, DeviceID: req.DeviceID,
			Mode: req.Mode, Target: req.Target, Outcome: "rejected",
		})
		return "", ErrUserRejected
	}
	grantID := "prompt-" + rand.Text()[:10]
	c.audit.Record(AuditEntry{
		Event: "authorize", Kind: req.Kind, GrantID: grantID, Subject: req.Subject,
		DeviceID: req.DeviceID, Mode: req.Mode, Target: req.Target, Outcome: "user_approved",
	})
	return grantID, nil
}

// StartSession registers an active remote session bounded by duration and kill-switch cancellation.
func (c *Controller) StartSession(parent context.Context, req AuthRequest, grantID string, onKick func()) (context.Context, SessionSnapshot, func(reason string)) {
	id := "sess-" + rand.Text()[:12]
	now := c.now()
	dur := req.Duration
	if dur <= 0 {
		dur = 30 * time.Minute
	}
	sessCtx, cancel := context.WithTimeout(parent, dur)
	snap := SessionSnapshot{
		ID:            id,
		Kind:          req.Kind,
		Subject:       req.Subject,
		DeviceID:      req.DeviceID,
		Mode:          req.Mode,
		Target:        req.Target,
		GrantID:       grantID,
		StartedAtUnix: now.Unix(),
		ExpiresAtUnix: now.Add(dur).Unix(),
	}
	c.mu.Lock()
	c.sessions[id] = &activeEntry{snap: snap, cancel: cancel, onKick: onKick}
	c.mu.Unlock()
	c.audit.Record(AuditEntry{
		Event: "session_start", Kind: req.Kind, SessionID: id, GrantID: grantID,
		Subject: req.Subject, DeviceID: req.DeviceID, Mode: req.Mode, Target: req.Target, Outcome: "started",
	})

	var once sync.Once
	finish := func(reason string) {
		once.Do(func() {
			cancel()
			c.mu.Lock()
			delete(c.sessions, id)
			c.mu.Unlock()
			c.audit.Record(AuditEntry{
				Event: "session_end", Kind: req.Kind, SessionID: id, GrantID: grantID,
				Subject: req.Subject, DeviceID: req.DeviceID, Mode: req.Mode, Target: req.Target,
				Outcome: "ended", Detail: reason,
			})
		})
	}
	return sessCtx, snap, finish
}

func (c *Controller) ActiveSessions() []SessionSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]SessionSnapshot, 0, len(c.sessions))
	for _, e := range c.sessions {
		out = append(out, e.snap)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAtUnix < out[j].StartedAtUnix })
	return out
}

func (c *Controller) ActiveCountByKind() map[Kind]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := map[Kind]int{}
	for _, e := range c.sessions {
		counts[e.snap.Kind]++
	}
	return counts
}

func (c *Controller) Kick(sessionID, reason string) bool {
	c.mu.Lock()
	entry, ok := c.sessions[sessionID]
	if ok {
		delete(c.sessions, sessionID)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}
	if entry.onKick != nil {
		entry.onKick()
	}
	entry.cancel()
	c.audit.Record(AuditEntry{
		Event: "session_kick", Kind: entry.snap.Kind, SessionID: sessionID,
		Subject: entry.snap.Subject, DeviceID: entry.snap.DeviceID,
		Outcome: "kicked", Detail: reason,
	})
	return true
}

func (c *Controller) KickKind(kind Kind, reason string) int {
	c.mu.Lock()
	var targets []*activeEntry
	for id, e := range c.sessions {
		if e.snap.Kind == kind {
			targets = append(targets, e)
			delete(c.sessions, id)
		}
	}
	c.mu.Unlock()
	for _, e := range targets {
		if e.onKick != nil {
			e.onKick()
		}
		e.cancel()
		c.audit.Record(AuditEntry{
			Event: "session_kick", Kind: e.snap.Kind, SessionID: e.snap.ID,
			Subject: e.snap.Subject, DeviceID: e.snap.DeviceID,
			Outcome: "kicked", Detail: reason,
		})
	}
	return len(targets)
}

func (c *Controller) KickAll(reason string) int {
	c.mu.Lock()
	targets := make([]*activeEntry, 0, len(c.sessions))
	for id, e := range c.sessions {
		targets = append(targets, e)
		delete(c.sessions, id)
	}
	c.mu.Unlock()
	for _, e := range targets {
		if e.onKick != nil {
			e.onKick()
		}
		e.cancel()
		c.audit.Record(AuditEntry{
			Event: "session_kick", Kind: e.snap.Kind, SessionID: e.snap.ID,
			Subject: e.snap.Subject, DeviceID: e.snap.DeviceID,
			Outcome: "kicked", Detail: reason,
		})
	}
	return len(targets)
}
