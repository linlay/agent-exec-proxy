//go:build !darwin && !windows && !linux

package desktop

import "runtime"

func probePlatform(rfbAddr string) PlatformProbe {
	return PlatformProbe{
		OS:                   runtime.GOOS,
		DisplaySession:       "unknown",
		InteractiveAvailable: false,
		NativeCaptureBackend: "none",
		RFBConfigured:        rfbAddr != "",
		RFBReachable:         probeRFBReachable(rfbAddr),
	}
}
