//go:build !linux && !windows

package agent

// Containers run inside a VM here: no cgroup files to read.
func findCgroup(string) string                { return "" }
func cgroupKey(string, string) (uint64, bool) { return 0, false }
func ioStat(string) (uint64, uint64)          { return 0, 0 }
func procNetDev(int) (uint64, uint64, bool)   { return 0, 0, false }
