//go:build !darwin

package config

import (
	"os"
	"runtime"
	"strings"
)

func platformDeviceName() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	data, err := os.ReadFile("/etc/machine-info")
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if val, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_HOSTNAME="); ok {
			val = strings.Trim(strings.TrimSpace(val), `"'`)
			if val != "" {
				return val
			}
		}
	}
	return ""
}
