//go:build darwin

package agent

import (
	"encoding/binary"
	"math"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"monitoring/internal/proto"
)

// macOS has no sysfs: temperatures, fans and power come from the AppleSMC
// IOKit service, which an unprivileged process may open. IOKit is called
// through purego (no cgo), so the darwin agent still cross-compiles.
//
// Keys differ per model, so they are found once by enumerating the SMC:
//   Tp0*/Tp1*/Te0* Apple Silicon CPU cores, TC0P/TC0D Intel CPU
//   F<n>Ac fan speed, PSTR system power (PDTR DC input as fallback)

const (
	smcSelector   = 2 // kSMCHandleYPCEvent
	smcReadBytes  = 5
	smcReadIndex  = 8
	smcReadKeyInf = 9
)

// smcKeyData mirrors SMCKeyData_t from the AppleSMC user client (80 bytes).
type smcKeyData struct {
	key  uint32
	vers struct {
		major, minor, build, reserved uint8
		release                       uint16
	}
	pLimit struct {
		version, length            uint16
		cpuPLimit, gpuPLimit, memP uint32
	}
	keyInfo struct {
		dataSize, dataType uint32
		dataAttributes     uint8
	}
	result, status, data8 uint8
	data32                uint32
	bytes                 [32]byte
}

// Reading ~50 SMC keys takes ~5 ms, so temperatures and fans are cached
// (see sensorEvery).
type smcCache struct {
	at    time.Time
	avg   *float64
	temps []proto.Sensor
	fans  []proto.Fan
}

type smcKey struct {
	name  string
	code  uint32
	size  uint32
	dtype string
}

type sensorPaths struct {
	cache    *smcCache
	conn     uint32
	call     func(conn, selector uint32, in unsafe.Pointer, inSize uintptr, out unsafe.Pointer, outSize *uintptr) int32
	temps    []smcKey // CPU only: the SMC exposes dozens of board sensors
	fans     []smcKey
	powerKey *smcKey
}

func fourcc(s string) uint32 { return binary.BigEndian.Uint32([]byte(s)) }

func unfourcc(v uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return string(b[:])
}

func discoverSensors() (sp sensorPaths) {
	defer func() {
		if recover() != nil { // a missing symbol must not take the agent down
			sp = sensorPaths{}
		}
	}()
	iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return sensorPaths{}
	}
	libc, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return sensorPaths{}
	}
	var (
		serviceMatching   func(name string) uintptr
		getMatchingServce func(mainPort uint32, matching uintptr) uint32
		serviceOpen       func(service, task, typ uint32, conn *uint32) int32
		objectRelease     func(obj uint32) int32
	)
	purego.RegisterLibFunc(&serviceMatching, iokit, "IOServiceMatching")
	purego.RegisterLibFunc(&getMatchingServce, iokit, "IOServiceGetMatchingService")
	purego.RegisterLibFunc(&serviceOpen, iokit, "IOServiceOpen")
	purego.RegisterLibFunc(&objectRelease, iokit, "IOObjectRelease")
	purego.RegisterLibFunc(&sp.call, iokit, "IOConnectCallStructMethod")
	taskSym, err := purego.Dlsym(libc, "mach_task_self_")
	if err != nil {
		return sensorPaths{}
	}
	task := **(**uint32)(unsafe.Pointer(&taskSym)) // reinterpret the symbol address

	// Main port 0 = kIOMainPortDefault; the matching dict is consumed.
	svc := getMatchingServce(0, serviceMatching("AppleSMC"))
	if svc == 0 {
		return sensorPaths{}
	}
	defer objectRelease(svc)
	if serviceOpen(svc, task, 0, &sp.conn) != 0 {
		return sensorPaths{}
	}

	count, ok := sp.readRaw(smcKey{code: fourcc("#KEY"), size: 4})
	if !ok {
		return sensorPaths{}
	}
	n := min(binary.BigEndian.Uint32(count), 4096)
	var intelCPU []smcKey
	for i := uint32(0); i < n; i++ {
		in := smcKeyData{data8: smcReadIndex, data32: i}
		out, ok := sp.do(&in)
		if !ok {
			continue
		}
		name := unfourcc(out.key)
		switch {
		case strings.HasPrefix(name, "Tp0"), strings.HasPrefix(name, "Tp1"), strings.HasPrefix(name, "Te0"):
			if k, ok := sp.info(name); ok {
				sp.temps = append(sp.temps, k)
			}
		case name == "TC0P" || name == "TC0D" || name == "TC0E" || name == "TC0F":
			if k, ok := sp.info(name); ok {
				intelCPU = append(intelCPU, k)
			}
		case len(name) == 4 && name[0] == 'F' && name[2:] == "Ac" && name[1] >= '0' && name[1] <= '9':
			if k, ok := sp.info(name); ok {
				sp.fans = append(sp.fans, k)
			}
		case name == "PSTR":
			if k, ok := sp.info(name); ok {
				sp.powerKey = &k
			}
		case name == "PDTR":
			if sp.powerKey == nil {
				if k, ok := sp.info(name); ok {
					sp.powerKey = &k
				}
			}
		}
	}
	if len(sp.temps) == 0 {
		sp.temps = intelCPU
	}
	// Drop channels with no sensor behind them (read as 0 or garbage).
	live := sp.temps[:0]
	for _, k := range sp.temps {
		if v, ok := sp.value(k); ok && v > 1 && v < 125 {
			live = append(live, k)
		}
	}
	sp.temps = live
	sort.Slice(sp.temps, func(i, j int) bool { return sp.temps[i].name < sp.temps[j].name })
	sort.Slice(sp.fans, func(i, j int) bool { return sp.fans[i].name < sp.fans[j].name })
	sp.cache = &smcCache{}
	return sp
}

