// Package proto defines the messages exchanged between agent and server.
//
// Rates (bytes/s) are computed on the agent so the server never needs the
// previous sample. Unknown values are nil (sent as null), never 0.
package proto

const (
	PathEnroll = "/api/agent/enroll"
	PathPush   = "/api/agent/push"

	// MaxBatch bounds how many samples one push may carry (agent buffer).
	MaxBatch = 300

	// MaxContainers is how many containers one sample may list; the server
	// keeps no more.
	MaxContainers = 500
)

// EnrollRequest is sent once, with the one-time token from the dashboard.
type EnrollRequest struct {
	Token    string `json:"token"`
	Hostname string `json:"hostname"`
}

type EnrollResponse struct {
	HostID string `json:"host_id"`
	Secret string `json:"secret"`
}

// Push carries buffered samples, plus Static when it changed or was requested.
type Push struct {
	Static  *Static  `json:"static,omitempty"`
	Samples []Sample `json:"samples"`
}

// PushResponse tells the agent how to behave until the next push.
type PushResponse struct {
	IntervalSec int  `json:"interval"`
	NeedStatic  bool `json:"need_static"`
	// Docker: collect containers. Off until Docker is added for this host in
	// the dashboard; the agent only reports whether a socket exists.
	Docker bool `json:"docker"`
	// NewSecret replaces the host secret (key rotation from the dashboard).
	// The agent saves it and signs with it from the next request on.
	NewSecret string `json:"new_secret,omitempty"`
	// Pins are the server certificates the agent should accept: the
	// current one, plus the next one while a certificate change is prepared.
	Pins []string `json:"pins,omitempty"`
	// Gzip: the server accepts push bodies sent with Content-Encoding: gzip.
	// The signature always covers the body bytes exactly as sent (compressed).
	// An agent compresses only after a response with Gzip set, so a new agent
	// still works with an older server.
	Gzip bool `json:"gzip,omitempty"`
}

// Static is information that rarely changes.
type Static struct {
	Hash         string    `json:"hash"`
	AgentVersion string    `json:"agent_version"`
	Hostname     string    `json:"hostname"`
	OS           string    `json:"os"`         // linux, darwin, windows
	OSVersion    string    `json:"os_version"` // "Ubuntu 24.04 (kernel 6.8.0)"
	Arch         string    `json:"arch"`
	CPUModel     string    `json:"cpu_model"`
	CPUCores     int       `json:"cpu_cores"`            // physical (0 = unknown)
	CPUThreads   int       `json:"cpu_threads"`          // logical
	CoreKinds    string    `json:"core_kinds,omitempty"` // per logical CPU: P (performance) or E (efficiency); empty if not hybrid
	LPCores      []int     `json:"lp_cores,omitempty"`   // the low-power ones (Intel LP-E) among the E; an older page still shows them as E
	CPUMaxMHz    float64   `json:"cpu_max_mhz,omitempty"`
	MemTotal     uint64    `json:"mem_total"`
	SwapTotal    uint64    `json:"swap_total"`
	BootTime     int64     `json:"boot_time"`
	NICs         []NICInfo `json:"nics"`
	Docker       bool      `json:"docker"`
}

type NICInfo struct {
	Name      string   `json:"name"`
	MAC       string   `json:"mac,omitempty"`
	Addrs     []string `json:"addrs"` // CIDR notation
	SpeedMbps int      `json:"speed_mbps,omitempty"`
	MTU       int      `json:"mtu"`
	Virtual   bool     `json:"virtual,omitempty"` // loopback, docker bridges, veth, tunnels
}

