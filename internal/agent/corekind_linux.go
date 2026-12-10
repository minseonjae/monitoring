//go:build linux

package agent

import (
	"os"
	"strconv"
	"strings"
)

// coreKinds: Intel hybrid CPUs (12th gen+) list their performance and
// efficiency CPUs under separate PMU devices.
func coreKinds() string {
	p := cpuList("/sys/devices/cpu_core/cpus")
	e := cpuList("/sys/devices/cpu_atom/cpus")
	if len(p) == 0 || len(e) == 0 {
		return ""
	}
	n := 0
	for _, c := range append(p, e...) {
		n = max(n, c+1)
	}
	b := []byte(strings.Repeat("?", n))
	for _, c := range p {
		b[c] = 'P'
	}
	for _, c := range e {
		b[c] = 'E'
	}
	if strings.Contains(string(b), "?") {
		return ""
	}
	return string(b)
}

// cpuList parses the kernel's "0-7,16,18-19" format.
func cpuList(path string) []int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []int
	for _, part := range strings.Split(strings.TrimSpace(string(raw)), ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			return nil
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a || b-a > 4096 {
				return nil
			}
		}
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
	}
	return out
}
