package agent

import (
	"errors"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/disk"

	"monitoring/internal/proto"
)

var virtualFS = map[string]bool{
	"tmpfs": true, "devtmpfs": true, "sysfs": true, "proc": true, "procfs": true,
	"devpts": true, "securityfs": true, "cgroup": true, "cgroup2": true,
	"pstore": true, "debugfs": true, "tracefs": true, "hugetlbfs": true,
	"mqueue": true, "configfs": true, "fusectl": true, "squashfs": true,
	"overlay": true, "ramfs": true, "autofs": true, "binfmt_misc": true,
	"efivarfs": true, "bpf": true, "nsfs": true, "devfs": true, "nullfs": true,
	"iso9660": true, "udf": true, // optical media / cloud-init seeds, always 100% full
	"fuse.lxcfs": true, "fuse.portal": true, "fuse.gvfsd-fuse": true,
}

// mount is the part of a mount-table entry diskUsage needs.
type mount struct {
	Device, Mountpoint, Fstype string
}

// diskUsage lists real filesystems, one entry per device.
func diskUsage() []proto.DiskUsage {
	parts, _ := listMounts()
	out := []proto.DiskUsage{}
	seen := map[string]bool{}
	for _, p := range parts {
		if virtualFS[strings.ToLower(p.Fstype)] {
			continue
		}
		// macOS exposes one SSD as many APFS system volumes; "/" stands for all.
		if runtime.GOOS == "darwin" && strings.HasPrefix(p.Mountpoint, "/System/Volumes/") {
			continue
		}
		// Bind mounts (Docker hosts) repeat a device under many paths.
		if seen[p.Device] && strings.HasPrefix(p.Device, "/dev/") {
			continue
		}
		u, err := statfsTimeout(p.Mountpoint)
		if err != nil || u.Total == 0 {
			continue
		}
		seen[p.Device] = true
		out = append(out, proto.DiskUsage{
			Mount: p.Mountpoint, Device: p.Device, FS: p.Fstype,
			Total: u.Total, Used: u.Total - u.Free, // "used" alone is inconsistent on APFS
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mount < out[j].Mount })
	return out
}

// A hard-mounted NFS/CIFS share whose server is gone blocks statfs
// forever. Each call runs in its own goroutine with a deadline; a mount that
// is still stuck is skipped (not called again) until that call returns.
var (
	statfsMu    sync.Mutex
	statfsStuck = map[string]bool{}
)

func statfsTimeout(mount string) (*disk.UsageStat, error) {
	statfsMu.Lock()
	if statfsStuck[mount] {
		statfsMu.Unlock()
		return nil, errors.New("응답 없음")
	}
	statfsStuck[mount] = true
	statfsMu.Unlock()

	type res struct {
		u   *disk.UsageStat
		err error
	}
	ch := make(chan res, 1)
	go func() {
		u, err := disk.Usage(mount)
		statfsMu.Lock()
		delete(statfsStuck, mount)
		statfsMu.Unlock()
		ch <- res{u, err}
	}()
	select {
	case r := <-ch:
		return r.u, r.err
	case <-time.After(2 * time.Second):
		return nil, errors.New("응답 없음")
	}
}

type diskIOSampler struct {
	prevR, prevW uint64
	primed       bool
	missed       float64         // seconds covered by failed reads since prev
	whole        map[string]bool // Linux: diskstats name -> counted
}

func (d *diskIOSampler) sample(secs float64) (r, w float64) {
	tr, tw, err := d.totals()
	if err != nil {
		// Keep prev: the next rate then spans this tick too.
		d.missed += secs
		return 0, 0
	}
	secs, d.missed = secs+d.missed, 0
	if d.primed {
		r, w = rate(d.prevR, tr, secs), rate(d.prevW, tw, secs)
	}
	d.prevR, d.prevW, d.primed = tr, tw, true
	return r, w
}
