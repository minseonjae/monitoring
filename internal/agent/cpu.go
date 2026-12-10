package agent

import (
	"runtime"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
)

// cpuSampler computes usage from cumulative cpu times between calls.
type cpuSampler struct {
	prev []cpu.TimesStat
}

func busyTotal(t cpu.TimesStat) (busy, total float64) {
	total = t.User + t.System + t.Idle + t.Nice + t.Iowait + t.Irq + t.Softirq + t.Steal
	// On Linux guest time is already included in user/nice.
	if runtime.GOOS != "linux" {
		total += t.Guest + t.GuestNice
	}
	return total - t.Idle - t.Iowait, total
}

// sample returns overall and per-core usage since the previous call. The
// first call establishes the baseline and returns nil.
func (c *cpuSampler) sample() (float64, []float64) {
	cur, err := cpu.Times(true)
	if err != nil || len(cur) == 0 {
		return 0, nil
	}
	prev := c.prev
	c.prev = cur
	if len(prev) != len(cur) {
		return 0, nil
	}

	cores := make([]float64, len(cur))
	var busySum, totalSum float64
	for i := range cur {
		pb, pt := busyTotal(prev[i])
		cb, ct := busyTotal(cur[i])
		db, dt := cb-pb, ct-pt
		if dt > 0 {
			cores[i] = round(min(max(db/dt*100, 0), 100), 1)
		}
		busySum += max(db, 0)
		totalSum += max(dt, 0)
	}
	overall := 0.0
	if totalSum > 0 {
		overall = round(min(busySum/totalSum*100, 100), 1)
	}
	return overall, cores
}

func loadAvg() []float64 {
	if runtime.GOOS == "windows" {
		return nil
	}
	a, err := load.Avg()
	if err != nil {
		return nil
	}
	return []float64{round(a.Load1, 2), round(a.Load5, 2), round(a.Load15, 2)}
}

func cpuMHz() *float64 {
	if runtime.GOOS != "linux" {
		return nil
	}
	if v, ok := readInt("/sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq"); ok {
		return ptr(float64(v) / 1000)
	}
	return nil
}
