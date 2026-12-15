package server

import (
	"testing"
	"time"
)

// Agents sample every second while someone watches and every 10 s
// otherwise; a host silent for 15 s is shown offline.
func TestIntervalsAndOffline(t *testing.T) {
	s := &State{hosts: map[string]*hostState{}}
	if got := s.Interval(); got != 10 {
		t.Fatalf("idle interval %d, want 10", got)
	}
	s.viewers.Add(1)
	if got := s.Interval(); got != 1 {
		t.Fatalf("live interval %d, want 1", got)
	}
	now := time.Now()
	for _, c := range []struct {
		silent time.Duration
		online bool
	}{{0, true}, {10 * time.Second, true}, {14 * time.Second, true}, {15 * time.Second, false}, {time.Minute, false}} {
		h := &hostState{id: "h", lastSeen: now.Add(-c.silent)}
		if got := s.online(h, now); got != c.online {
			t.Errorf("silent %s: online %v, want %v", c.silent, got, c.online)
		}
	}
	if s.online(&hostState{id: "never"}, now) {
		t.Error("never-seen host online")
	}
	if tiers[0].secs != int64(idleInterval) {
		t.Errorf("finest tier %d s, idle interval %d s: one sample per row expected", tiers[0].secs, idleInterval)
	}
}
