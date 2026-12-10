//go:build linux

package agent

import (
	"reflect"
	"testing"
)

func TestCPUChannels(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   []bool
	}{
		// Intel: the package reading, not the mean with every core.
		{[]string{"Package id 0", "Core 0", "Core 1"}, []bool{true, false, false}},
		// Two sockets: both packages.
		{[]string{"Package id 1", "Core 0", "Package id 0"}, []bool{true, false, true}},
		// AMD with a Tctl offset: Tdie only.
		{[]string{"Tctl", "Tdie", "Tccd1"}, []bool{false, true, false}},
		{[]string{"Tctl", "Tccd1", "Tccd2"}, []bool{true, false, false}},
		// Old Core 2 (cores only), Raspberry Pi (no label): everything.
		{[]string{"Core 0", "Core 1"}, []bool{true, true}},
		{[]string{""}, []bool{true}},
	} {
		if got := cpuChannels(tc.labels); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: got %v, want %v", tc.labels, got, tc.want)
		}
	}
	if isCPUChip("acpitz") {
		t.Error("acpitz must not count as a CPU chip")
	}
}
