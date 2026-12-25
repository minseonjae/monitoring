package agent

import (
	"encoding/binary"
	"maps"
	"math/bits"
	"slices"
)

// parseCoreKinds reads what Windows' GetLogicalProcessorInformationEx returns
// (64-bit layout) and gives one letter per logical CPU, in the order of the
// per-core usage: processor group by group, by number. "" if all cores are
// alike. It is not in the _windows file so that its test runs everywhere.
//
// Each core has an efficiency class, higher for faster cores. Intel's
// low-power efficiency cores (Core Ultra) have the same class as the other
// efficiency cores; what tells them apart is that they are outside the L3
// cache.
func parseCoreKinds(b []byte) string {
	const relationCore, relationCache = 0, 2
	le := binary.LittleEndian
	class, l3 := map[int]byte{}, map[int]bool{}
	// eachCPU walks a GROUP_AFFINITY: one bit per CPU of a group.
	eachCPU := func(affinity []byte, f func(cpu int)) {
		group := int(le.Uint16(affinity[8:]))
		for mask := le.Uint64(affinity); mask != 0; mask &= mask - 1 {
			f(group*64 + bits.TrailingZeros64(mask))
		}
	}
	for len(b) >= 8 {
		size := int(le.Uint32(b[4:]))
		if size < 8 || size > len(b) {
			return ""
		}
		rec := b[:size]
		b = b[size:]
		switch relation := le.Uint32(rec); {
		case relation == relationCore && size >= 48: // class at 9, CPUs at 32
			eachCPU(rec[32:], func(cpu int) { class[cpu] = rec[9] })
		case relation == relationCache && size >= 56 && rec[8] == 3: // level at 8
			// Number of masks at 38 (0 on older Windows, which has one), masks at 40.
			for m := range max(1, int(le.Uint16(rec[38:]))) {
				if at := 40 + 16*m; at+16 <= size {
					eachCPU(rec[at:], func(cpu int) { l3[cpu] = true })
				}
			}
		}
	}

	lo, hi := byte(255), byte(0)
	for _, c := range class {
		lo, hi = min(lo, c), max(hi, c)
	}
	if lo >= hi {
		return "" // one class, or no cores at all
	}
	fastHaveL3 := false
	for cpu, c := range class {
		fastHaveL3 = fastHaveL3 || c == hi && l3[cpu]
	}
	kinds := make([]byte, 0, len(class))
	for _, cpu := range slices.Sorted(maps.Keys(class)) {
		kind := byte('E')
		switch {
		case class[cpu] == hi:
			kind = 'P'
		case fastHaveL3 && !l3[cpu]:
			kind = 'L'
		}
		kinds = append(kinds, kind)
	}
	return string(kinds)
}
