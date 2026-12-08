//go:build windows

// caller_windows.go resolves Windows client process names and executable paths
// from a PID without querying process command lines.

package backend

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// LookupProcess resolves the base executable name and full path for pid.
// If the process has already exited or cannot be queried, empty strings are returned.
func LookupProcess(pid uint32) (name string, exePath string) {
	if pid == 0 {
		return "", ""
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", ""
	}
	defer windows.CloseHandle(handle)

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return "", ""
	}
	exePath = windows.UTF16ToString(buf[:size])
	return filepath.Base(exePath), exePath
}

// ResolveCallerDetails lazily populates ProcessName and ExecutablePath from c.PID
// when they have not already been supplied (for example, by unit tests).
func ResolveCallerDetails(c CallerInfo) CallerInfo {
	if c.PID != 0 && c.ProcessName == "" && c.ExecutablePath == "" {
		c.ProcessName, c.ExecutablePath = LookupProcess(c.PID)
	}
	return c
}
