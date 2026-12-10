package agent

import (
	"bufio"
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"monitoring/internal/proto"
)

// NVIDIA GPUs are read from one long-running `nvidia-smi --loop` process
// that prints a CSV line per GPU every gpuEvery: no process spawn per sample.

const gpuEvery = 5

type gpuReader struct {
	mu     sync.Mutex
	latest []proto.GPU
	at     time.Time
}

func newGPUReader() *gpuReader {
	bin, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return nil
	}
	g := &gpuReader{}
	go g.loop(bin)
	return g
}

func (g *gpuReader) loop(bin string) {
	for {
		ctx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, bin, "--query-gpu=count,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw",
			"--format=csv,noheader,nounits", "--loop="+strconv.Itoa(gpuEvery))
		out, err := cmd.StdoutPipe()
		if err == nil && cmd.Start() == nil {
			// Watchdog: a hung driver can stop nvidia-smi printing without
			// exiting; kill it so the loop starts a fresh one.
			alive := make(chan struct{}, 1)
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case <-alive:
					case <-time.After(3 * gpuEvery * time.Second):
						cancel()
						return
					}
				}
			}()
			var batch []proto.GPU
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				select {
				case alive <- struct{}{}:
				default:
				}
				f := strings.Split(sc.Text(), ",")
				if len(f) < 7 {
					continue
				}
				for i := range f {
					f[i] = strings.TrimSpace(f[i])
				}
				// Each round prints GPUs 0..count-1; publish when it is complete.
				count, _ := strconv.Atoi(f[0])
				gpu := proto.GPU{Name: f[1], Util: num(f[2]), TempC: num(f[5]), PowerW: num(f[6])}
				if v := num(f[3]); v != nil {
					gpu.MemUsed = ptr(uint64(*v) << 20) // MiB
				}
				if v := num(f[4]); v != nil {
					gpu.MemTot = ptr(uint64(*v) << 20)
				}
				batch = append(batch, gpu)
				if len(batch) >= count {
					g.set(batch)
					batch = nil
				}
			}
			_ = cmd.Wait()
		}
		cancel()
		g.set(nil)
		time.Sleep(time.Minute) // driver reloaded or missing: try again later
	}
}

func (g *gpuReader) set(b []proto.GPU) {
	g.mu.Lock()
	g.latest, g.at = b, time.Now()
	g.mu.Unlock()
}

func (g *gpuReader) get() []proto.GPU {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.at) > 3*gpuEvery*time.Second {
		return nil
	}
	return g.latest
}

// num parses an nvidia-smi field; "[N/A]" and similar become nil.
func num(s string) *float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return ptr(v)
}
