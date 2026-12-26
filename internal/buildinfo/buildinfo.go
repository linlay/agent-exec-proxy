// Package buildinfo holds build-time metadata injected via -ldflags.
package buildinfo

import "runtime"

const (
	ReadProtocol   = "workspace-read-v1"
	ExecProtocol   = "workspace-exec-v1"
	RemoteProtocol = "workspace-remote-v2"
)

var (
	Version   = "0.6.0-dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

type Info struct {
	Version   string   `json:"version"`
	Commit    string   `json:"commit"`
	BuildTime string   `json:"buildTime"`
	GoVersion string   `json:"goVersion"`
	GOOS      string   `json:"goos"`
	GOARCH    string   `json:"goarch"`
	Protocols []string `json:"protocols"`
}

func Current() Info {
	return Info{
		Version:   Version,
		Commit:    Commit,
		BuildTime: BuildTime,
		GoVersion: runtime.Version(),
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		Protocols: []string{ReadProtocol, ExecProtocol, RemoteProtocol},
	}
}
