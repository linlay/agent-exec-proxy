//go:build windows

package telemetry

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32               = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatus = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64     = kernel32.NewProc("GetTickCount64")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func readUptimeSeconds() int64 {
	r1, _, _ := procGetTickCount64.Call()
	return int64(uint64(r1) / 1000)
}

func readLoad1() float64 {
	return 0
}

func readMemoryMetrics() MemoryMetrics {
	var st memoryStatusEx
	st.Length = uint32(unsafe.Sizeof(st))
	r1, _, _ := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&st)))
	if r1 == 0 {
		return MemoryMetrics{}
	}
	return MemoryMetrics{
		TotalBytes:     st.TotalPhys,
		AvailableBytes: st.AvailPhys,
	}
}

func readDiskMetrics(path string) DiskMetrics {
	if path == "" {
		return DiskMetrics{}
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return DiskMetrics{}
	}
	var freeBytesAvail, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvail, &totalBytes, &totalFree); err != nil {
		return DiskMetrics{}
	}
	return DiskMetrics{
		TotalBytes:     totalBytes,
		AvailableBytes: freeBytesAvail,
	}
}
