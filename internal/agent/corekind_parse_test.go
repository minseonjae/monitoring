package agent

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

// cpuRecords builds the answer of GetLogicalProcessorInformationEx.
type cpuRecords []byte

func (r *cpuRecords) add(relation uint32, body []byte) {
	b := binary.LittleEndian.AppendUint32(nil, relation)
	b = binary.LittleEndian.AppendUint32(b, uint32(8+len(body)))
	*r = append(append(*r, b...), body...)
}

func affinity(b []byte, group int, mask uint64) []byte {
	b = binary.LittleEndian.AppendUint64(b, mask)
	b = binary.LittleEndian.AppendUint16(b, uint16(group))
	return append(b, make([]byte, 6)...)
}

func (r *cpuRecords) core(class byte, group int, mask uint64) {
	b := make([]byte, 24)
	b[1], b[22] = class, 1 // EfficiencyClass, GroupCount
	r.add(0, affinity(b, group, mask))
}

// cache adds a cache with one mask, or (masks > 1) one that repeats it for
// that many groups, starting at group. 0 is what older Windows writes for 1.
func (r *cpuRecords) cache(level byte, masks, group int, mask uint64) {
	b := make([]byte, 32)
	b[0], b[30] = level, byte(masks) // Level, GroupCount
	for g := range max(1, masks) {
		b = affinity(b, group+g, mask)
	}
	r.add(2, b)
}

func TestParseCoreKinds(t *testing.T) {
	// cores adds one core per letter of classes, each with threads CPUs.
	cores := func(r *cpuRecords, at int, threads int, classes string) {
		for _, c := range classes {
			r.core(byte(c-'0'), at/64, (1<<threads-1)<<(at%64))
			at += threads
		}
	}
	tests := []struct {
		name  string
		build func(r *cpuRecords)
		want  string
	}{
		{"8P+8E, two threads per P-core", func(r *cpuRecords) {
			cores(r, 0, 2, "11111111")
			cores(r, 16, 1, "00000000")
			r.cache(3, 1, 0, 0xffffff)
		}, strings.Repeat("P", 16) + strings.Repeat("E", 8)},
		{"4P+8E+2LP (Core Ultra 5 225H)", func(r *cpuRecords) {
			cores(r, 0, 1, "11000000001100")
			r.cache(3, 1, 0, 0xfff)
			r.cache(2, 1, 0, 0x3000)
		}, "PPEEEEEEEEPPLL"},
		{"the same if LP had a class of its own, and as older Windows writes it", func(r *cpuRecords) {
			cores(r, 0, 1, "22111111112200")
			r.cache(3, 0, 0, 0xfff)
		}, "PPEEEEEEEEPPLL"},
		{"4P+4LP", func(r *cpuRecords) {
			r.cache(3, 1, 0, 0xf)
			cores(r, 0, 1, "11110000")
		}, "PPPPLLLL"},
		{"no L3 listed at all", func(r *cpuRecords) { cores(r, 0, 1, "110000") }, "PPEEEE"},
		{"all cores alike", func(r *cpuRecords) {
			cores(r, 0, 2, "0000")
			r.cache(3, 1, 0, 0xff)
		}, ""},
		{"two groups, listed backwards", func(r *cpuRecords) {
			cores(r, 64, 1, "01")
			cores(r, 0, 1, strings.Repeat("1", 62)+"00")
			r.cache(3, 2, 0, 1<<63|0xffff)
		}, strings.Repeat("P", 62) + "LE" + "EP"},
		{"nothing", func(*cpuRecords) {}, ""},
	}
	for _, tt := range tests {
		var r cpuRecords
		r.add(1, make([]byte, 40)) // a NUMA node: not used
		tt.build(&r)
		r.add(99, nil) // and a kind of record yet to come
		if got := parseCoreKinds(r); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
		for n := range r { // cut short anywhere: no panic
			parseCoreKinds(r[:n])
		}
	}

	var r cpuRecords
	r.core(1, 0, 1)
	r.core(0, 0, 2)
	r = append(r, make([]byte, 8)...) // size 0 must not loop for ever
	if got := parseCoreKinds(r); got != "" {
		t.Errorf("damaged records: %q", got)
	}
}

func TestSetKinds(t *testing.T) {
	for _, tt := range []struct {
		in, kinds string
		lp        []int
	}{
		{"PPEE", "PPEE", nil},
		{"PELL", "PEEE", []int{2, 3}},
		{"PPLL", "PPEE", []int{2, 3}},
		{"PPP", "", nil}, // not one letter per CPU
		{"PPPP", "", nil},
		{"EEEE", "", nil},
		{"", "", nil},
	} {
		id := cpuIdentity{threads: 4}
		if id.setKinds(tt.in); id.kinds != tt.kinds || !slices.Equal(id.lpCores, tt.lp) {
			t.Errorf("%q: %q %v, want %q %v", tt.in, id.kinds, id.lpCores, tt.kinds, tt.lp)
		}
	}
}
