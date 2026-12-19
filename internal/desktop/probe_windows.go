//go:build windows

package desktop

import "golang.org/x/sys/windows"

func probePlatform(rfbAddr string) PlatformProbe {
	var sessionID uint32
	err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID)
	sessionZero := err == nil && sessionID == 0
	session := "interactive"
	hint := "Interactive Windows user session ready for DXGI capture and input injection"
	if sessionZero {
		session = "session0_service"
		hint = "Running in Session 0 Windows Service; interactive desktop capture requires an active user Session Helper or loopback RFB"
	}
	return PlatformProbe{
		OS:                   "windows",
		DisplaySession:       session,
		InteractiveAvailable: !sessionZero,
		SessionZero:          sessionZero,
		NativeCaptureBackend: "dxgi",
		RFBConfigured:        rfbAddr != "",
		RFBReachable:         probeRFBReachable(rfbAddr),
		PermissionHint:       hint,
	}
}
