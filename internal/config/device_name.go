package config

import (
	"os"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

// DetectDeviceName resolves a human-friendly device name for this machine
// following Platform-Link conventions (macOS ComputerName, Linux pretty hostname,
// Windows/generic hostname without trailing .local).
func DetectDeviceName() string {
	if name := platformDeviceName(); jsonutil.ValidText(name, 128) {
		return name
	}
	if host, err := os.Hostname(); err == nil {
		host = strings.TrimSpace(strings.TrimSuffix(host, ".local"))
		if jsonutil.ValidText(host, 128) {
			return host
		}
	}
	return ControllerName
}
