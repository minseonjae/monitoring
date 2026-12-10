//go:build !windows

package agent

import "os"

// IsAdmin reports whether the agent may install services (root).
func IsAdmin() bool { return os.Geteuid() == 0 }

// protectPath is a no-op on Unix: file modes (0600/0700) already do it.
func protectPath(string) error { return nil }

// syncDir makes a rename in dir durable. Errors are ignored: the rename
// itself already succeeded.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
