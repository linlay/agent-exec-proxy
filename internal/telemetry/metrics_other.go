//go:build !linux && !darwin && !windows

package telemetry

func readUptimeSeconds() int64       { return 0 }
func readLoad1() float64             { return 0 }
func readMemoryMetrics() MemoryMetrics { return MemoryMetrics{} }
func readDiskMetrics(string) DiskMetrics { return DiskMetrics{} }
