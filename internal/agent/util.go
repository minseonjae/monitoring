package agent

import (
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

func ptr[T any](v T) *T { return &v }

func readTrim(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(strings.Trim(string(b), "\x00")), true
}

func readInt(path string) (int64, bool) {
	s, ok := readTrim(path)
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil
}

// rate turns two cumulative counters into a per-second rate. Counter resets
// (reboot, interface re-created) yield 0 rather than a huge negative spike.
func rate(prev, cur uint64, secs float64) float64 {
	if secs <= 0 || cur < prev {
		return 0
	}
	return round(float64(cur-prev)/secs, 0)
}

var placeholderNames = map[string]bool{
	"": true, "-": true, "n/a": true, "na": true, "none": true,
	"null": true, "unknown": true, "to be filled by o.e.m.": true,
}

func cleanName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if placeholderNames[strings.ToLower(s)] {
		return ""
	}
	return s
}

// Temperatures and fans change slowly, and reading them costs hardware
// access (SMC calls on macOS; on Linux coretemp IPIs, NVMe and SATA
// commands, ACPI methods), so they are refreshed at most every sensorEvery,
// even in 1 s live mode.
const sensorEvery = 5 * time.Second

// sensorDue reports whether a reading started at 'at' should be refreshed.
// Samples fire on interval boundaries with some jitter: without the slack a
// 5 s refresh would land just short of 5 s and slip to every other tick.
func sensorDue(at time.Time) bool {
	return at.IsZero() || time.Since(at) >= sensorEvery-500*time.Millisecond
}
