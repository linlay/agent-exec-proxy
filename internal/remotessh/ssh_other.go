//go:build !linux

package remotessh

import (
	"context"
	"errors"

	"github.com/linlay/agent-exec-proxy/internal/consent"
)

func platformSupported() bool { return false }

func (m *Manager) openPlatformSession(_ context.Context, _ consent.AuthRequest, _ string, _ OpenRequest) (OpenResult, error) {
	return OpenResult{}, errors.New("ssh_unsupported_platform")
}
