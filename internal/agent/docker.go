//go:build !windows

package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"monitoring/internal/proto"
)

// On a Linux Docker host, metrics are read straight from cgroup v2 files and
// /proc, the same sources `docker stats` uses internally, but without asking
// dockerd to compute them. The Docker API is then only used to list
// containers (every 10 s) and to find a container's PID when it (re)starts.
//
// Where the cgroups are not visible (Docker Desktop, colima or OrbStack on
// macOS run containers inside a VM), each running container costs one
// one-shot stats call to the Docker API per sample instead.
//
// The measuring runs in a background worker, so a slow or paused Docker can
// delay a sample by at most dockerWait.

const (
	dockerListEvery   = 10 * time.Second
	dockerHTTPTimeout = 3 * time.Second
	dockerProbeEvery  = 60 * time.Second // look again for a socket that was missing
	dockerStepBudget  = 2500 * time.Millisecond
	dockerParallel    = 8
	dockerMaxBody     = 8 << 20
	dockerStale       = 30 * time.Second // older results are not shown
	dockerMaxGap      = 2 * time.Minute  // older counters give no current rate
)

// dockerWait is the longest a sample waits for a measuring round (a var so
// tests can shorten it).
var dockerWait = 500 * time.Millisecond

type dockerCollector struct {
	hostMem uint64

	mu       sync.Mutex
	client   *http.Client // set once by probe, never cleared
	probedAt time.Time
	kick     chan chan struct{} // to the worker; nil until it runs
	busy     bool               // a round is running
	snap     dockerSnap         // result of the last finished round
	served   int                // snap.gen already handed out

	// Owned by the worker goroutine.
	listedAt  time.Time
	ctrs      map[string]*ctrState // by full id
	err       string
	capLogged bool // "too many containers" was logged
}

type dockerSnap struct {
	gen  int
	at   time.Time
	ctrs []proto.Container
	err  string
}

type ctrState struct {
	id, name, image, state string
	hostNet                bool
	pid                    int
	cgDir                  string
	apiOnly                bool // no cgroup visible: use the stats API

	primed                 bool
	readAt                 time.Time // when the counters below were read
	cpuUsec                uint64
	blkR, blkW, netR, netT uint64
}

func newDockerCollector(hostMem uint64) *dockerCollector {
	d := &dockerCollector{ctrs: map[string]*ctrState{}, hostMem: hostMem}
	d.probe()
	return d
}

// probe looks for a Docker socket. Docker may start after the agent (or, on
// macOS, only once a user logs in), so a miss is retried every minute.
func (d *dockerCollector) probe() {
	d.probedAt = time.Now()
	sock := findDockerSocket()
	if sock == "" {
		return
	}
	d.client = &http.Client{
		Timeout: dockerHTTPTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", sock)
			},
			MaxIdleConns:        dockerParallel,
			MaxIdleConnsPerHost: dockerParallel,
		},
	}
}

func (d *dockerCollector) available() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == nil && time.Since(d.probedAt) >= dockerProbeEvery {
		d.probe()
	}
	return d.client != nil
}

func (d *dockerCollector) get(path string, v any) error {
	return d.getCtx(context.Background(), path, v)
}

func (d *dockerCollector) getCtx(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "permission denied") {
			return errors.New("Docker 소켓 권한 없음: 에이전트를 root로 실행하거나 docker 그룹에 추가하세요")
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Docker API %s: %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, dockerMaxBody)).Decode(v)
}

