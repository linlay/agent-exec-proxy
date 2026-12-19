// Package remotebrowser implements the Phase 3 remote Browser Use host for agent-exec-proxy,
// mirroring agent-platform/internal/browser's ProtocolVersion 1 session, lease, relative-timeout,
// cancellation draining, and PNG screenshot contracts.
package remotebrowser

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/png"
)

const (
	ProtocolVersion     = 1
	MaxScreenshotBytes  = 32 << 20        // 32 MiB
	MaxScreenshotPixels = 3840 * 2160     // 8,294,400 pixels
)

type Backend string

const (
	BackendHeadless Backend = "headless"
	BackendChrome   Backend = "chrome"
)

type Actor struct {
	Subject  string
	DeviceID string
}

type Session struct {
	ID         string  `json:"sessionId"`
	InstanceID string  `json:"instanceId"`
	Subject    string  `json:"subject"`
	ChatID     string  `json:"chatId"`
	Backend    Backend `json:"backend"`
}

type Connection struct {
	Protocol   int      `json:"protocol"`
	ResourceID string   `json:"resourceId"`
	Generation string   `json:"generation"`
	Operations []string `json:"operations"`
}

type Lease struct {
	ID         string     `json:"leaseId"`
	Session    Session    `json:"session"`
	RunID      string     `json:"runId"`
	Connection Connection `json:"connection"`
}

type Command struct {
	Operation string         `json:"operation"`
	PageID    string         `json:"pageId,omitempty"`
	Params    map[string]any `json:"params,omitempty"`
}

type Request struct {
	ID                  string  `json:"requestId"`
	Lease               Lease   `json:"lease"`
	Command
	PageGeneration      string  `json:"pageGeneration,omitempty"`
	TimeoutMS           int64   `json:"timeoutMs"`
	ScreenshotTicketURL string  `json:"screenshotTicketUrl,omitempty"`
}

type Outcome string

const (
	OutcomeNotStarted Outcome = "not_started"
	OutcomeComplete   Outcome = "complete"
	OutcomeUnknown    Outcome = "unknown"
)

type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Action struct {
	Outcome Outcome  `json:"outcome"`
	Error   *Failure `json:"error,omitempty"`
}

type Step struct {
	Index  int    `json:"index"`
	Action Action `json:"action"`
}

type Page struct {
	ID         string `json:"pageId"`
	Active     *bool  `json:"active,omitempty"`
	Generation string `json:"generation"`
	URL        string `json:"url"`
	Title      string `json:"title"`
}

type ScreenshotReceipt struct {
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
}

type Result struct {
	RequestID        string             `json:"requestId"`
	LeaseID          string             `json:"leaseId"`
	Generation       string             `json:"generation"`
	Action           Action             `json:"action"`
	Steps            []Step             `json:"steps,omitempty"`
	Pages            []Page             `json:"pages,omitempty"`
	ClosedPageIDs    []string           `json:"closedPageIds,omitempty"`
	Data             json.RawMessage    `json:"data,omitempty"`
	Observation      json.RawMessage    `json:"observation,omitempty"`
	ObservationError *Failure           `json:"observationError,omitempty"`
	Screenshot       *ScreenshotReceipt `json:"screenshot,omitempty"`
	ScreenshotError  *Failure           `json:"screenshotError,omitempty"`
	RawPNG           []byte             `json:"-"`
}

type OpenRequest struct {
	Session Session `json:"session"`
	RunID   string  `json:"runId"`
	LeaseID string  `json:"leaseId"`
}

type OpenResult struct {
	Lease Lease `json:"lease"`
}

type CancelRequest struct {
	SessionID string `json:"sessionId"`
	LeaseID   string `json:"leaseId"`
	RequestID string `json:"requestId"`
}

type CancelResult struct {
	Cancelled bool `json:"cancelled"`
}

type EndLeaseRequest struct {
	SessionID       string `json:"sessionId"`
	ExpectedLeaseID string `json:"expectedLeaseId"`
}

type EndLeaseResult struct {
	Drained bool `json:"drained"`
}

type CloseSessionRequest struct {
	SessionID string `json:"sessionId"`
}

type CloseSessionResult struct {
	Closed bool `json:"closed"`
}

type DescribeResult struct {
	Enabled         bool      `json:"enabled"`
	ProtocolVersion int       `json:"protocolVersion"`
	Backends        []Backend `json:"backends"`
	HeadlessReady   bool      `json:"headlessReady"`
	HeadlessDetail  string    `json:"headlessDetail,omitempty"`
	ChromeReady     bool      `json:"chromeReady"`
	Operations      []string  `json:"operations"`
}

// ValidatePNG enforces agent-platform's PNG screenshot size and pixel ceiling.
func ValidatePNG(data []byte) (width, height int, sha string, err error) {
	if len(data) == 0 || len(data) > MaxScreenshotBytes {
		return 0, 0, "", errors.New("screenshot_size_limit")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, "", errors.New("screenshot_invalid_png")
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxScreenshotPixels {
		return 0, 0, "", errors.New("screenshot_pixel_limit")
	}
	sum := sha256.Sum256(data)
	return cfg.Width, cfg.Height, hex.EncodeToString(sum[:]), nil
}
