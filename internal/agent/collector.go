// Package agent collects host metrics and pushes them to the server.
package agent

import (
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/mem"

	"monitoring/internal/proto"
)

const (
	diskUsageEvery = 30 * time.Second
	staticEvery    = 60 * time.Second
)

// Collector holds the state needed to turn cumulative counters into rates.
// It is not safe for concurrent use: only the Runner's sampling goroutine
// calls it. SetDocker is the exception (atomic), so the sender can apply
// the server's answer directly.
type Collector struct {
	version string

	cpuID    cpuIdentity
	cpu      cpuSampler
	net      netSampler
	diskIO   diskIOSampler
	sensors  sensorPaths
	docker   *dockerCollector
	dockerOn atomic.Bool // set from the server's reply
	smart    *smartReader
	smartGen int // last S.M.A.R.T. generation sent
	gpu      *gpuReader

	last     time.Time
	diskAt   time.Time
	static   *proto.Static
	staticAt time.Time
}

// SetDocker turns container collection on or off (decided in the dashboard).
func (c *Collector) SetDocker(on bool) { c.dockerOn.Store(on) }

func NewCollector(version string) *Collector {
	c := &Collector{version: version, cpuID: readCPUIdentity(), sensors: discoverSensors()}
	var total uint64
	if v, err := mem.VirtualMemory(); err == nil {
		total = v.Total
	}
	c.docker = newDockerCollector(total)
	c.smart = newSmartReader()
	c.gpu = newGPUReader()
	// Prime counter-based samplers so the first real sample has rates.
	c.Sample(time.Now())
	c.diskAt, c.smartGen = time.Time{}, 0 // the priming sample is discarded
	return c
}

// Static returns the host description, rebuilt at most once a minute.
func (c *Collector) Static() *proto.Static {
	if c.static == nil || time.Since(c.staticAt) >= staticEvery {
		c.static, c.staticAt = c.buildStatic(), time.Now()
	}
	return c.static
}

// Sample measures everything that changes second to second.
func (c *Collector) Sample(now time.Time) proto.Sample {
	secs := 0.0
	if !c.last.IsZero() {
		secs = now.Sub(c.last).Seconds()
	}
	c.last = now

	s := proto.Sample{TS: now.UnixMilli()}
	s.CPU, s.Cores = c.cpu.sample()
	s.Load = loadAvg()
	s.MHz = cpuMHz()

	if v, err := mem.VirtualMemory(); err == nil {
		s.MemUsed = v.Total - v.Available
		s.MemAvail = v.Available
		s.MemCached = v.Cached
	}
	if sw, err := mem.SwapMemory(); err == nil {
		s.SwapUsed = sw.Used
	}

	s.TempCPU, s.Temps, s.Fans = c.sensors.read()
	s.PowerW = c.sensors.power()
	s.DiskRead, s.DiskWrite = c.diskIO.sample(secs)
	s.NetRx, s.NetTx, s.NICs = c.net.sample(secs)

	if c.diskAt.IsZero() || now.Sub(c.diskAt) >= diskUsageEvery {
		s.Disks = diskUsage()
		c.diskAt = now
	}
	if c.dockerOn.Load() {
		s.Containers, s.DockerErr = c.docker.sample(secs)
	}
	s.Smart, c.smartGen = c.smart.since(c.smartGen)
	s.GPUs = c.gpu.get()
	return s
}

// ForceDiskUsage makes the next sample include disk usage (e.g. after the
// server lost its state and asked for static info again).
func (c *Collector) ForceDiskUsage() { c.diskAt, c.smartGen = time.Time{}, 0 }