func (sp *sensorPaths) do(in *smcKeyData) (smcKeyData, bool) {
	var out smcKeyData
	size := unsafe.Sizeof(out)
	rc := sp.call(sp.conn, smcSelector, unsafe.Pointer(in), unsafe.Sizeof(*in), unsafe.Pointer(&out), &size)
	return out, rc == 0 && out.result == 0
}

func (sp *sensorPaths) info(name string) (smcKey, bool) {
	in := smcKeyData{key: fourcc(name), data8: smcReadKeyInf}
	out, ok := sp.do(&in)
	if !ok || out.keyInfo.dataSize == 0 || out.keyInfo.dataSize > 32 {
		return smcKey{}, false
	}
	return smcKey{name: name, code: fourcc(name), size: out.keyInfo.dataSize, dtype: unfourcc(out.keyInfo.dataType)}, true
}

func (sp *sensorPaths) readRaw(k smcKey) ([]byte, bool) {
	in := smcKeyData{key: k.code, data8: smcReadBytes}
	in.keyInfo.dataSize = k.size
	out, ok := sp.do(&in)
	if !ok {
		return nil, false
	}
	return out.bytes[:k.size], true
}

func (sp *sensorPaths) value(k smcKey) (float64, bool) {
	b, ok := sp.readRaw(k)
	if !ok {
		return 0, false
	}
	switch {
	case strings.HasPrefix(k.dtype, "flt") && len(b) >= 4:
		v := float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case strings.HasPrefix(k.dtype, "sp78") && len(b) >= 2:
		return float64(int16(binary.BigEndian.Uint16(b))) / 256, true
	case strings.HasPrefix(k.dtype, "fpe2") && len(b) >= 2:
		return float64(binary.BigEndian.Uint16(b)) / 4, true
	case strings.HasPrefix(k.dtype, "ui") && len(b) > 0:
		var v uint64
		for _, x := range b {
			v = v<<8 | uint64(x)
		}
		return float64(v), true
	}
	return 0, false
}

func (sp sensorPaths) read() (*float64, []proto.Sensor, []proto.Fan) {
	if sp.call == nil {
		return nil, nil, nil
	}
	c := sp.cache
	if sensorDue(c.at) {
		c.at = time.Now() // before the read, so its ~5 ms do not delay the next refresh
		c.avg, c.temps, c.fans = sp.readNow()
	}
	return c.avg, c.temps, c.fans
}

func (sp sensorPaths) readNow() (cpuAvg *float64, temps []proto.Sensor, fans []proto.Fan) {
	// Dozens of per-core probes are summarised per cluster: Tp* performance
	// cores, Te* efficiency cores (Intel keys fall into "CPU").
	type agg struct {
		sum, max float64
		n        int
	}
	groups := map[string]*agg{}
	var order []string
	var all agg
	for _, k := range sp.temps {
		v, ok := sp.value(k)
		if !ok || v <= 1 || v >= 125 {
			continue
		}
		g := "CPU"
		switch k.name[:2] {
		case "Tp":
			g = "P코어"
		case "Te":
			g = "E코어"
		}
		a := groups[g]
		if a == nil {
			a = &agg{}
			groups[g] = a
			order = append(order, g)
		}
		for _, x := range []*agg{a, &all} {
			x.sum += v
			x.n++
			x.max = math.Max(x.max, v)
		}
	}
	if all.n > 0 {
		cpuAvg = ptr(round(all.sum/float64(all.n), 1))
	}
	sort.Strings(order)
	for _, g := range order {
		a := groups[g]
		temps = append(temps,
			proto.Sensor{Label: g + " 평균", C: round(a.sum/float64(a.n), 1)},
			proto.Sensor{Label: g + " 최고", C: round(a.max, 1)})
	}
	for i, k := range sp.fans {
		if v, ok := sp.value(k); ok && v >= 0 {
			fans = append(fans, proto.Fan{Label: "Fan " + string(rune('1'+i)), RPM: int(v)})
		}
	}
	return cpuAvg, temps, fans
}

func (sp sensorPaths) power() *float64 {
	if sp.call == nil || sp.powerKey == nil {
		return nil
	}
	if v, ok := sp.value(*sp.powerKey); ok && v > 0 && v < 2000 {
		return ptr(round(v, 1))
	}
	return nil
}

// The kernel rejects any other struct size.
var _ [unsafe.Sizeof(smcKeyData{}) - 80]byte
var _ [80 - unsafe.Sizeof(smcKeyData{})]byte
