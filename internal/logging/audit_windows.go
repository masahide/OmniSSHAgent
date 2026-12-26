//go:build windows

// audit_windows.go opens or creates audit.jsonl with an explicit protected
// Windows DACL granting access only to SYSTEM and the current user.

package logging

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

type auditFileMode int

const (
	appendAudit auditFileMode = iota
	rotateAudit
	createAudit
)

// Verify the object and enforce the protected DACL through the same handle
// before an append or rename, including on backups restored without ACLs.
func openProtectedAuditFile(path string, mode auditFileMode) (*os.File, error) {
	return openCheckedAuditFile(path, mode, verifyAuditProtection, nil)
}

func openCheckedAuditFile(path string, mode auditFileMode, verify func(windows.Handle, *windows.SID) error, expected os.FileInfo) (_ *os.File, err error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("resolve current user SID: %w", err)
	}
	sd, dacl, err := auditSecurityDescriptor(user.User.Sid)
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
	access := uint32(windows.FILE_READ_ATTRIBUTES | windows.WRITE_DAC | windows.READ_CONTROL | windows.SYNCHRONIZE)
	disposition := uint32(windows.OPEN_ALWAYS)
	share := uint32(windows.FILE_SHARE_READ)
	switch mode {
	case rotateAudit:
		// A reader denying delete access must block the whole rotation.
		access |= windows.DELETE
		disposition = windows.OPEN_EXISTING
	case createAudit:
		// A provisional file is ours only if CREATE_NEW succeeds. Keep it
		// exclusive so a failed rotation can remove it through this handle.
		access |= windows.DELETE
		disposition = windows.CREATE_NEW
		share = 0
	case appendAudit:
		access |= windows.FILE_APPEND_DATA | windows.FILE_READ_DATA
		if expected != nil {
			disposition = windows.OPEN_EXISTING
		}
	}
	handle, err := windows.CreateFile(
		pathPtr,
		access,
		share,
		sa,
		disposition,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("open protected audit file: %w", err)
	}
	f := os.NewFile(uintptr(handle), path)
	defer func() {
		if err != nil {
			if mode == createAudit {
				err = errors.Join(err, discardNewAuditFile(f))
			} else {
				err = errors.Join(err, f.Close())
			}
		}
	}()
	// Verify the opened object before changing an existing file's permissions.
	var info windows.ByHandleFileInformation
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_DISK || windows.GetFileInformationByHandle(handle, &info) != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 ||
		info.NumberOfLinks != 1 {
		return nil, errors.New("audit destination must be a regular file with a single link")
	}
	if mode == rotateAudit && info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY != 0 {
		return nil, errors.New("read-only audit file cannot be rotated")
	}
	if expected != nil {
		opened, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !os.SameFile(expected, opened) || opened.Size() != 0 {
			return nil, errors.New("new audit file changed before append")
		}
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
		return nil, fmt.Errorf("enforce audit file DACL: %w", err)
	}
	if err := verify(handle, user.User.Sid); err != nil {
		return nil, fmt.Errorf("verify audit file DACL: %w", err)
	}
	return f, nil
}

func auditSecurityDescriptor(user *windows.SID) (*windows.SECURITY_DESCRIPTOR, *windows.ACL, error) {
	if user == nil {
		return nil, nil, errors.New("token has no user SID")
	}
	sddl := "D:P(A;;FA;;;SY)(A;;FA;;;" + user.String() + ")"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, nil, fmt.Errorf("build audit security descriptor: %w", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, nil, fmt.Errorf("extract audit DACL: %w", err)
	}
	if dacl == nil {
		return nil, nil, errors.New("missing audit DACL")
	}
	return sd, dacl, nil
}

// Check the effective entries on the opened object. Security descriptor
// strings can abbreviate SIDs differently on different Windows accounts.
func verifyAuditProtection(handle windows.Handle, user *windows.SID) error {
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("audit file DACL is not protected")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 2 {
		return errors.New("unexpected audit file access list")
	}
	var system, current bool
	for i := range uint32(acl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		const fileAllAccess = 0x1f01ff
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 || ace.Mask != fileAllAccess {
			return errors.New("unexpected audit file permissions")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		isSystem, isCurrent := sid.IsWellKnown(windows.WinLocalSystemSid), sid.Equals(user)
		if !isSystem && !isCurrent {
			return errors.New("unexpected audit file principal")
		}
		system = system || isSystem
		current = current || isCurrent
	}
	if !system || !current {
		return errors.New("unexpected audit file principals")
	}
	return nil
}
