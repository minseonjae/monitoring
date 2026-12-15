package server

import (
	"sort"
	"time"

	"monitoring/internal/proto"
)

// hostSummary is one card on the overview.
type hostSummary struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Online     bool      `json:"online"`
	LastSeen   int64     `json:"last_seen,omitempty"`
	OS         string    `json:"os,omitempty"`
	OSVersion  string    `json:"os_version,omitempty"`
	Hostname   string    `json:"hostname,omitempty"`
	CPUModel   string    `json:"cpu_model,omitempty"`
	Threads    int       `json:"threads,omitempty"`
	MemTotal   uint64    `json:"mem_total,omitempty"`
	Uptime     int64     `json:"uptime,omitempty"`
	CPU        *float64  `json:"cpu,omitempty"`
	MemUsed    uint64    `json:"mem_used,omitempty"`
	TS         int64     `json:"ts,omitempty"` // time of the newest sample, ms (online only)
	Load       []float64 `json:"load,omitempty"`
	Temp       *float64  `json:"temp,omitempty"`
	Power      *float64  `json:"power,omitempty"`
	DiskR      float64   `json:"disk_r"`
	DiskW      float64   `json:"disk_w"`
	NetRx      float64   `json:"net_rx"`
	NetTx      float64   `json:"net_tx"`
	DiskPct    *float64  `json:"disk_pct,omitempty"`  // fullest filesystem
	Docker     bool      `json:"docker,omitempty"`    // a Docker socket was found
	DockerOn   bool      `json:"docker_on,omitempty"` // containers are collected
	CtrRun     int       `json:"ctr_running"`
	CtrTotal   int       `json:"ctr_total"`
	DockerErr  string    `json:"docker_err,omitempty"`
	Alerts     []string  `json:"alerts,omitempty"`      // open alerts
	Source     string    `json:"source,omitempty"`      // "synology" for polled NAS
	SourceErr  string    `json:"source_err,omitempty"`  // why it is not reporting
	KeyPending bool      `json:"key_pending,omitempty"` // secret rotation not yet picked up
	// SkewSec: the agent's clock is this far behind the server's (negative:
	// ahead), when it is off by 10 s or more. Samples are stored by the
	// agent's timestamps, so charts would be shifted.
	SkewSec int `json:"skew_sec,omitempty"`
}

// skewWarn: smaller clock differences are network delay or not worth a word.
const skewWarn = 10_000 // ms

// hostDetail is pushed every second to a client viewing one host.
type hostDetail struct {
	hostSummary
	Static *proto.Static     `json:"static,omitempty"`
	Disks  []proto.DiskUsage `json:"disks"`
	Smart  []proto.Smart     `json:"smart,omitempty"`
	Sample *proto.Sample     `json:"sample,omitempty"`
}

func (s *State) summaryLocked(h *hostState, now time.Time) hostSummary {
	v := hostSummary{ID: h.id, Name: h.name, Online: s.online(h, now), Alerts: h.alerts, Source: h.source, SourceErr: h.sourceErr, DockerOn: h.dockerOn, KeyPending: h.pendingSecret != ""}
	if !h.lastSeen.IsZero() {
		v.LastSeen = h.lastSeen.Unix()
	}
	if h.skewMs >= skewWarn || h.skewMs <= -skewWarn {
		v.SkewSec = int(h.skewMs / 1000)
	}
	if st := h.static; st != nil {
		v.OS, v.OSVersion, v.Hostname = st.OS, st.OSVersion, st.Hostname
		v.CPUModel, v.Threads, v.MemTotal, v.Docker = st.CPUModel, st.CPUThreads, st.MemTotal, st.Docker
		if st.BootTime > 0 {
			// As of the last report, not now: a frame then changes only
			// when data does, so the live stream can skip unchanged ones
			// (and an offline host's uptime stops at its last report).
			at := now
			if !h.lastSeen.IsZero() {
				at = h.lastSeen
			}
			v.Uptime = at.Unix() - st.BootTime
		}
	}
	for _, d := range h.disks {
		if d.Total > 0 {
			p := float64(d.Used) / float64(d.Total) * 100
			if v.DiskPct == nil || p > *v.DiskPct {
				v.DiskPct = &p
			}
		}
	}
	if smp := h.last; smp != nil && v.Online {
		v.CPU, v.TS = f(smp.CPU), smp.TS
		v.MemUsed, v.Load, v.Temp, v.Power = smp.MemUsed, smp.Load, smp.TempCPU, smp.PowerW
		v.DiskR, v.DiskW, v.NetRx, v.NetTx = smp.DiskRead, smp.DiskWrite, smp.NetRx, smp.NetTx
		v.DockerErr = smp.DockerErr
		for _, c := range smp.Containers {
			v.CtrTotal++
			if c.State == "running" {
				v.CtrRun++
			}
		}
	}
	return v
}

