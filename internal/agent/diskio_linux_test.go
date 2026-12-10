//go:build linux

package agent

import (
	"os"
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
)

func TestParseDiskstats(t *testing.T) {
	const text = `   7       0 loop0 1200 0 2400 10 0 0 0 0 0 20 10 0 0 0 0 0 0
 259       0 nvme0n1 5000 10 100 30 6000 20 200 40 0 50 70 0 0 0 0 0 0
 259       1 nvme0n1p1 4000 10 80 30 5000 20 150 40 0 50 70 0 0 0 0 0 0
   8       0 sda 10 0 3 1 20 0 7 2 0 3 3
 253       0 dm-0 900 0 999 1 900 0 999 1 0 1 1
   8      16 sdb short line
`
	whole := map[string]bool{"nvme0n1": true, "sda": true, "sdb": true}
	var asked []string
	r, w := parseDiskstats(text, func(n string) bool { asked = append(asked, n); return whole[n] })
	if r != (100+3)*512 || w != (200+7)*512 {
		t.Errorf("r=%d w=%d", r, w)
	}
	if len(asked) != 5 { // the short line is skipped before the lookup
		t.Errorf("asked %v", asked)
	}
}

// Against the real file: counted disks only, and the cache stays small.
func TestDiskIOTotals(t *testing.T) {
	if _, err := os.Stat("/proc/diskstats"); err != nil {
		t.Skip(err)
	}
	var d diskIOSampler
	if _, _, err := d.totals(); err != nil {
		t.Fatal(err)
	}
	for name, whole := range d.whole {
		if whole && !isWholeDisk(name) {
			t.Errorf("%s cached as whole disk", name)
		}
	}
	t.Logf("cache: %v", d.whole)
}

// go test -run x -bench DiskIO -benchtime 50x ./internal/agent (on Linux)
func BenchmarkDiskIODiskstats(b *testing.B) {
	var d diskIOSampler
	for b.Loop() {
		if _, _, err := d.totals(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDiskIOGopsutil(b *testing.B) {
	for b.Loop() {
		counters, err := disk.IOCounters()
		if err != nil {
			b.Fatal(err)
		}
		for name := range counters {
			isWholeDisk(name) // the old code stat'ed every name each time
		}
	}
}
