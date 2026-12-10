//go:build darwin

package agent

import (
	"strings"
	"testing"

	"github.com/shirou/gopsutil/v4/host"
)

// The sysctl must give what `sw_vers` (gopsutil) gives.
func TestPlatformInfoMatchesSwVers(t *testing.T) {
	_, _, want, err := host.PlatformInformation()
	if err != nil || want == "" {
		t.Skip("sw_vers:", err)
	}
	if _, got := platformInfo(); got != want {
		t.Errorf("platformInfo = %q, sw_vers %q", got, want)
	}
	v, arch := hostOS()
	if !strings.HasPrefix(v, "macOS "+want+" (kernel ") || arch == "" {
		t.Errorf("hostOS = %q, %q", v, arch)
	}
}
