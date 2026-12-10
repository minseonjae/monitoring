//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"monitoring/internal/proto"
)

// fakeDocker serves one running and one exited container; every stats call
// adds 50 ms of CPU time and waits delay.
func fakeDocker(t *testing.T, delay *atomic.Int64, listFails *atomic.Bool) *dockerCollector {
	var cpuNs atomic.Uint64
	mux := http.NewServeMux()
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if listFails.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"Id": strings.Repeat("a", 64), "Names": []string{"/web"}, "Image": "nginx", "State": "running"},
			{"Id": strings.Repeat("b", 64), "Names": []string{"/old"}, "Image": "busybox", "State": "exited"},
		})
	})
	mux.HandleFunc("/containers/", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Duration(delay.Load())):
		case <-r.Context().Done():
			return
		}
		ns := cpuNs.Add(50e6)
		json.NewEncoder(w).Encode(map[string]any{
			"cpu_stats":    map[string]any{"cpu_usage": map[string]any{"total_usage": ns}},
			"memory_stats": map[string]any{"usage": 100 << 20, "limit": 1 << 30},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	return &dockerCollector{
		ctrs:     map[string]*ctrState{},
		probedAt: time.Now(),
		client: &http.Client{Timeout: dockerHTTPTimeout, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dl net.Dialer
				return dl.DialContext(ctx, "tcp", addr)
			},
		}},
	}
}

func TestDockerSampleAsync(t *testing.T) {
	old := dockerWait
	dockerWait = 100 * time.Millisecond
	t.Cleanup(func() { dockerWait = old })
	var delay atomic.Int64
	var listFails atomic.Bool
	d := fakeDocker(t, &delay, &listFails)

	byName := func(list []proto.Container) map[string]proto.Container {
		m := map[string]proto.Container{}
		for _, c := range list {
			m[c.Name] = c
		}
		return m
	}

	// First reading of a running container has no rate yet.
	list, errText := d.sample(0)
	m := byName(list)
	if errText != "" || len(list) != 2 || !m["web"].Partial || m["old"].Partial || m["web"].MemUsed != 0 {
		t.Fatalf("first sample: %q %+v", errText, list)
	}
	time.Sleep(20 * time.Millisecond)
	m = byName(mustSample(t, d))
	if w := m["web"]; w.Partial || w.CPU <= 0 || w.MemUsed != 100<<20 {
		t.Fatalf("second sample: %+v", w)
	}

	// Slow Docker: the sample returns after dockerWait, with the numbers
	// marked unknown instead of repeated.
	delay.Store(int64(300 * time.Millisecond))
	start := time.Now()
	m = byName(mustSample(t, d))
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Errorf("slow Docker held the sample for %v", took)
	}
	if w := m["web"]; !w.Partial || w.CPU != 0 || m["old"].Partial {
		t.Errorf("while measuring: %+v", m)
	}
	// The slow round is handed out by a later sample, with real numbers.
	time.Sleep(300 * time.Millisecond)
	m = byName(mustSample(t, d))
	if w := m["web"]; w.Partial || w.CPU <= 0 {
		t.Errorf("after slow round: %+v", w)
	}

	// A failing list is reported as an error.
	var fails atomic.Bool
	fails.Store(true)
	if list, errText := fakeDocker(t, &delay, &fails).sample(0); errText == "" || list != nil {
		t.Errorf("list failure: %q %+v", errText, list)
	}
}

func mustSample(t *testing.T, d *dockerCollector) []proto.Container {
	t.Helper()
	list, errText := d.sample(0)
	if errText != "" {
		t.Fatal(errText)
	}
	return list
}

// A host with more containers than the server keeps sends the running ones
// first, still in name order, so no sample is refused as too large.
func TestPickContainersCap(t *testing.T) {
	ctrs := map[string]*ctrState{}
	add := func(name, state string) {
		id := fmt.Sprintf("%064s", name)
		ctrs[id] = &ctrState{id: id, name: name, state: state}
	}
	for i := range proto.MaxContainers + 100 {
		add(fmt.Sprintf("a-exited-%04d", i), "exited")
	}
	add("z-running", "running")
	add("m-running", "running")
	list := pickContainers(ctrs)
	if len(list) != proto.MaxContainers {
		t.Fatalf("%d containers, want %d", len(list), proto.MaxContainers)
	}
	names := map[string]bool{}
	for i, st := range list {
		names[st.name] = true
		if i > 0 && list[i-1].name > st.name {
			t.Fatalf("not in name order at %d: %s, %s", i, list[i-1].name, st.name)
		}
	}
	if !names["z-running"] || !names["m-running"] {
		t.Fatal("running containers dropped for exited ones")
	}
	small := map[string]*ctrState{"b": {id: "b", name: "b"}, "a": {id: "a", name: "a", state: "exited"}}
	if got := pickContainers(small); len(got) != 2 || got[0].name != "a" {
		t.Fatalf("small host: %+v", got)
	}
}
