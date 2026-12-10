//go:build darwin

package agent

import "testing"

// The sysctl reader must see the same interfaces as netstat (gopsutil), with
// counters that only moved forward in between.
func TestNICCountersMatchNetstat(t *testing.T) {
	old, err := psutilNICCounters()
	if err != nil {
		t.Skip("netstat:", err)
	}
	cur, err := readNICCounters()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]nicCounter{}
	for _, c := range cur {
		got[c.name] = c
	}
	for _, o := range old {
		c, ok := got[o.name]
		if !ok {
			t.Errorf("%s: missing from sysctl", o.name)
			continue
		}
		if c.rx < o.rx || c.tx < o.tx || c.rx-o.rx > 1<<30 || c.tx-o.tx > 1<<30 {
			t.Errorf("%s: netstat rx/tx %d/%d, sysctl %d/%d", o.name, o.rx, o.tx, c.rx, c.tx)
		}
		if c.up != o.up {
			t.Errorf("%s: up %v, netstat says %v", o.name, c.up, o.up)
		}
	}
	if len(cur) != len(old) {
		t.Errorf("sysctl lists %d interfaces, netstat %d", len(cur), len(old))
	}
	if lo, ok := got["lo0"]; !ok || !lo.up || lo.rx == 0 {
		t.Errorf("lo0 = %+v", lo)
	}
}

func TestParseIfmibdataShort(t *testing.T) {
	for _, b := range [][]byte{nil, {'e', 'n', '0'}, make([]byte, ifmdSize-1), make([]byte, ifmdSize)} {
		if c, ok := parseIfmibdata(b); ok {
			t.Errorf("%d bytes: %+v", len(b), c)
		}
	}
}

// go test -run x -bench NICCounters -benchtime 50x ./internal/agent
func BenchmarkNICCountersSysctl(b *testing.B) {
	for b.Loop() {
		if _, err := readNICCounters(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNICCountersNetstat(b *testing.B) {
	for b.Loop() {
		if _, err := psutilNICCounters(); err != nil {
			b.Fatal(err)
		}
	}
}
