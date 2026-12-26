//go:build windows

// audit_windows.go opens or creates audit.jsonl with an explicit protected
// Windows DACL granting access only to SYSTEM and the current user.

package logging

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openProtectedAuditFile opens or creates path for append-only writes with an
// explicit protected DACL granting full access only to SYSTEM and the current
// Windows user. It also enforces the DACL directly on the opened file handle so
// pre-existing files are hardened atomically by handle before any write occurs.
func openProtectedAuditFile(path string) (*os.File, error) {
	sd, dacl, err := auditSecurityDescriptor()
	if err != nil {
		return nil, err
	}
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	// FILE_APPEND_DATA | WRITE_DAC | READ_CONTROL | SYNCHRONIZE allows safe
	// append writes and handle-based DACL enforcement without truncating.
	// FILE_SHARE_DELETE allows log rotation even while a viewer holds the file open.
	access := uint32(windows.FILE_APPEND_DATA | windows.WRITE_DAC | windows.READ_CONTROL | windows.SYNCHRONIZE)
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	handle, err := windows.CreateFile(
		pathPtr,
		access,
		share,
		sa,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("create protected audit file: %w", err)
	}
	if err := windows.SetSecurityInfo(
		handle,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("enforce audit file DACL: %w", err)
	}
	return os.NewFile(uintptr(handle), path), nil
}

func auditSecurityDescriptor() (*windows.SECURITY_DESCRIPTOR, *windows.ACL, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user.User.Sid == nil {
		return nil, nil, fmt.Errorf("resolve current user SID: %w", err)
	}
	sddl := "D:P(A;;GA;;;SY)(A;;GA;;;" + user.User.Sid.String() + ")"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, nil, fmt.Errorf("build audit security descriptor: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return nil, nil, fmt.Errorf("extract audit DACL: %w", err)
	}
	return sd, dacl, nil
}
