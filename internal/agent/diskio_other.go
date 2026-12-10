//go:build !linux

package agent

import "github.com/shirou/gopsutil/v4/disk"

// totals sums bytes read and written over all disks (IOKit on macOS, the
// performance counters on Windows). Partitions are not listed there.
func (d *diskIOSampler) totals() (r, w uint64, err error) {
	counters, err := disk.IOCounters()
	if err != nil {
		return 0, 0, err
	}
	for _, c := range counters {
		r += c.ReadBytes
		w += c.WriteBytes
	}
	return r, w, nil
}
