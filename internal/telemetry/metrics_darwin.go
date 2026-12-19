//go:build darwin

package telemetry

import (
	"encoding/binary"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func readUptimeSeconds() int64 {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil || tv.Sec <= 0 {
		return 0
	}
	delta := time.Now().Unix() - int64(tv.Sec)
	if delta < 0 {
		return 0
	}
	return delta
}

func readLoad1() float64 {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(raw) < 24 {
		return 0
	}
	// struct loadavg on darwin: uint32 ldavg[3] + pad + int64 fscale (offset 16).
	ld0 := binary.LittleEndian.Uint32(raw[0:4])
	scale := binary.LittleEndian.Uint64(raw[16:24])
	if scale == 0 {
		return 0
	}
	return float64(ld0) / float64(scale)
}

func readMemoryMetrics() MemoryMetrics {
	var m MemoryMetrics
	if total, err := unix.SysctlUint64("hw.memsize"); err == nil {
		m.TotalBytes = total
	}
	pageSize := uint64(4096)
	if ps, err := unix.SysctlUint32("hw.pagesize"); err == nil && ps > 0 {
		pageSize = uint64(ps)
	}
	if out, err := exec.Command("/usr/bin/vm_stat").Output(); err == nil {
		var freePages, inactivePages, speculativePages uint64
		for line := range strings.SplitSeq(string(out), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "."))
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				continue
			}
			switch strings.TrimSpace(k) {
			case "Pages free":
				freePages = n
			case "Pages inactive":
				inactivePages = n
			case "Pages speculative":
				speculativePages = n
			}
		}
		m.AvailableBytes = (freePages + inactivePages + speculativePages) * pageSize
	}
	return m
}

func readDiskMetrics(path string) DiskMetrics {
	if path == "" {
		return DiskMetrics{}
	}
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return DiskMetrics{}
	}
	bsize := uint64(st.Bsize)
	return DiskMetrics{
		TotalBytes:     st.Blocks * bsize,
		AvailableBytes: st.Bavail * bsize,
	}
}
