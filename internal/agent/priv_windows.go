//go:build windows

package agent

import "golang.org/x/sys/windows"

// IsAdmin reports whether the process runs elevated ("관리자 권한으로 실행").
func IsAdmin() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// protectPath limits a file or directory to SYSTEM and Administrators.
// File modes mean nothing on Windows, and %ProgramData% is readable by all
// local users by default; the config holds the host's secret.
func protectPath(path string) error {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// syncDir: Windows cannot flush a directory handle; NTFS journals the rename.
func syncDir(string) {}
