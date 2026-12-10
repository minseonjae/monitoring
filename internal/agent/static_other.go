//go:build !darwin

package agent

import "github.com/shirou/gopsutil/v4/host"

// platformInfo reads /etc/os-release on Linux and the registry on Windows.
func platformInfo() (platform, version string) {
	platform, _, version, _ = host.PlatformInformation()
	return platform, version
}
