//go:build !darwin

package agent

import "github.com/shirou/gopsutil/v4/disk"

// listMounts reads the mount table (/proc/1/mountinfo on Linux), which does
// not touch the filesystems themselves.
func listMounts() ([]mount, error) {
	parts, err := disk.Partitions(false)
	out := make([]mount, len(parts))
	for i, p := range parts {
		out[i] = mount{Device: p.Device, Mountpoint: p.Mountpoint, Fstype: p.Fstype}
	}
	return out, err
}
