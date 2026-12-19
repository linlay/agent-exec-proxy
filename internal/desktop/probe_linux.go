//go:build linux

package desktop

import "os"

func probePlatform(rfbAddr string) PlatformProbe {
	session := "headless"
	backend := "none"
	hint := "No graphical display detected (headless Linux server)"
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "":
		session = "wayland"
		backend = "xdg-desktop-portal"
		hint = "Wayland session uses xdg-desktop-portal ScreenCast/RemoteDesktop or loopback wayvnc"
	case os.Getenv("DISPLAY") != "":
		session = "x11"
		backend = "x11"
		hint = "X11 session supports XShm/XTest or loopback x11vnc/tigervnc"
	}
	return PlatformProbe{
		OS:                   "linux",
		DisplaySession:       session,
		InteractiveAvailable: session != "headless",
		NativeCaptureBackend: backend,
		RFBConfigured:        rfbAddr != "",
		RFBReachable:         probeRFBReachable(rfbAddr),
		PermissionHint:       hint,
	}
}
