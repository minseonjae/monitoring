//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName    = "monitoring-agent"
	serviceDisplay = "Monitoring Agent"
)

func installedBinaryPath() string {
	base := os.Getenv("ProgramFiles")
	if base == "" {
		base = `C:\Program Files`
	}
	return filepath.Join(base, "monitoring-agent", "monitoring-agent.exe")
}

// InstallService copies this binary to Program Files and registers it as an
// automatic Windows service running as LocalSystem, then starts it.
// ServicePrecheck: the Windows SCM is always there.
func ServicePrecheck() error { return nil }

func InstallService(cfgPath string) error {
	if !IsAdmin() {
		return errors.New("서비스 설치는 관리자 권한이 필요합니다 (PowerShell을 '관리자 권한으로 실행')")
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("서비스 관리자 연결 실패: %w", err)
	}
	defer m.Disconnect()

	// Reinstall: stop and remove the old service first so its exe is free.
	if old, err := m.OpenService(serviceName); err == nil {
		stopAndWait(old)
		_ = old.Delete()
		old.Close()
		waitDeleted(m)
	}

	bin := installedBinaryPath()
	if err := copySelf(bin); err != nil {
		return fmt.Errorf("실행 파일 복사 실패: %w", err)
	}
	s, err := m.CreateService(serviceName, bin, mgr.Config{
		DisplayName:      serviceDisplay,
		Description:      "서버 사용량을 모니터링 대시보드로 보냅니다.",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true, // let the network come up first
	}, "run", "--config", cfgPath)
	if err != nil {
		return fmt.Errorf("서비스 등록 실패: %w", err)
	}
	defer s.Close()
	// Restart on crash: 5 s, 5 s, then 30 s; the failure count resets daily.
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}, 86400)
	if err := s.Start(); err != nil {
		return fmt.Errorf("서비스 시작 실패: %w", err)
	}
	return nil
}

// UninstallService stops and removes the service, binary and (optionally) config.
func UninstallService(cfgPath string, purge bool) error {
	if !IsAdmin() {
		return errors.New("관리자 권한이 필요합니다 (PowerShell을 '관리자 권한으로 실행')")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(serviceName); err == nil {
		stopAndWait(s)
		_ = s.Delete()
		s.Close()
		waitDeleted(m)
	}
	bin := installedBinaryPath()
	_ = os.Remove(bin)
	_ = os.Remove(filepath.Dir(bin))
	if purge {
		// Only our own files: --config may point into a shared folder.
		dir := filepath.Dir(cfgPath)
		for _, f := range []string{cfgPath, cfgPath + ".tmp", filepath.Join(dir, "agent.log"), filepath.Join(dir, "agent.log.old")} {
			_ = os.Remove(f)
		}
		_ = os.Remove(dir) // only if now empty
	}
	return nil
}

func stopAndWait(s *mgr.Service) {
	st, err := s.Control(svc.Stop)
	for i := 0; err == nil && st.State != svc.Stopped && i < 50; i++ {
		time.Sleep(200 * time.Millisecond)
		st, err = s.Query()
	}
}

// waitDeleted waits until the SCM has really removed the service (it
// lingers while handles are open), so CreateService does not fail.
func waitDeleted(m *mgr.Mgr) {
	for i := 0; i < 50; i++ {
		s, err := m.OpenService(serviceName)
		if err != nil {
			return
		}
		s.Close()
		time.Sleep(200 * time.Millisecond)
	}
}

// IsWindowsService reports whether the SCM started this process.
func IsWindowsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

// RunService runs fn under the service control manager; Stop and Shutdown
// cancel its context.
func RunService(fn func(context.Context) error) error {
	return svc.Run(serviceName, &handler{fn: fn})
}

type handler struct {
	fn func(context.Context) error
}

func (h *handler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.fn(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			if err != nil {
				return true, uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR) // triggers recovery restart
			}
			return false, 0
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
				}
				return false, 0
			}
		}
	}
}
