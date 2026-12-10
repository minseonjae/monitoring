package agent

import (
	"net"
	"os"
	"runtime"
	"sort"
	"strings"

	psnet "github.com/shirou/gopsutil/v4/net"

	"monitoring/internal/proto"
)

// virtualNICPrefixes are interfaces whose traffic is either internal to the
// host or already counted on a physical NIC. Summing them would double count
// (every byte a container sends crosses veth -> docker0 -> eth0).
var virtualNICPrefixes = []string{
	"lo", "docker", "br-", "veth", "virbr", "vnet", "tun", "tap", "wg",
	"utun", "awdl", "llw", "bridge", "gif", "stf", "anpi", "ap", "flannel",
	"cni", "cali", "vxlan", "tailscale", "zt", "kube", "lxc", "lxd",
	"vmenet", // macOS VM ports (OrbStack, Docker Desktop, UTM), NATed via en0
}

// Windows adapter names are descriptive ("Ethernet", "vEthernet (WSL)").
var virtualNICWords = []string{"vEthernet", "Loopback", "isatap", "Teredo", "VirtualBox", "VMware", "Hyper-V", "Bluetooth", "Npcap"}

func isVirtualNIC(name string) bool {
	for _, w := range virtualNICWords {
		if strings.Contains(name, w) {
			return true
		}
	}
	for _, p := range virtualNICPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// On Linux sysfs tells hardware NICs from software ones: a NIC backed by a
// device (PCI, USB, SDIO, virtio, Hyper-V, Xen) has /sys/class/net/<if>/device,
// while bridges (br0, vmbr0), bonds, VLANs (eth0.100), veth, tun and WireGuard
// do not, and their bytes also cross a device-backed NIC. Names alone miss
// most of these, which double-counted bridged or bonded hosts.
var useNICSysfs = runtime.GOOS == "linux"

func nicHasDevice(name string) bool {
	_, err := os.Stat("/sys/class/net/" + name + "/device")
	return err == nil
}

// nicDevices remembers nicHasDevice per name, so a sample stats only NICs it
// has not seen before. Names that disappear are forgotten, so a re-created
// interface is checked again. The zero value (macOS, Windows) knows nothing
// and leaves the decision to names.
type nicDevices struct {
	has map[string]bool
	any bool // at least one NIC has a device
}

func (d *nicDevices) update(names []string, hasDevice func(string) bool) {
	if d.has == nil {
		d.has = map[string]bool{}
	}
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		seen[n] = true
		if _, ok := d.has[n]; !ok {
			d.has[n] = hasDevice(n)
		}
	}
	d.any = false
	for n, dev := range d.has {
		if !seen[n] {
			delete(d.has, n)
		} else if dev {
			d.any = true
		}
	}
}

// virtual reports whether a NIC is left out of the host total. Inside an
// LXC/OpenVZ guest no NIC has a device, so names decide there too.
func (d *nicDevices) virtual(name string) bool {
	return isVirtualNIC(name) || (d.any && !d.has[name])
}

func nicInfos() []proto.NICInfo {
	ifaces, _ := net.Interfaces()
	var devs nicDevices
	if useNICSysfs {
		names := make([]string, len(ifaces))
		for i, ifc := range ifaces {
			names[i] = ifc.Name
		}
		devs.update(names, nicHasDevice)
	}
	out := make([]proto.NICInfo, 0, len(ifaces))
	for _, ifc := range ifaces {
		info := proto.NICInfo{
			Name:    ifc.Name,
			MTU:     ifc.MTU,
			Virtual: ifc.Flags&net.FlagLoopback != 0 || devs.virtual(ifc.Name),
			Addrs:   []string{},
		}
		if len(ifc.HardwareAddr) > 0 {
			info.MAC = ifc.HardwareAddr.String()
		}
		if addrs, err := ifc.Addrs(); err == nil {
			for _, a := range addrs {
				info.Addrs = append(info.Addrs, a.String())
			}
		}
		if runtime.GOOS == "linux" {
			if v, ok := readInt("/sys/class/net/" + ifc.Name + "/speed"); ok && v > 0 {
				info.SpeedMbps = int(v)
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// nicCounter is one interface's cumulative byte counters.
type nicCounter struct {
	name   string
	rx, tx uint64
	up     bool
}

// psutilNICCounters reads counters through gopsutil (/proc/net/dev on Linux)
// and the up flags through the standard library.
func psutilNICCounters() ([]nicCounter, error) {
	list, err := psnet.IOCounters(true)
	if err != nil {
		return nil, err
	}
	up := map[string]bool{}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			up[ifc.Name] = ifc.Flags&net.FlagUp != 0
		}
	}
	out := make([]nicCounter, len(list))
	for i, c := range list {
		out[i] = nicCounter{name: c.Name, rx: c.BytesRecv, tx: c.BytesSent, up: up[c.Name]}
	}
	return out, nil
}

type netSampler struct {
	prev   map[string]nicCounter
	devs   nicDevices // Linux only
	missed float64    // seconds covered by failed reads since prev
}

// sample returns per-NIC rates and the physical-NIC total since last call.
func (n *netSampler) sample(secs float64) (rx, tx float64, nics []proto.NICRate) {
	list, err := readNICCounters()
	if err != nil {
		// Keep prev: the next rate then spans this tick too.
		n.missed += secs
		return 0, 0, nil
	}
	secs, n.missed = secs+n.missed, 0
	if useNICSysfs {
		names := make([]string, len(list))
		for i, c := range list {
			names[i] = c.name
		}
		n.devs.update(names, nicHasDevice)
	}
	cur := make(map[string]nicCounter, len(list))
	for _, c := range list {
		cur[c.name] = c
		p, ok := n.prev[c.name]
		if !ok || secs <= 0 {
			continue
		}
		r := proto.NICRate{
			Name: c.name,
			Rx:   rate(p.rx, c.rx, secs),
			Tx:   rate(p.tx, c.tx, secs),
			Up:   c.up,
		}
		// Loopback never leaves the host; idle virtual NICs (one veth per
		// container) and never-used ports (Thunderbolt bridges) are noise.
		if strings.HasPrefix(c.name, "lo") {
			continue
		}
		if n.devs.virtual(c.name) {
			if r.Rx == 0 && r.Tx == 0 {
				continue
			}
		} else {
			if c.rx == 0 && c.tx == 0 {
				continue
			}
			rx += r.Rx
			tx += r.Tx
		}
		nics = append(nics, r)
	}
	n.prev = cur
	sort.Slice(nics, func(i, j int) bool { return nics[i].Name < nics[j].Name })
	return rx, tx, nics
}
