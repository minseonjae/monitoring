package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Config is written by `enroll` and read by `run`. It holds the host secret,
// so it is created with mode 0600.
type Config struct {
	Server string `json:"server"` // e.g. https://monitor.home.lan
	HostID string `json:"host_id"`
	Secret string `json:"secret"`
	// PrevSecret is the secret before a key rotation, kept until the server
	// accepts a request signed with the new one: if the server dropped the
	// rotation, the agent can go back instead of being locked out.
	PrevSecret string `json:"prev_secret,omitempty"`
	CAFile     string `json:"ca_file,omitempty"` // internal CA for HTTPS, optional
	// Pins are the server certificates this agent accepts (sha256//...).
	// Set at install from the dashboard's command; updated by the server
	// when it changes its certificate. Empty: normal CA verification.
	Pins []string `json:"pins,omitempty"`
}

// DefaultConfigPath is system-wide when running as root/service, per-user otherwise.
func DefaultConfigPath() string {
	if runtime.GOOS == "windows" {
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "monitoring-agent", "agent.json")
	}
	if os.Geteuid() == 0 {
		return "/etc/monitoring-agent/agent.json"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "monitoring-agent", "agent.json")
}

func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s가 없습니다. 먼저 `monitoring-agent enroll`로 등록하세요", path)
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s 형식 오류: %w", path, err)
	}
	if c.Server == "" || c.HostID == "" || c.Secret == "" {
		return nil, fmt.Errorf("%s에 server/host_id/secret이 없습니다. 다시 등록하세요", path)
	}
	return &c, nil
}

func SaveConfig(path string, c *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := protectPath(filepath.Dir(path)); err != nil {
		return fmt.Errorf("설정 폴더 권한 설정 실패: %w", err)
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// Flushed before and after the rename: after a power loss the file must
	// hold the old or the new secret, never nothing. Saves happen only at
	// enroll, key rotation and certificate changes.
	tmp := path + ".tmp"
	_ = os.Remove(tmp) // a leftover may have other permissions
	if err := writeFileSync(tmp, b, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := protectPath(tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("설정 파일 권한 설정 실패: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

func writeFileSync(name string, b []byte, perm os.FileMode) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
