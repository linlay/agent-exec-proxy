package telemetry

import (
	"testing"
	"time"
)

func TestCollectorSnapshotAndRingBuffer(t *testing.T) {
	ws := t.TempDir()
	c := NewCollector("demo", ws)
	for i := 0; i < maxRecentActivities+5; i++ {
		c.RecordActivity("file_read", "completed", time.Now(), 5*time.Millisecond)
	}
	snap := c.Snapshot("bind-1", nil, nil)
	if snap.WorkspaceID != "demo" || snap.BindingID != "bind-1" || snap.Host.NumCPU < 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if len(snap.RecentActivity) != maxRecentActivities {
		t.Fatalf("expected ring buffer capped at %d, got %d", maxRecentActivities, len(snap.RecentActivity))
	}
	if snap.Host.WorkspaceDisk.TotalBytes == 0 {
		t.Fatalf("expected non-zero disk stats for %s", ws)
	}
}
