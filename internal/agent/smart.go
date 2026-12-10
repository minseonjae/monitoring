package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"monitoring/internal/proto"
)

// S.M.A.R.T. comes from smartctl (smartmontools), if installed. It is read
// every smartEvery in the background so a slow disk never delays a sample,
// and with "-n standby" so sleeping HDDs are not spun up just to be checked.

const smartEvery = 10 * time.Minute

type smartReader struct {
	bin string

	mu     sync.Mutex
	latest []proto.Smart
	gen    int // bumped on every completed run
}

func newSmartReader() *smartReader {
	bin, err := exec.LookPath("smartctl")
	if err != nil {
		// Services start with a minimal PATH that misses Homebrew and /usr/sbin.
		for _, p := range []string{"/usr/sbin/smartctl", "/usr/local/sbin/smartctl", "/usr/local/bin/smartctl", "/opt/homebrew/sbin/smartctl", "/opt/homebrew/bin/smartctl"} {
			if _, e := os.Stat(p); e == nil {
				bin = p
				break
			}
		}
	}
	if bin == "" {
		return nil
	}
	r := &smartReader{bin: bin}
	go r.loop()
	return r
}

func (r *smartReader) loop() {
	for {
		res := r.readAll()
		r.mu.Lock()
		r.latest = res
		r.gen++
		r.mu.Unlock()
		time.Sleep(smartEvery)
	}
}

// since returns the latest reading if it is newer than generation seen.
func (r *smartReader) since(seen int) ([]proto.Smart, int) {
	if r == nil {
		return nil, seen
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen == seen {
		return nil, seen
	}
	return r.latest, r.gen
}

func (r *smartReader) run(args ...string) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, args...)
	// smartctl's exit status is a bit mask that is non-zero for many
	// harmless reasons (e.g. an unreadable error log); the JSON says more.
	out, _ := cmd.Output()
	return out
}

func (r *smartReader) readAll() []proto.Smart {
	var scan struct {
		Devices []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"devices"`
	}
	if json.Unmarshal(r.run("--scan-open", "--json"), &scan) != nil {
		return nil
	}
	out := []proto.Smart{}
	seen := map[string]bool{}
	for i, d := range scan.Devices {
		s, ok := r.readOne(d.Name, d.Type, i)
		if !ok || seen[s.Device+s.Model] {
			continue
		}
		seen[s.Device+s.Model] = true
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Device < out[j].Device })
	return out
}

type smartJSON struct {
	Smartctl struct {
		ExitStatus int `json:"exit_status"`
	} `json:"smartctl"`
	Device struct {
		Name     string `json:"name"`
		Protocol string `json:"protocol"`
	} `json:"device"`
	PowerMode   string `json:"power_mode"`
	ModelName   string `json:"model_name"`
	ScsiModel   string `json:"scsi_model_name"`
	SmartStatus *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	Temperature *struct {
		Current float64 `json:"current"`
	} `json:"temperature"`
	PowerOnTime *struct {
		Hours int64 `json:"hours"`
	} `json:"power_on_time"`
	NVMe *struct {
		PercentageUsed int64 `json:"percentage_used"`
		MediaErrors    int64 `json:"media_errors"`
	} `json:"nvme_smart_health_information_log"`
	ATA *struct {
		Table []struct {
			ID  int `json:"id"`
			Raw struct {
				Value int64 `json:"value"`
			} `json:"raw"`
		} `json:"table"`
	} `json:"ata_smart_attributes"`
}

func (r *smartReader) readOne(name, typ string, idx int) (proto.Smart, bool) {
	args := []string{"-a", "--json", "-n", "standby,0"}
	if typ != "" {
		args = append(args, "-d", typ)
	}
	var j smartJSON
	if json.Unmarshal(r.run(append(args, name)...), &j) != nil {
		return proto.Smart{}, false
	}
	// With "-n standby,0" a sleeping disk exits 0 with no SMART data (bit 1
	// would otherwise mean "could not open" and drop the disk).
	if j.Smartctl.ExitStatus&3 != 0 { // bad arguments or device could not be opened
		return proto.Smart{}, false
	}
	dev := j.Device.Name
	if dev == "" || strings.HasPrefix(dev, "IOService:") || len(dev) > 64 {
		// macOS reports an IOKit path; a short stable label reads better.
		dev = fmt.Sprintf("%s%d", strings.ToLower(cmp.Or(j.Device.Protocol, "disk")), idx)
	}
	s := proto.Smart{Device: dev, Model: j.ModelName, Protocol: j.Device.Protocol}
	if s.Model == "" {
		s.Model = j.ScsiModel
	}
	if j.SmartStatus == nil && j.Temperature == nil && j.PowerOnTime == nil {
		s.Standby = true // -n standby skipped the read
		return s, true
	}
	if j.SmartStatus != nil {
		s.Healthy = ptr(j.SmartStatus.Passed)
	}
	if j.Temperature != nil && j.Temperature.Current > 0 {
		s.TempC = ptr(j.Temperature.Current)
	}
	if j.PowerOnTime != nil {
		s.PowerOnHrs = ptr(j.PowerOnTime.Hours)
	}
	if j.NVMe != nil {
		s.PercentUsed, s.MediaErrors = ptr(j.NVMe.PercentageUsed), ptr(j.NVMe.MediaErrors)
	}
	if j.ATA != nil {
		for _, a := range j.ATA.Table {
			switch a.ID {
			case 5:
				s.Reallocated = ptr(a.Raw.Value)
			case 197:
				s.Pending = ptr(a.Raw.Value)
			}
		}
	}
	return s, true
}
