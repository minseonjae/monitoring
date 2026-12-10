//go:build darwin

package agent

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/unix"
)

// readNICCounters reads each interface's 64-bit byte counters and flags with
// sysctl(net.link.generic.ifdata), a few syscalls per interface. gopsutil
// runs `netstat -ibdnW` instead: a fork+exec on every sample, with no
// timeout. Not NET_RT_IFLIST2: on macOS 15 it gave this (non-Apple) binary
// counters rounded to 1 KiB and cut to 32 bits, while netstat saw the exact
// values. getifaddrs only has 32-bit counters, which wrap at 4 GiB.
func readNICCounters() ([]nicCounter, error) {
	n, err := unix.SysctlUint32("net.link.generic.system.ifcount") // highest index
	if err != nil {
		return nil, err
	}
	out := make([]nicCounter, 0, n)
	for i := 1; i <= int(n); i++ {
		// CTL_NET, PF_LINK, NETLINK_GENERIC, IFMIB_IFDATA, index, IFDATA_GENERAL
		b, err := unix.SysctlRaw("net", unix.AF_LINK, 0, 2, i, 1)
		if err != nil {
			continue // index not in use (interface removed)
		}
		if c, ok := parseIfmibdata(b); ok {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		// Every Mac has lo0: nothing parsed means the layout changed, so
		// fall back rather than report no network at all.
		return psutilNICCounters()
	}
	return out, nil
}

// struct ifmibdata (net/if_mib.h, packed to 4 bytes): name[IFNAMSIZ],
// pcount, flags, snd_len, snd_maxlen, snd_drops, filler[4], if_data64.
const (
	ifmdFlags = 20
	ifmdData  = 52
	ifmdSize  = ifmdData + unix.SizeofIfData64
)

var (
	ifmdIbytes = ifmdData + int(unsafe.Offsetof(unix.IfData64{}.Ibytes))
	ifmdObytes = ifmdData + int(unsafe.Offsetof(unix.IfData64{}.Obytes))
)

func parseIfmibdata(b []byte) (nicCounter, bool) {
	if len(b) < ifmdSize {
		return nicCounter{}, false
	}
	name := unix.ByteSliceToString(b[:unix.IFNAMSIZ])
	if name == "" {
		return nicCounter{}, false
	}
	return nicCounter{
		name: name,
		rx:   binary.NativeEndian.Uint64(b[ifmdIbytes:]),
		tx:   binary.NativeEndian.Uint64(b[ifmdObytes:]),
		up:   binary.NativeEndian.Uint32(b[ifmdFlags:])&unix.IFF_UP != 0,
	}, true
}
