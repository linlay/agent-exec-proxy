package remotecomputer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
)

// StubDriver reports accurate platform OS capabilities and fails closed until a
// platform-native desktop driver (AXUIElement / UIA / AT-SPI2) is attached.
type StubDriver struct{}

func (StubDriver) Probe() DriverProbe {
	switch runtime.GOOS {
	case "darwin":
		return DriverProbe{
			OS:                   "darwin",
			AccessibilityBackend: "AXUIElement",
			CaptureBackend:       "ScreenCaptureKit",
			DriverAttached:       false,
			Detail:               "Phase 4 native macOS AX/ScreenCaptureKit driver pending platform attachment",
		}
	case "windows":
		return DriverProbe{
			OS:                   "windows",
			AccessibilityBackend: "IUIAutomation",
			CaptureBackend:       "DXGI",
			DriverAttached:       false,
			Detail:               "Phase 4 Windows UIA/DXGI Interactive Session Helper pending platform attachment",
		}
	case "linux":
		detail := "Headless Linux server (no GUI session)"
		if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
			detail = "Phase 4 Linux AT-SPI2/Portal driver pending platform attachment"
		}
		return DriverProbe{
			OS:                   "linux",
			AccessibilityBackend: "AT-SPI2",
			CaptureBackend:       "X11/Wayland-Portal",
			DriverAttached:       false,
			Detail:               detail,
		}
	default:
		return DriverProbe{OS: runtime.GOOS, AccessibilityBackend: "none", CaptureBackend: "none", DriverAttached: false}
	}
}

var errDriverUnattached = errors.New("computer_driver_not_attached")

func (StubDriver) ListApps(context.Context) ([]AppInfo, error) { return nil, errDriverUnattached }
func (StubDriver) GetAppState(context.Context, string, bool, bool, string) (AppStateOutput, error) {
	return AppStateOutput{}, errDriverUnattached
}
func (StubDriver) Query(context.Context, string, string, string, bool, int) (json.RawMessage, error) {
	return nil, errDriverUnattached
}
func (StubDriver) ExecuteStep(context.Context, string, StepCall) error { return errDriverUnattached }
