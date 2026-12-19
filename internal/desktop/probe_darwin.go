//go:build darwin

package desktop

import "os"

func probePlatform(rfbAddr string) PlatformProbe {
	session := "gui"
	if os.Geteuid() == 0 {
		session = "system_daemon"
	}
	return PlatformProbe{
		OS:                   "darwin",
		DisplaySession:       session,
		InteractiveAvailable: session == "gui",
		NativeCaptureBackend: "screencapturekit",
		RFBConfigured:        rfbAddr != "",
		RFBReachable:         probeRFBReachable(rfbAddr),
		PermissionHint:       "Requires macOS Screen Recording and Accessibility TCC permissions in LaunchAgent GUI session",
	}
}
