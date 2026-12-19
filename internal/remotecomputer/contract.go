// Package remotecomputer implements the Phase 4 remote Computer Use host mirroring
// agent-platform's builtin.computer-control contract with strict main_run_only,
// sensitive-app blocking, exclusive desktop leasing, and Human-Wins preemption.
package remotecomputer

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/remotebrowser"
)

const CallerKindUserMainRun = "user_main_run"

var elementRefPattern = regexp.MustCompile(`^r?[1-9][0-9]*$`)

var DefaultBlockedApps = []string{
	"keychain access",
	"1password",
	"bitwarden",
	"keepass",
	"keepassxc",
	"lastpass",
	"system settings",
	"system preferences",
	"securityagent",
	"credential manager",
	"user account control",
	"gnome-keyring",
	"polkit",
	"zenmind exec proxy consent",
}

type Actor struct {
	Subject  string
	DeviceID string
}

type AppInfo struct {
	App      string `json:"app"`
	Title    string `json:"title,omitempty"`
	BundleID string `json:"bundleId,omitempty"`
	Active   bool   `json:"active,omitempty"`
}

type DriverProbe struct {
	OS                   string `json:"os"`
	AccessibilityBackend string `json:"accessibilityBackend"`
	CaptureBackend       string `json:"captureBackend"`
	DriverAttached       bool   `json:"driverAttached"`
	Detail               string `json:"detail,omitempty"`
}

type DescribeResult struct {
	Enabled           bool        `json:"enabled"`
	MaxSessionMinutes int         `json:"maxSessionMinutes"`
	Tools             []string    `json:"tools"`
	AllowedApps       []string    `json:"allowedApps,omitempty"`
	ActiveLease       bool        `json:"activeLease"`
	Driver            DriverProbe `json:"driver"`
}

type AcquireRequest struct {
	RunID      string `json:"runId"`
	ChatID     string `json:"chatId"`
	CallerKind string `json:"callerKind"`
	App        string `json:"app,omitempty"`
}

type AcquireResult struct {
	LeaseID       string `json:"leaseId"`
	ExpiresAtUnix int64  `json:"expiresAtUnix"`
}

type ReleaseRequest struct {
	LeaseID string `json:"leaseId"`
}

type ReleaseResult struct {
	Released bool `json:"released"`
}

type CallRequest struct {
	LeaseID             string          `json:"leaseId"`
	RunID               string          `json:"runId"`
	CallerKind          string          `json:"callerKind"`
	Tool                string          `json:"tool"` // "list_apps" | "get_app_state" | "query" | "batch"
	Arguments           json.RawMessage `json:"arguments,omitempty"`
	ScreenshotTicketURL string          `json:"screenshotTicketUrl,omitempty"`
}

type StepCall struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
}

type StepOutcome struct {
	Index  int    `json:"index"`
	Tool   string `json:"tool"`
	Status string `json:"status"` // "complete" | "failed" | "interrupted_by_user"
	Error  string `json:"error,omitempty"`
}

type CallResult struct {
	ExecutionState  string                           `json:"executionState"` // "complete" | "not_started" | "unknown" | "interrupted_by_user"
	Data            any                              `json:"data,omitempty"`
	Steps           []StepOutcome                    `json:"steps,omitempty"`
	Screenshot      *remotebrowser.ScreenshotReceipt `json:"screenshot,omitempty"`
	ScreenshotError string                           `json:"screenshotError,omitempty"`
	ErrorCode       string                           `json:"errorCode,omitempty"`
	Message         string                           `json:"message,omitempty"`
}

type AppStateOutput struct {
	App        string          `json:"app"`
	Tree       json.RawMessage `json:"tree,omitempty"`
	RawPNG     []byte          `json:"-"`
}

// Driver abstracts the platform-native Accessibility + Screen Capture + Input engine.
type Driver interface {
	Probe() DriverProbe
	ListApps(ctx context.Context) ([]AppInfo, error)
	GetAppState(ctx context.Context, app string, includeScreenshot, activate bool, elementIndex string) (AppStateOutput, error)
	Query(ctx context.Context, app, text, role string, exact bool, limit int) (json.RawMessage, error)
	ExecuteStep(ctx context.Context, app string, step StepCall) error
}

var validStepTools = []string{"click", "type", "key", "scroll", "drag", "set_value", "select_text"}

func validateStep(app string, step StepCall) error {
	if !slices.Contains(validStepTools, step.Tool) {
		return errors.New("unsupported computer step action")
	}
	if step.Arguments == nil {
		return errors.New("step arguments required")
	}
	if stepApp, ok := step.Arguments["app"].(string); ok && stepApp != "" && stepApp != app {
		return errors.New("step cannot override bound outer app")
	}
	if ref, ok := step.Arguments["element_index"].(string); ok && ref != "" {
		if !elementRefPattern.MatchString(ref) {
			return errors.New("invalid element_index reference")
		}
	}
	for _, coordKey := range []string{"x", "y", "from_x", "from_y", "to_x", "to_y"} {
		if raw, present := step.Arguments[coordKey]; present {
			v, ok := raw.(float64)
			if !ok || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				return errors.New("invalid coordinate value")
			}
		}
	}
	return nil
}

func isAppBlocked(app string, allowed, extraBlocked []string) bool {
	norm := strings.ToLower(strings.TrimSpace(app))
	if norm == "" {
		return true
	}
	for _, blocked := range DefaultBlockedApps {
		if strings.Contains(norm, blocked) {
			return true
		}
	}
	for _, blocked := range extraBlocked {
		if b := strings.ToLower(strings.TrimSpace(blocked)); b != "" && strings.Contains(norm, b) {
			return true
		}
	}
	if len(allowed) > 0 {
		matched := false
		for _, a := range allowed {
			if strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(app)) {
				matched = true
				break
			}
		}
		if !matched {
			return true
		}
	}
	return false
}
