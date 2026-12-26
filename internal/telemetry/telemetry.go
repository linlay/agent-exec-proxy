// Package telemetry collects sanitized, cross-platform host health, resource metrics,
// and recent execution metadata for /api/device/status without leaking workspace content.
package telemetry

import (
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/buildinfo"
	"github.com/linlay/agent-exec-proxy/internal/capability"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

const maxRecentActivities = 20

type MemoryMetrics struct {
	TotalBytes     uint64 `json:"totalBytes,omitempty"`
	AvailableBytes uint64 `json:"availableBytes,omitempty"`
}

type DiskMetrics struct {
	TotalBytes     uint64 `json:"totalBytes,omitempty"`
	AvailableBytes uint64 `json:"availableBytes,omitempty"`
}

type HostMetrics struct {
	OS            string        `json:"os"`
	Arch          string        `json:"arch"`
	Hostname      string        `json:"hostname,omitempty"`
	NumCPU        int           `json:"numCpu"`
	Load1         float64       `json:"load1,omitempty"`
	UptimeSeconds int64         `json:"uptimeSeconds,omitempty"`
	Memory        MemoryMetrics `json:"memory"`
	WorkspaceDisk DiskMetrics   `json:"workspaceDisk"`
}

type ActivityItem struct {
	Tool          string `json:"tool"`
	Status        string `json:"status"`
	StartedAtUnix int64  `json:"startedAtUnix"`
	DurationMS    int64  `json:"durationMs"`
}

type Snapshot struct {
	CollectedAtUnix int64                `json:"collectedAtUnix"`
	ProxyVersion    string               `json:"proxyVersion"`
	ProxyUptimeSecs int64                `json:"proxyUptimeSeconds"`
	WorkspaceID     string               `json:"workspaceId"`
	BindingID       string               `json:"bindingId,omitempty"`
	Host            HostMetrics          `json:"host"`
	ActiveSessions  map[consent.Kind]int `json:"activeSessions,omitempty"`
	RecentActivity  []ActivityItem       `json:"recentActivity,omitempty"`
	Capabilities    []capability.Health  `json:"capabilities,omitempty"`
}

type Collector struct {
	workspaceID   string
	workspaceRoot string
	startedAt     time.Time

	mu     sync.Mutex
	recent []ActivityItem
}

func NewCollector(workspaceID, workspaceRoot string) *Collector {
	return &Collector{
		workspaceID:   workspaceID,
		workspaceRoot: workspaceRoot,
		startedAt:     time.Now(),
	}
}

func (c *Collector) RecordActivity(tool, status string, startedAt time.Time, duration time.Duration) {
	if c == nil {
		return
	}
	item := ActivityItem{
		Tool:          tool,
		Status:        status,
		StartedAtUnix: startedAt.Unix(),
		DurationMS:    duration.Milliseconds(),
	}
	c.mu.Lock()
	c.recent = append(c.recent, item)
	if len(c.recent) > maxRecentActivities {
		c.recent = c.recent[len(c.recent)-maxRecentActivities:]
	}
	c.mu.Unlock()
}

// Recent returns a bounded copy without running host metric probes.
func (c *Collector) Recent() []ActivityItem {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ActivityItem(nil), c.recent...)
}

func (c *Collector) Snapshot(bindingID string, ctrl *consent.Controller, caps *capability.Registry) Snapshot {
	now := time.Now()
	hostname, _ := os.Hostname()
	host := HostMetrics{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Hostname:      hostname,
		NumCPU:        runtime.NumCPU(),
		Load1:         readLoad1(),
		UptimeSeconds: readUptimeSeconds(),
		Memory:        readMemoryMetrics(),
		WorkspaceDisk: readDiskMetrics(c.workspaceRoot),
	}

	recent := c.Recent()

	snap := Snapshot{
		CollectedAtUnix: now.Unix(),
		ProxyVersion:    buildinfo.Version,
		ProxyUptimeSecs: int64(now.Sub(c.startedAt).Seconds()),
		WorkspaceID:     c.workspaceID,
		BindingID:       bindingID,
		Host:            host,
		RecentActivity:  recent,
	}
	if ctrl != nil {
		snap.ActiveSessions = ctrl.ActiveCountByKind()
	}
	if caps != nil {
		snap.Capabilities = caps.Report()
	}
	return snap
}
