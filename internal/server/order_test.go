package server

import (
	"fmt"
	"testing"
	"time"

	"monitoring/internal/proto"
)

// Hosts with the same name must come back in the same order every time,
// or their cards swap places on each overview push.
func TestOverviewOrderStableForSameName(t *testing.T) {
	s := &State{hosts: map[string]*hostState{}}
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("h%d", i)
		s.hosts[id] = &hostState{id: id, name: "same"}
	}
	s.hosts["a"] = &hostState{id: "a", name: "alpha"}
	now := time.Now()
	ids := func() string {
		out := ""
		for _, h := range s.Overview(now) {
			out += h.ID + ","
		}
		return out
	}
	want := "a,h0,h1,h2,h3,h4,h5,h6,h7,"
	for i := 0; i < 50; i++ {
		if got := ids(); got != want {
			t.Fatalf("run %d: got %s, want %s", i, got, want)
		}
	}
}

// Containers on the Docker page keep a fixed order, and a partial reading
// is null rather than zero.
func TestDockerViewOrderAndPartial(t *testing.T) {
	now := time.Now()
	s := &State{hosts: map[string]*hostState{}}
	s.hosts["h"] = &hostState{id: "h", name: "h", dockerOn: true, lastSeen: now, static: &proto.Static{},
		last: &proto.Sample{TS: now.UnixMilli(), Containers: []proto.Container{
			{ID: "2", Name: "web", State: "running", CPU: 5},
			{ID: "1", Name: "db", State: "running", CPU: 3, Partial: true},
			{ID: "3", Name: "api", State: "exited"},
		}}}
	d := s.Docker(now)
	if len(d) != 1 || len(d[0].Containers) != 3 {
		t.Fatalf("docker view: %+v", d)
	}
	c := d[0].Containers
	if c[0].Name != "api" || c[1].Name != "db" || c[2].Name != "web" {
		t.Fatalf("order: %s %s %s", c[0].Name, c[1].Name, c[2].Name)
	}
	if c[1].CPU != nil || c[1].MemUsed != nil || !c[1].Partial || c[2].CPU == nil || *c[2].CPU != 5 {
		t.Fatalf("partial: %+v / %+v", c[1], c[2])
	}
}

// The clock warning appears only for a skew of 10 s or more.
func TestSkewSec(t *testing.T) {
	now := time.Now()
	s := &State{hosts: map[string]*hostState{}}
	for _, tc := range []struct {
		ms   int64
		want int
	}{{0, 0}, {9_999, 0}, {15_400, 15}, {-12_000, -12}} {
		h := &hostState{id: "h", name: "h", lastSeen: now, skewMs: tc.ms}
		if got := s.summaryLocked(h, now).SkewSec; got != tc.want {
			t.Errorf("skew %d ms: got %d, want %d", tc.ms, got, tc.want)
		}
	}
}
