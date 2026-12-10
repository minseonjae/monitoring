//go:build darwin

package agent

import (
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
)

// MNT_NOWAIT must list the same mounts as gopsutil's MNT_WAIT call.
func TestListMountsMatchesPartitions(t *testing.T) {
	want, err := disk.Partitions(false)
	if err != nil {
		t.Skip(err)
	}
	got, err := listMounts()
	if err != nil {
		t.Fatal(err)
	}
	have := map[mount]bool{}
	for _, m := range got {
		have[m] = true
	}
	for _, p := range want {
		if m := (mount{p.Device, p.Mountpoint, p.Fstype}); !have[m] {
			t.Errorf("missing %+v", m)
		}
	}
	if len(got) == 0 || got[0].Mountpoint != "/" {
		t.Errorf("mounts %+v, want / first", got)
	}
}
