//go:build !darwin

package agent

// readNICCounters: gopsutil reads /proc/net/dev on Linux and the IP Helper
// API on Windows, with no process spawn.
func readNICCounters() ([]nicCounter, error) { return psutilNICCounters() }
