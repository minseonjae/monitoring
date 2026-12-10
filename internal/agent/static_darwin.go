//go:build darwin

package agent

import (
	"strings"

	"github.com/shirou/gopsutil/v4/host"
	"golang.org/x/sys/unix"
)

// platformInfo reads the macOS version with a sysctl (10.13.4 and later);
// gopsutil runs `sw_vers` for it.
func platformInfo() (platform, version string) {
	if v, err := unix.Sysctl("kern.osproductversion"); err == nil && v != "" {
		return "darwin", strings.ToLower(v)
	}
	platform, _, version, _ = host.PlatformInformation()
	return platform, version
}