type apiContainer struct {
	ID         string   `json:"Id"`
	Names      []string `json:"Names"`
	Image      string   `json:"Image"`
	State      string   `json:"State"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
}

func (d *dockerCollector) refreshList() {
	var list []apiContainer
	if err := d.get("/containers/json?all=1", &list); err != nil {
		d.err = err.Error()
		return
	}
	d.err = ""
	seen := make(map[string]bool, len(list))
	for _, c := range list {
		if len(c.ID) < 12 {
			continue
		}
		seen[c.ID] = true
		s, ok := d.ctrs[c.ID]
		if !ok {
			s = &ctrState{id: c.ID}
			d.ctrs[c.ID] = s
		}
		if len(c.Names) > 0 {
			s.name = strings.TrimPrefix(c.Names[0], "/")
		}
		s.image = c.Image
		s.hostNet = c.HostConfig.NetworkMode == "host"
		if s.state != c.State {
			// Restarted or stopped: PID and counters are no longer valid.
			s.state, s.pid, s.primed, s.cgDir, s.apiOnly = c.State, 0, false, "", false
		}
	}
	for id := range d.ctrs {
		if !seen[id] {
			delete(d.ctrs, id)
		}
	}
}

// sample starts a measuring round in the worker and waits up to dockerWait
// for it: a healthy Docker answers well within that, and a slow one must not
// hold back the host metrics. A round that ends later is handed out by the
// next sample; until then running containers are sent as Partial rather
// than with the same numbers twice. Rates use each container's own read
// times, so the caller's interval is not needed.
func (d *dockerCollector) sample(float64) ([]proto.Container, string) {
	if !d.available() {
		return nil, ""
	}
	d.mu.Lock()
	if d.kick == nil {
		// The client is set by now and never changes, so the worker may
		// use it without the lock.
		d.kick = make(chan chan struct{}, 1)
		go d.worker()
	}
	var done chan struct{}
	if !d.busy {
		d.busy, done = true, make(chan struct{})
		d.kick <- done // never blocks: the worker took the previous kick
	}
	d.mu.Unlock()
	if done != nil {
		t := time.NewTimer(dockerWait)
		select {
		case <-done:
		case <-t.C:
		}
		t.Stop()
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	snap := d.snap
	switch {
	case snap.gen == 0 || time.Since(snap.at) > dockerStale:
		return nil, "" // nothing measured recently (first round still running)
	case snap.err != "":
		return nil, snap.err
	case snap.gen == d.served:
		return unmeasured(snap.ctrs), ""
	}
	d.served = snap.gen
	return snap.ctrs, ""
}

// worker runs one round per kick. When collection is turned off in the
// dashboard, kicks stop and it just waits.
func (d *dockerCollector) worker() {
	for done := range d.kick {
		ctrs, err := d.collect()
		d.mu.Lock()
		d.snap = dockerSnap{gen: d.snap.gen + 1, at: time.Now(), ctrs: ctrs, err: err}
		d.busy = false
		d.mu.Unlock()
		close(done)
	}
}

func (d *dockerCollector) collect() ([]proto.Container, string) {
	if time.Since(d.listedAt) >= dockerListEvery {
		d.refreshList()
		d.listedAt = time.Now()
	}
	if d.err != "" {
		return nil, d.err
	}

	// Measure in parallel under one deadline: on macOS each container is
	// an API call.
	ctx, cancel := context.WithTimeout(context.Background(), dockerStepBudget)
	defer cancel()
	states := pickContainers(d.ctrs)
	if n := len(d.ctrs); n > len(states) && !d.capLogged {
		log.Printf("컨테이너가 %d개라 실행 중인 것부터 %d개만 보냅니다", n, len(states))
	}
	d.capLogged = len(d.ctrs) > len(states)
	out := make([]proto.Container, len(states))
	for i, st := range states {
		out[i] = proto.Container{ID: st.id[:12], Name: st.name, Image: st.image, State: st.state}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, dockerParallel)
	for i, st := range states {
		if st.state != "running" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(st *ctrState, c *proto.Container) {
			defer func() { <-sem; wg.Done() }()
			d.measure(ctx, st, c)
		}(st, &out[i])
	}
	wg.Wait()
	return out, ""
}

// pickContainers lists the containers to send, by name. The server keeps
// at most proto.MaxContainers per sample (and refuses far bigger lists), so
// on a host with more, e.g. piles of exited CI containers, the running ones
// are kept first.
func pickContainers(ctrs map[string]*ctrState) []*ctrState {
	list := make([]*ctrState, 0, len(ctrs))
	for _, st := range ctrs {
		list = append(list, st)
	}
	byName := func(a, b *ctrState) int { return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.id, b.id)) }
	if len(list) > proto.MaxContainers {
		slices.SortFunc(list, func(a, b *ctrState) int {
			if ra, rb := a.state == "running", b.state == "running"; ra != rb {
				if ra {
					return -1
				}
				return 1
			}
			return byName(a, b)
		})
		list = list[:proto.MaxContainers]
	}
	slices.SortFunc(list, byName)
	return list
}

// partial keeps who a container is and drops its numbers: they are unknown
// this time and must not be stored as real zeros.
func partial(c proto.Container) proto.Container {
	return proto.Container{ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, Partial: true}
}

// unmeasured is a list already handed out, with the numbers of running
// containers marked unknown.
func unmeasured(list []proto.Container) []proto.Container {
	out := make([]proto.Container, len(list))
	for i, c := range list {
		if c.State == "running" {
			c = partial(c)
		}
		out[i] = c
	}
	return out
}

func (d *dockerCollector) measure(ctx context.Context, s *ctrState, c *proto.Container) {
	if s.cgDir == "" && !s.apiOnly {
		s.cgDir = findCgroup(s.id)
		s.apiOnly = s.cgDir == ""
	}
	now := time.Now()
	var cpuUsec, blkR, blkW, netR, netT uint64
	var ok bool
	if s.apiOnly {
		cpuUsec, blkR, blkW, netR, netT, ok = d.apiStats(ctx, s.id, c)
	} else {
		cpuUsec, blkR, blkW, netR, netT, ok = d.cgroupStats(ctx, s, c)
	}
	if !ok {
		// Keep the last good counters: the next rate spans this gap.
		*c = partial(*c)
		return
	}

	secs := now.Sub(s.readAt).Seconds()
	// A counter that went back means the container restarted between two
	// list refreshes; a long gap (collection was off) is no current rate.
	if s.primed && secs > 0 && secs <= dockerMaxGap.Seconds() && cpuUsec >= s.cpuUsec {
		c.CPU = round(float64(cpuUsec-s.cpuUsec)/(secs*1e6)*100, 1)
		c.BlkRead, c.BlkWrite = rate(s.blkR, blkR, secs), rate(s.blkW, blkW, secs)
		c.NetRx, c.NetTx = rate(s.netR, netR, secs), rate(s.netT, netT, secs)
	} else {
		*c = partial(*c) // first reading: no rate yet
	}
	s.cpuUsec, s.blkR, s.blkW, s.netR, s.netT, s.primed, s.readAt = cpuUsec, blkR, blkW, netR, netT, true, now
}

// cgroupStats reads counters from the container's cgroup and network
// namespace. ok is false when the CPU or network counters could not be read
// (container just stopped, PID not known yet): a missing counter read as 0
// would turn into a huge rate on the next sample.
func (d *dockerCollector) cgroupStats(ctx context.Context, s *ctrState, c *proto.Container) (cpuUsec, blkR, blkW, netR, netT uint64, ok bool) {
	if s.pid == 0 && !s.hostNet {
		var info struct {
			State struct{ Pid int } `json:"State"`
		}
		if d.getCtx(ctx, "/containers/"+s.id+"/json", &info) == nil {
			s.pid = info.State.Pid
		}
	}
	if cpuUsec, ok = cgroupKey(filepath.Join(s.cgDir, "cpu.stat"), "usage_usec"); !ok {
		return 0, 0, 0, 0, 0, false
	}
	if !s.hostNet {
		if s.pid <= 0 {
			return 0, 0, 0, 0, 0, false
		}
		if netR, netT, ok = procNetDev(s.pid); !ok {
			s.pid = 0 // restarted with a new PID: look it up again
			return 0, 0, 0, 0, 0, false
		}
	}
	blkR, blkW = ioStat(filepath.Join(s.cgDir, "io.stat"))
	// Like `docker stats`: page cache that can be dropped is not "used".
	if cur, ok := readInt(filepath.Join(s.cgDir, "memory.current")); ok {
		used := uint64(cur)
		if inactive, _ := cgroupKey(filepath.Join(s.cgDir, "memory.stat"), "inactive_file"); inactive < used {
			used -= inactive
		}
		c.MemUsed = used
	}
	if max, ok := readTrim(filepath.Join(s.cgDir, "memory.max")); ok {
		if v, err := strconv.ParseUint(max, 10, 64); err == nil {
			c.MemLimit = v
		} else {
			c.MemLimit = d.hostMem // "max" = unlimited
		}
	}
	if v, ok := readInt(filepath.Join(s.cgDir, "pids.current")); ok {
		c.PIDs = int(v)
	}
	return cpuUsec, blkR, blkW, netR, netT, true
}

type apiStatsResp struct {
	CPU struct {
		Usage struct {
			Total uint64 `json:"total_usage"` // ns
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	Mem struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		Rx uint64 `json:"rx_bytes"`
		Tx uint64 `json:"tx_bytes"`
	} `json:"networks"`
	Blkio struct {
		Bytes []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	PIDs struct {
		Current int `json:"current"`
	} `json:"pids_stats"`
}

// apiStats asks dockerd for one snapshot (one-shot: no 1 s wait for a
// second reading; rates are computed here from consecutive snapshots).
func (d *dockerCollector) apiStats(ctx context.Context, id string, c *proto.Container) (cpuUsec, blkR, blkW, netR, netT uint64, ok bool) {
	var st apiStatsResp
	if d.getCtx(ctx, "/containers/"+id+"/stats?stream=false&one-shot=true", &st) != nil {
		return 0, 0, 0, 0, 0, false
	}
	cpuUsec = st.CPU.Usage.Total / 1000
	used := st.Mem.Usage
	inactive := st.Mem.Stats["inactive_file"] // cgroup v2
	if inactive == 0 {
		inactive = st.Mem.Stats["total_inactive_file"] // cgroup v1
	}
	if inactive < used {
		used -= inactive
	}
	c.MemUsed, c.MemLimit, c.PIDs = used, st.Mem.Limit, st.PIDs.Current
	for _, n := range st.Networks {
		netR += n.Rx
		netT += n.Tx
	}
	for _, b := range st.Blkio.Bytes {
		switch strings.ToLower(b.Op) {
		case "read":
			blkR += b.Value
		case "write":
			blkW += b.Value
		}
	}
	return cpuUsec, blkR, blkW, netR, netT, true
}

// findDockerSocket returns the first Docker API socket that exists: the
// system one, $DOCKER_HOST, then per-user sockets of macOS Docker runtimes
// (the agent runs as root from launchd, so the user's home is not known).
func findDockerSocket() string {
	cands := []string{"/var/run/docker.sock"}
	if h, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok {
		cands = append(cands, h)
	}
	if runtime.GOOS == "darwin" {
		for _, pat := range []string{
			"/Users/*/.docker/run/docker.sock",   // Docker Desktop
			"/Users/*/.orbstack/run/docker.sock", // OrbStack
			"/Users/*/.colima/*/docker.sock",     // colima
		} {
			m, _ := filepath.Glob(pat)
			cands = append(cands, m...)
		}
	}
	for _, p := range cands {
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 && trustedSocket(fi) {
			return p
		}
	}
	return ""
}

// trustedSocket: the agent runs as root, so only talk to a socket made by
// root or by the user logged in at the console (macOS Docker runtimes keep
// theirs in that user's home). Another local account could otherwise plant
// a fake Docker API for the agent to read.
func trustedSocket(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	if st.Uid == 0 {
		return true
	}
	if runtime.GOOS != "darwin" {
		return false
	}
	con, err := os.Stat("/dev/console")
	if err != nil {
		return false
	}
	cst, ok := con.Sys().(*syscall.Stat_t)
	return ok && cst.Uid != 0 && cst.Uid == st.Uid
}
