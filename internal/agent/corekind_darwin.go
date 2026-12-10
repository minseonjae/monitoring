//go:build darwin

package agent

import (
	"bufio"
	"bytes"
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// coreKinds reads each CPU's cluster type from the device tree (Apple
// Silicon: "E" or "P" per logical CPU). Run once at start-up.
func coreKinds() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-p", "IODeviceTree", "-r", "-n", "cpus", "-d", "2").Output()
	if err == nil {
		if k := parseIORegCPUs(out); k != "" {
			return k
		}
	}
	// Fallback: counts per performance level; Apple numbers the efficiency
	// cluster first.
	p, err1 := unix.SysctlUint32("hw.perflevel0.logicalcpu")
	e, err2 := unix.SysctlUint32("hw.perflevel1.logicalcpu")
	if err1 != nil || err2 != nil || p == 0 || e == 0 {
		return ""
	}
	return strings.Repeat("E", int(e)) + strings.Repeat("P", int(p))
}

func parseIORegCPUs(out []byte) string {
	kinds := map[int]byte{}
	id, typ := -1, byte(0)
	flush := func() {
		if id >= 0 && (typ == 'E' || typ == 'P') {
			kinds[id] = typ
		}
		id, typ = -1, 0
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.Contains(line, "+-o cpu") && !strings.Contains(line, "+-o cpus"):
			flush()
		case strings.Contains(line, `"logical-cpu-id" =`):
			v := strings.TrimSpace(line[strings.LastIndex(line, "=")+1:])
			if n, err := strconv.Atoi(v); err == nil {
				id = n
			}
		case strings.Contains(line, `"cluster-type" = <"`):
			i := strings.Index(line, `<"`)
			if i >= 0 && i+2 < len(line) {
				typ = line[i+2]
			}
		}
	}
	flush()
	b := make([]byte, len(kinds))
	for i := range b {
		k, ok := kinds[i]
		if !ok {
			return ""
		}
		b[i] = k
	}
	return string(b)
}
