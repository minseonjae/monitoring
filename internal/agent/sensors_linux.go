package agent

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"monitoring/internal/proto"
)

// cpuSensorChips report CPU temperature: coretemp (Intel), k10temp/zenpower
// (AMD), cpu_thermal (Raspberry Pi and other SoCs).
var cpuSensorChips = []string{"coretemp", "k10temp", "zenpower", "cpu_thermal", "cpu-thermal", "soc_thermal"}

// acpitz is the ACPI thermal zone: on most PCs a board reading (often a
// fixed 27.8 °C), not the CPU. Averaged in next to coretemp it pulled the
// CPU value down, so it only stands in when nothing better exists.
const acpiZone = "acpitz"

func isCPUChip(chip string) bool {
	chip = strings.ToLower(chip)
	for _, k := range cpuSensorChips {
		if strings.Contains(chip, k) {
			return true
		}
	}
	return false
}

// cpuChannels picks the channels of one CPU chip that make up the CPU
// temperature: the package reading where the chip has one (coretemp
// "Package id N"; k10temp/zenpower "Tdie", else "Tctl", which on some Ryzen
// carries a fan-control offset over Tdie). Per-core and per-CCD channels then
// only appear in the sensor list. A chip without such labels counts whole.
func cpuChannels(labels []string) []bool {
	use := make([]bool, len(labels))
	for _, want := range []string{"Package id", "Physical id", "Tdie", "Tctl"} {
		found := false
		for i, l := range labels {
			if strings.HasPrefix(l, want) {
				use[i], found = true, true
			}
		}
		if found {
			return use
		}
	}
	for i := range use {
		use[i] = true
	}
	return use
}

// sensorPaths are discovered once: globbing sysfs every second is wasteful,
// and hwmon devices do not appear at runtime on these machines.
type sensorPaths struct {
	temps []sensorPath
	fans  []sensorPath
	rapl  *raplMeter
	cache *sensorCache // shared by the copies of this value
}

type sensorPath struct {
	label string
	path  string
	cpu   bool
}

type sensorCache struct {
	at    time.Time
	avg   *float64
	temps []proto.Sensor
	fans  []proto.Fan
}

func discoverSensors() sensorPaths {
	sp := sensorPaths{cache: &sensorCache{}}
	var acpi []int // indexes of acpitz channels in sp.temps
	dirs, _ := filepath.Glob("/sys/class/hwmon/hwmon*")
	sort.Strings(dirs)
	for _, dir := range dirs {
		chip, _ := readTrim(filepath.Join(dir, "name"))
		temps, _ := filepath.Glob(filepath.Join(dir, "temp*_input"))
		sort.Strings(temps)
		first := len(sp.temps)
		raw := make([]string, 0, len(temps))
		for _, in := range temps {
			label, ok := readTrim(strings.TrimSuffix(in, "_input") + "_label")
			raw = append(raw, label)
			if !ok || label == "" {
				label = chip
			} else if !strings.Contains(strings.ToLower(label), strings.ToLower(chip)) {
				label = chip + " " + label
			}
			sp.temps = append(sp.temps, sensorPath{label: label, path: in})
		}
		switch {
		case isCPUChip(chip):
			for i, use := range cpuChannels(raw) {
				sp.temps[first+i].cpu = use
			}
		case strings.EqualFold(chip, acpiZone):
			for i := first; i < len(sp.temps); i++ {
				acpi = append(acpi, i)
			}
		}
		fans, _ := filepath.Glob(filepath.Join(dir, "fan*_input"))
		sort.Strings(fans)
		for i, in := range fans {
			label, ok := readTrim(strings.TrimSuffix(in, "_input") + "_label")
			if !ok || label == "" {
				label = fmt.Sprintf("%s fan%d", chip, i+1)
			}
			sp.fans = append(sp.fans, sensorPath{label: label, path: in})
		}
	}
	sp.rapl = newRAPL()
	hasCPU := func() bool {
		for _, t := range sp.temps {
			if t.cpu {
				return true
			}
		}
		return false
	}
	// Boards without hwmon CPU chips still expose thermal zones.
	var acpiZones []sensorPath
	if !hasCPU() {
		zones, _ := filepath.Glob("/sys/class/thermal/thermal_zone*")
		for _, z := range zones {
			typ, _ := readTrim(filepath.Join(z, "type"))
			t := sensorPath{label: typ, path: filepath.Join(z, "temp"), cpu: true}
			switch lower := strings.ToLower(typ); {
			case isCPUChip(typ) || strings.Contains(lower, "cpu") || lower == "x86_pkg_temp":
				sp.temps = append(sp.temps, t)
			case lower == acpiZone:
				acpiZones = append(acpiZones, t)
			}
		}
	}
	if !hasCPU() {
		for _, i := range acpi {
			sp.temps[i].cpu = true
		}
		if len(acpi) == 0 {
			sp.temps = append(sp.temps, acpiZones...)
		}
	}
	return sp
}