// Sample is one measurement.
type Sample struct {
	TS int64 `json:"ts"` // unix milliseconds

	CPU   float64   `json:"cpu"`            // % of all cores
	Cores []float64 `json:"cores"`          // % per logical core
	Load  []float64 `json:"load,omitempty"` // 1/5/15 min (absent on Windows)
	MHz   *float64  `json:"mhz,omitempty"`

	MemUsed   uint64 `json:"mem_used"` // total - available
	MemAvail  uint64 `json:"mem_avail"`
	MemCached uint64 `json:"mem_cached,omitempty"`
	SwapUsed  uint64 `json:"swap_used"`

	// TempCPU: °C, the CPU package reading where the chip has one (Linux:
	// coretemp Package id, k10temp Tdie or Tctl), else the average of the
	// CPU core sensors.
	TempCPU *float64 `json:"temp_cpu,omitempty"`
	Temps   []Sensor `json:"temps,omitempty"`
	Fans    []Fan    `json:"fans,omitempty"`
	PowerW  *float64 `json:"power_w,omitempty"`

	DiskRead  float64   `json:"disk_r"` // bytes/s, whole disks
	DiskWrite float64   `json:"disk_w"`
	NetRx     float64   `json:"net_rx"` // bytes/s, physical NICs only
	NetTx     float64   `json:"net_tx"`
	NICs      []NICRate `json:"nics,omitempty"`

	// Disks is included every ~30 s; nil means "unchanged since last time".
	Disks []DiskUsage `json:"disks,omitempty"`

	// Smart is included every ~10 min (S.M.A.R.T. via smartctl, if installed).
	Smart []Smart `json:"smart,omitempty"`

	GPUs       []GPU       `json:"gpus,omitempty"`
	Containers []Container `json:"containers,omitempty"`
	// DockerErr explains why containers are missing on a Docker host.
	DockerErr string `json:"docker_err,omitempty"`
}

type Sensor struct {
	Label string  `json:"label"`
	C     float64 `json:"c"`
}

type Fan struct {
	Label string `json:"label"`
	RPM   int    `json:"rpm"`
}

type NICRate struct {
	Name string  `json:"name"`
	Rx   float64 `json:"rx"`
	Tx   float64 `json:"tx"`
	Up   bool    `json:"up"`
}

type DiskUsage struct {
	Mount  string `json:"mount"`
	Device string `json:"device"`
	FS     string `json:"fs"`
	Total  uint64 `json:"total"`
	Used   uint64 `json:"used"`

	// NAS volumes only; agents leave both empty. Problem says what is wrong
	// with the volume itself (not how full it is) and raises an alert. Note
	// is a state worth showing that is no failure: maintenance that is
	// running, or a word this server does not know.
	Problem string `json:"problem,omitempty"`
	Note    string `json:"note,omitempty"`
}

type Smart struct {
	Device      string   `json:"device"`
	Model       string   `json:"model,omitempty"`
	Protocol    string   `json:"protocol,omitempty"` // ATA, NVMe, SCSI
	Healthy     *bool    `json:"healthy,omitempty"`  // overall self-assessment
	TempC       *float64 `json:"temp,omitempty"`
	PowerOnHrs  *int64   `json:"power_on_hours,omitempty"`
	PercentUsed *int64   `json:"percent_used,omitempty"` // NVMe wear
	Reallocated *int64   `json:"reallocated,omitempty"`  // ATA attr 5
	Pending     *int64   `json:"pending,omitempty"`      // ATA attr 197
	MediaErrors *int64   `json:"media_errors,omitempty"` // NVMe
	Standby     bool     `json:"standby,omitempty"`      // asleep: not woken to read

	// NAS drives only, as in DiskUsage: what the NAS says about the drive. A
	// drive with a Problem is not Healthy; one that is not Healthy without a
	// Problem failed S.M.A.R.T.
	Problem string `json:"problem,omitempty"`
	Note    string `json:"note,omitempty"`
}

type GPU struct {
	Name    string   `json:"name"`
	Util    *float64 `json:"util,omitempty"`
	MemUsed *uint64  `json:"mem_used,omitempty"`
	MemTot  *uint64  `json:"mem_total,omitempty"`
	TempC   *float64 `json:"temp,omitempty"`
	PowerW  *float64 `json:"power_w,omitempty"`
}

type Container struct {
	ID       string  `json:"id"` // short id
	Name     string  `json:"name"`
	Image    string  `json:"image"`
	State    string  `json:"state"` // running, exited, ...
	CPU      float64 `json:"cpu"`   // % of one core (like `docker stats`)
	MemUsed  uint64  `json:"mem_used"`
	MemLimit uint64  `json:"mem_limit,omitempty"`
	NetRx    float64 `json:"net_rx"` // bytes/s
	NetTx    float64 `json:"net_tx"`
	BlkRead  float64 `json:"blk_r"` // bytes/s
	BlkWrite float64 `json:"blk_w"`
	PIDs     int     `json:"pids,omitempty"`
	// Partial: the numeric fields above are unknown this time (stats read
	// failed, or no previous reading yet to compute a rate). They are sent as
	// 0 and must not be stored or charted as real zeros.
	Partial bool `json:"partial,omitempty"`
}
