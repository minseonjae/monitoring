//go:build linux

package agent

import (
	"os"
	"strconv"
	"strings"
)

// totals sums bytes read and written by whole disks from /proc/diskstats:
// one file read per sample. gopsutil's disk.IOCounters reads the same file
// but then opens udev and sysfs files for every device on every call to fill
// in serial numbers and labels the agent does not use.
func (d *diskIOSampler) totals() (r, w uint64, err error) {
	b, err := os.ReadFile("/proc/diskstats")
	if err != nil {
		return 0, 0, err
	}
	if d.whole == nil || len(d.whole) > 4096 { // loop devices come and go
		d.whole = map[string]bool{}
	}
	r, w = parseDiskstats(string(b), func(name string) bool {
		v, ok := d.whole[name]
		if !ok {
			v = isWholeDisk(name)
			d.whole[name] = v
		}
		return v
	})
	return r, w, nil
}

// parseDiskstats sums sectors read (field 6) and written (field 10) of the
// devices whole() accepts. Diskstats always counts 512-byte sectors,
// whatever the device's real sector size.
func parseDiskstats(text string, whole func(string) bool) (r, w uint64) {
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || !whole(f[2]) {
			continue
		}
		rs, err1 := strconv.ParseUint(f[5], 10, 64)
		ws, err2 := strconv.ParseUint(f[9], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		r += rs * 512
		w += ws * 512
	}
	return r, w
}

// isWholeDisk excludes partitions and virtual block devices, whose I/O is
// already counted on the parent disk. A name is checked once and cached by
// the caller; a hot-plugged disk shows up as a new name.
func isWholeDisk(name string) bool {
	for _, p := range []string{"loop", "ram", "zram", "dm-", "md", "sr", "fd", "nbd"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	_, ok := readTrim("/sys/block/" + name + "/size")
	return ok
}