func (s *State) Overview(now time.Time) []hostSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]hostSummary, 0, len(s.hosts))
	for _, h := range s.hosts {
		out = append(out, s.summaryLocked(h, now))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID // same name: keep a fixed order
	})
	return out
}

func (s *State) Detail(id string, now time.Time) (*hostDetail, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.hosts[id]
	if h == nil {
		return nil, false
	}
	d := &hostDetail{hostSummary: s.summaryLocked(h, now), Static: h.static, Disks: h.disks, Smart: h.smart}
	if d.Online {
		d.Sample = h.last
	}
	if d.Disks == nil {
		d.Disks = []proto.DiskUsage{}
	}
	return d, true
}

// recentSeries is the in-memory window as columns, for seeding live charts.
type recentSeries struct {
	TS         []int64               `json:"ts"`
	CPU        []float64             `json:"cpu"`
	Mem        []uint64              `json:"mem"`
	Temp       []*float64            `json:"temp"`
	NetRx      []float64             `json:"net_rx"`
	NetTx      []float64             `json:"net_tx"`
	DiskR      []float64             `json:"disk_r"`
	DiskW      []float64             `json:"disk_w"`
	Power      []*float64            `json:"power"`
	Containers map[string]*ctrSeries `json:"containers"`
}

type ctrSeries struct {
	CPU   []*float64 `json:"cpu"`
	Mem   []*float64 `json:"mem"`
	NetRx []*float64 `json:"net_rx"`
	NetTx []*float64 `json:"net_tx"`
	BlkR  []*float64 `json:"blk_r"`
	BlkW  []*float64 `json:"blk_w"`
	PIDs  []*float64 `json:"pids"`
}

// Recent returns the in-memory window. With only set, containers other
// than that one are left out.
func (s *State) Recent(id, only string) (*recentSeries, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.hosts[id]
	if h == nil {
		return nil, false
	}
	n := len(h.ring)
	r := &recentSeries{
		TS: make([]int64, n), CPU: make([]float64, n), Mem: make([]uint64, n), Temp: make([]*float64, n),
		NetRx: make([]float64, n), NetTx: make([]float64, n), DiskR: make([]float64, n), DiskW: make([]float64, n),
		Power: make([]*float64, n), Containers: map[string]*ctrSeries{},
	}
	for i, smp := range h.ring {
		r.TS[i], r.CPU[i], r.Mem[i], r.Temp[i] = smp.TS, smp.CPU, smp.MemUsed, smp.TempCPU
		r.NetRx[i], r.NetTx[i], r.DiskR[i], r.DiskW[i] = smp.NetRx, smp.NetTx, smp.DiskRead, smp.DiskWrite
		r.Power[i] = smp.PowerW
		for _, c := range smp.Containers {
			if c.State != "running" || (only != "" && c.Name != only) {
				continue
			}
			cs := r.Containers[c.Name]
			if cs == nil {
				cs = &ctrSeries{CPU: make([]*float64, n), Mem: make([]*float64, n), NetRx: make([]*float64, n),
					NetTx: make([]*float64, n), BlkR: make([]*float64, n), BlkW: make([]*float64, n), PIDs: make([]*float64, n)}
				r.Containers[c.Name] = cs
			}
			if c.Partial {
				continue // running, but no reading this time: a gap, not zeros
			}
			cs.CPU[i], cs.Mem[i] = f(c.CPU), f(float64(c.MemUsed))
			cs.NetRx[i], cs.NetTx[i], cs.BlkR[i], cs.BlkW[i] = f(c.NetRx), f(c.NetTx), f(c.BlkRead), f(c.BlkWrite)
			cs.PIDs[i] = f(float64(c.PIDs))
		}
	}
	return r, true
}

// recentLite is what an overview card draws: the newest CPU and memory
// points, without the other columns and the containers.
type recentLite struct {
	TS  []int64   `json:"ts"`
	CPU []float64 `json:"cpu"`
	Mem []uint64  `json:"mem"`
}

const litePoints = 120

func (s *State) RecentLite(id string) (*recentLite, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.hosts[id]
	if h == nil {
		return nil, false
	}
	ring := h.ring[max(0, len(h.ring)-litePoints):]
	r := &recentLite{TS: make([]int64, len(ring)), CPU: make([]float64, len(ring)), Mem: make([]uint64, len(ring))}
	for i, smp := range ring {
		r.TS[i], r.CPU[i], r.Mem[i] = smp.TS, smp.CPU, smp.MemUsed
	}
	return r, true
}