func (sp sensorPaths) read() (*float64, []proto.Sensor, []proto.Fan) {
	c := sp.cache
	if c == nil {
		return sp.readNow()
	}
	if sensorDue(c.at) {
		c.at = time.Now()
		c.avg, c.temps, c.fans = sp.readNow()
	}
	return c.avg, c.temps, c.fans
}

func (sp sensorPaths) readNow() (cpuAvg *float64, temps []proto.Sensor, fans []proto.Fan) {
	var sum float64
	var n int
	for _, t := range sp.temps {
		v, ok := readInt(t.path)
		if !ok {
			continue
		}
		c := round(float64(v)/1000, 1)
		if c <= 0 || c > 150 {
			continue // unconnected channel
		}
		temps = append(temps, proto.Sensor{Label: t.label, C: c})
		if t.cpu {
			sum += c
			n++
		}
	}
	if n > 0 {
		cpuAvg = ptr(round(sum/float64(n), 1))
	}
	for _, f := range sp.fans {
		if v, ok := readInt(f.path); ok {
			fans = append(fans, proto.Fan{Label: f.label, RPM: int(v)})
		}
	}
	return cpuAvg, temps, fans
}

// raplMeter turns Intel/AMD RAPL package energy counters into watts. Only
// root can read energy_uj (CVE-2020-8694), which the agent service is.
type raplMeter struct {
	paths  []string
	maxUJ  []uint64
	prev   []uint64
	prevAt time.Time
}

func newRAPL() *raplMeter {
	dirs, _ := filepath.Glob("/sys/class/powercap/intel-rapl:[0-9]*")
	m := &raplMeter{}
	for _, d := range dirs {
		if strings.Count(filepath.Base(d), ":") != 1 { // packages only, not subzones
			continue
		}
		if _, ok := readInt(filepath.Join(d, "energy_uj")); !ok {
			continue
		}
		mx, _ := readInt(filepath.Join(d, "max_energy_range_uj"))
		m.paths = append(m.paths, filepath.Join(d, "energy_uj"))
		m.maxUJ = append(m.maxUJ, uint64(mx))
	}
	if len(m.paths) == 0 {
		return nil
	}
	m.prev = make([]uint64, len(m.paths))
	return m
}

func (sp sensorPaths) power() *float64 {
	m := sp.rapl
	if m == nil {
		return nil
	}
	now := time.Now()
	secs := now.Sub(m.prevAt).Seconds()
	// Read every package first, then commit, so a failed read leaves
	// prev and prevAt consistent.
	cur := make([]uint64, len(m.paths))
	for i, p := range m.paths {
		v, ok := readInt(p)
		if !ok {
			return nil
		}
		cur[i] = uint64(v)
	}
	var joules float64
	valid := true
	for i := range cur {
		switch {
		case cur[i] >= m.prev[i]:
			joules += float64(cur[i]-m.prev[i]) / 1e6
		case m.maxUJ[i] > m.prev[i]: // counter wrapped
			joules += float64(m.maxUJ[i]-m.prev[i]+cur[i]) / 1e6
		default: // wrapped with an unknown range: skip this reading
			valid = false
		}
	}
	copy(m.prev, cur)
	first := m.prevAt.IsZero()
	m.prevAt = now
	if first || secs <= 0 || !valid {
		return nil
	}
	return ptr(round(joules/secs, 1))
}
