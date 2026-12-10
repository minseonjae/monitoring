//go:build !windows

package agent

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	installedBinary = "/usr/local/bin/monitoring-agent"
	systemdUnitPath = "/etc/systemd/system/monitoring-agent.service"
	launchdLabel    = "lan.monitoring.agent"
	launchdPlist    = "/Library/LaunchDaemons/" + launchdLabel + ".plist"
	launchdLog      = "/var/log/monitoring-agent.log"
)

// The unit starts after time-sync.target so that, where a wait-for-sync
// service is enabled, the first signed request carries a correct clock. It
// does not pull the target in: systemd.special(7) leaves that to the NTP
// service. A startup crash loop stops after 20 starts in 10 minutes instead
// of running forever; occasional crashes still restart after 5 s.
const systemdUnit = `[Unit]
Description=Monitoring agent
After=network-online.target time-sync.target docker.service
Wants=network-online.target
StartLimitIntervalSec=10min
StartLimitBurst=20

[Service]
ExecStart=/usr/local/bin/monitoring-agent run --config "%s"
Restart=always
RestartSec=5
# Root is needed to read the Docker socket and container network counters.
# Everything else is locked down.
NoNewPrivileges=yes
ProtectSystem=strict
# The config folder stays writable: a key rotation or certificate change
# from the dashboard is saved there.
ReadWritePaths="%s"
ProtectHome=yes
PrivateTmp=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryMax=64M
CPUWeight=20
Nice=10

[Install]
WantedBy=multi-user.target
`

const launchdTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + launchdLabel + `</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/local/bin/monitoring-agent</string>
    <string>run</string>
    <string>--config</string>
    <string>%s</string>
    <string>--log</string>
    <string>` + launchdLog + `</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>30</integer>
  <key>ProcessType</key><string>Background</string>
  <key>LowPriorityIO</key><true/>
  <key>Nice</key><integer>10</integer>
  <key>StandardErrorPath</key><string>` + launchdLog + `</string>
</dict>
</plist>
`

// systemdUnitFor fills in the config path, quoted for systemd.
func systemdUnitFor(cfgPath string) string {
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace
	return fmt.Sprintf(systemdUnit, q(cfgPath), q(filepath.Dir(cfgPath)))
}

// launchdPlistFor fills in the config path, escaped for XML.
func launchdPlistFor(cfgPath string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(cfgPath))
	return fmt.Sprintf(launchdTemplate, b.String())
}

// InstallService copies this binary to /usr/local/bin and registers it as a
// boot-time service (systemd on Linux, launchd on macOS), then starts it.
func InstallService(cfgPath string) error {
	if !IsAdmin() {
		return errors.New("서비스 설치는 root 권한이 필요합니다 (sudo)")
	}
	if err := copySelf(installedBinary); err != nil {
		return fmt.Errorf("실행 파일 복사 실패: %w", err)
	}
	switch runtime.GOOS {
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return errors.New("systemd가 없습니다. `monitoring-agent run`을 직접 서비스로 등록하세요")
		}
		if err := os.WriteFile(systemdUnitPath, []byte(systemdUnitFor(cfgPath)), 0o644); err != nil {
			return err
		}
		if err := run("systemctl", "daemon-reload"); err != nil {
			return err
		}
		if err := run("systemctl", "enable", "monitoring-agent"); err != nil {
			return err
		}
		// A unit that hit its start limit refuses to start until reset.
		_ = exec.Command("systemctl", "reset-failed", "monitoring-agent").Run()
		// restart, not start: a reinstall must pick up the new binary and config.
		return run("systemctl", "restart", "monitoring-agent")
	case "darwin":
		if err := os.WriteFile(launchdPlist, []byte(launchdPlistFor(cfgPath)), 0o644); err != nil {
			return err
		}
		_ = run("launchctl", "bootout", "system/"+launchdLabel) // ignore "not loaded"
		// bootout returns before the job is gone; bootstrap fails until it is.
		var err error
		for i := 0; i < 20; i++ {
			if err = run("launchctl", "bootstrap", "system", launchdPlist); err == nil {
				return nil
			}
			time.Sleep(500 * time.Millisecond)
		}
		return err
	default:
		return fmt.Errorf("%s 서비스 자동 설치는 아직 지원하지 않습니다. `monitoring-agent run`을 직접 등록하세요", runtime.GOOS)
	}
}

// ServicePrecheck fails early, before the single-use token is spent, when
// the service cannot be installed on this machine.
func ServicePrecheck() error {
	switch runtime.GOOS {
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return errors.New("systemd가 없습니다. `monitoring-agent enroll` 후 `monitoring-agent run`을 직접 서비스로 등록하세요")
		}
	case "darwin":
	default:
		return fmt.Errorf("%s 서비스 자동 설치는 아직 지원하지 않습니다", runtime.GOOS)
	}
	return nil
}

// UninstallService stops and removes the service, binary and (optionally) config.
func UninstallService(cfgPath string, purge bool) error {
	if !IsAdmin() {
		return errors.New("root 권한이 필요합니다 (sudo)")
	}
	switch runtime.GOOS {
	case "linux":
		_ = run("systemctl", "disable", "--now", "monitoring-agent")
		_ = os.Remove(systemdUnitPath)
		_ = run("systemctl", "daemon-reload")
	case "darwin":
		_ = run("launchctl", "bootout", "system/"+launchdLabel)
		_ = os.Remove(launchdPlist)
		if purge {
			_ = os.Remove(launchdLog)
			_ = os.Remove(launchdLog + ".old")
		}
	}
	_ = os.Remove(installedBinary)
	if purge {
		_ = os.Remove(cfgPath)
		_ = os.Remove(cfgPath + ".tmp")
		_ = os.Remove(filepath.Dir(cfgPath)) // only if now empty
	}
	return nil
}

// IsWindowsService is always false outside Windows.
func IsWindowsService() bool { return false }

// RunService is only meaningful on Windows.
func RunService(func(context.Context) error) error {
	return errors.New("Windows 전용")
}