// historyTail feeds add with the in-memory samples whose 10 s bucket starts
// after the newest stored row, as rows in the history column order (host,
// or the container only). The DB writer flushes in batches, so without
// this the newest minute of the 1 h chart would be missing.
func (s *State) historyTail(id, container string, after int64, add func(ts int64, vals []*float64)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.hosts[id]
	if h == nil {
		return
	}
	var memTotal, swapTotal uint64
	if h.static != nil {
		memTotal, swapTotal = h.static.MemTotal, h.static.SwapTotal
	}
	for i := range h.ring {
		smp := &h.ring[i]
		ts := smp.TS / 1000
		if ts-ts%tiers[0].secs <= after {
			continue
		}
		if container == "" {
			// Same columns as host_10s; each *_max gets the raw value, the
			// bucket keeps the largest.
			cpu, mem, swap := f(smp.CPU), share(smp.MemUsed, memTotal), share(smp.SwapUsed, swapTotal)
			add(ts, []*float64{cpu, cpu, mem, mem, swap, nil, smp.TempCPU, smp.TempCPU, smp.PowerW,
				f(smp.DiskRead), f(smp.DiskWrite), f(smp.NetRx), f(smp.NetTx)})
			continue
		}
		for _, c := range smp.Containers {
			if c.Name != container || c.State != "running" || c.Partial {
				continue
			}
			cpu, mem := f(c.CPU), f(float64(c.MemUsed))
			add(ts, []*float64{cpu, cpu, mem, mem, f(c.NetRx), f(c.NetTx), f(c.BlkRead), f(c.BlkWrite)})
		}
	}
}

// share is used as a percentage of total, nil if total is unknown.
func share(used, total uint64) *float64 {
	if total == 0 {
		return nil
	}
	return f(float64(used) / float64(total) * 100)
}

// openAlerts counts the open alerts shown on the host cards (nav badge).
func (s *State) openAlerts() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, h := range s.hosts {
		n += len(h.alerts)
	}
	return n
}

// dockerHost is one host's containers on the Docker page.
type dockerHost struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Online     bool      `json:"online"`
	MemTotal   uint64    `json:"mem_total,omitempty"`
	Threads    int       `json:"threads,omitempty"`
	TS         int64     `json:"ts,omitempty"` // sample time, ms
	DockerErr  string    `json:"docker_err,omitempty"`
	Containers []ctrView `json:"containers"`
}

// ctrView is proto.Container for the Docker page: the numbers of a partial
// reading (stats not read this time) are null rather than zeros.
type ctrView struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Image    string   `json:"image"`
	State    string   `json:"state"`
	CPU      *float64 `json:"cpu"`
	MemUsed  *uint64  `json:"mem_used"`
	MemLimit uint64   `json:"mem_limit,omitempty"`
	NetRx    *float64 `json:"net_rx"`
	NetTx    *float64 `json:"net_tx"`
	BlkRead  *float64 `json:"blk_r"`
	BlkWrite *float64 `json:"blk_w"`
	PIDs     int      `json:"pids,omitempty"`
	Partial  bool     `json:"partial,omitempty"`
}

func viewContainers(cs []proto.Container) []ctrView {
	out := make([]ctrView, len(cs))
	for i, c := range cs {
		v := ctrView{ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, MemLimit: c.MemLimit, PIDs: c.PIDs, Partial: c.Partial}
		if !c.Partial {
			mem := c.MemUsed
			v.CPU, v.MemUsed = f(c.CPU), &mem
			v.NetRx, v.NetTx, v.BlkRead, v.BlkWrite = f(c.NetRx), f(c.NetTx), f(c.BlkRead), f(c.BlkWrite)
		}
		out[i] = v
	}
	// Agents send them sorted; do not rely on it for a stable table.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Docker lists the containers of every Docker host, pushed each second to
// the Docker page.
func (s *State) Docker(now time.Time) []dockerHost {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []dockerHost{}
	for _, h := range s.hosts {
		if !h.dockerOn || h.static == nil {
			continue
		}
		d := dockerHost{ID: h.id, Name: h.name, Online: s.online(h, now), MemTotal: h.static.MemTotal,
			Threads: h.static.CPUThreads, Containers: []ctrView{}}
		if d.Online && h.last != nil {
			d.TS, d.DockerErr = h.last.TS, h.last.DockerErr
			d.Containers = viewContainers(h.last.Containers)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID // same name: keep a fixed order
	})
	return out
}
