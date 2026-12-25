package agent

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"monitoring/internal/proto"
)

// cpuIdentity never changes while the process runs, so it is read once.
type cpuIdentity struct {
	model   string
	cores   int
	threads int
	maxMHz  float64
	kinds   string // P/E per logical CPU, hybrid CPUs only
	lpCores []int  // the low-power ones among the E
}

func readCPUIdentity() cpuIdentity {
	id := cpuIdentity{threads: runtime.NumCPU()}
	if n, err := cpu.Counts(true); err == nil && n > 0 {
		id.threads = n
	}
	if n, err := cpu.Counts(false); err == nil && n > 0 {
		id.cores = n
	}
	if infos, err := cpu.Info(); err == nil && len(infos) > 0 {
		id.model = cleanName(infos[0].ModelName)
		id.maxMHz = infos[0].Mhz
	}
	if runtime.GOOS == "linux" {
		if id.model == "" {
			id.model = linuxCPUName()
		}
		if v, ok := readInt("/sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq"); ok {
			id.maxMHz = float64(v) / 1000
		}
	}
	if id.model == "" {
		id.model = "Unknown"
	}
	id.setKinds(coreKinds())
	return id
}

// setKinds takes coreKinds' answer: P, E or L (low-power E) per logical CPU.
func (id *cpuIdentity) setKinds(k string) {
	if len(k) != id.threads || !strings.Contains(k, "P") || !strings.ContainsAny(k, "EL") {
		return
	}
	id.kinds = strings.ReplaceAll(k, "L", "E")
	for i := range k {
		if k[i] == 'L' {
			id.lpCores = append(id.lpCores, i)
		}
	}
}

// buildStatic gathers the rarely-changing host description and hashes it so
// the agent can tell when it must be re-sent.
func (c *Collector) buildStatic() *proto.Static {
	s := &proto.Static{
		AgentVersion: c.version,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		CPUModel:     c.cpuID.model,
		CPUCores:     c.cpuID.cores,
		CPUThreads:   c.cpuID.threads,
		CoreKinds:    c.cpuID.kinds,
		LPCores:      c.cpuID.lpCores,
		CPUMaxMHz:    round(c.cpuID.maxMHz, 0),
		NICs:         nicInfos(),
		Docker:       c.docker.available(),
	}
	s.Hostname, _ = os.Hostname()
	var arch string
	s.OSVersion, arch = hostOS()
	if arch != "" {
		s.Arch = arch
	}
	// Read each time: cheap (/proc/stat, a sysctl), and it moves when a
	// board without a clock (Raspberry Pi) sets its time after booting.
	if bt, err := host.BootTime(); err == nil {
		s.BootTime = int64(bt)
	}
	if v, err := mem.VirtualMemory(); err == nil {
		s.MemTotal = v.Total
	}
	if sw, err := mem.SwapMemory(); err == nil {
		s.SwapTotal = sw.Total
	}

	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	s.Hash = hex.EncodeToString(sum[:8])
	return s
}

// The OS name, version and kernel change only with an update, which on
// macOS and Windows means a reboot (and a fresh agent); a Linux point
// release may land without one, so they are read again hourly. host.Info()
// is not used: on macOS it runs `sw_vers` and `ioreg` and walks the process
// table for fields the agent does not send, and one failing part of it
// blanked all the others.
const osInfoEvery = time.Hour

var osInfo struct {
	sync.Mutex
	at            time.Time
	version, arch string
}

func hostOS() (version, arch string) {
	osInfo.Lock()
	defer osInfo.Unlock()
	if osInfo.at.IsZero() || time.Since(osInfo.at) >= osInfoEvery {
		info := &host.InfoStat{}
		info.Platform, info.PlatformVersion = platformInfo()
		info.KernelVersion, _ = host.KernelVersion()
		info.KernelArch, _ = host.KernelArch()
		osInfo.version, osInfo.arch, osInfo.at = osVersion(info), info.KernelArch, time.Now()
	}
	return osInfo.version, osInfo.arch
}

func osVersion(info *host.InfoStat) string {
	name := info.Platform
	switch runtime.GOOS {
	case "darwin":
		name = "macOS"
	case "linux":
		if name != "" {
			name = strings.ToUpper(name[:1]) + name[1:]
		}
	}
	v := strings.TrimSpace(name + " " + info.PlatformVersion)
	if info.KernelVersion != "" && runtime.GOOS != "windows" {
		v += " (kernel " + info.KernelVersion + ")"
	}
	return v
}

var armImplementers = map[string]string{
	"0x41": "ARM", "0x42": "Broadcom", "0x43": "Cavium", "0x4e": "NVIDIA",
	"0x50": "APM", "0x51": "Qualcomm", "0x53": "Samsung", "0x56": "Marvell",
	"0x61": "Apple", "0x69": "Intel", "0xc0": "Ampere",
}

// linuxCPUName covers ARM boards, whose /proc/cpuinfo lacks "model name".
func linuxCPUName() string {
	fields := map[string]string{}
	if f, err := os.Open("/proc/cpuinfo"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), ":")
			if !ok {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			if _, seen := fields[k]; !seen {
				fields[k] = strings.TrimSpace(v)
			}
		}
		f.Close()
	}
	for _, k := range []string{"model name", "hardware", "machine"} {
		if n := cleanName(fields[k]); n != "" {
			return n
		}
	}
	for _, p := range []string{"/sys/firmware/devicetree/base/model", "/proc/device-tree/model"} {
		if s, ok := readTrim(p); ok {
			if n := cleanName(s); n != "" {
				return n // e.g. "Raspberry Pi 5 Model B Rev 1.0"
			}
		}
	}
	if impl := armImplementers[strings.ToLower(fields["cpu implementer"])]; impl != "" {
		return fmt.Sprintf("%s ARMv%s CPU", impl, fields["cpu architecture"])
	}
	return ""
}
