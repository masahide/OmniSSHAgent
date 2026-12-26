//go:build windows

package cygwin

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

type socketSecurity struct {
	user       *windows.SID
	descriptor *windows.SECURITY_DESCRIPTOR
}

func newSocketSecurity() (socketSecurity, error) {
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return socketSecurity{}, fmt.Errorf("get socket owner: %w", err)
	}
	user := token.User.Sid
	if user == nil {
		return socketSecurity{}, errors.New("missing socket owner SID")
	}
	// Set the owner explicitly, including when running with an elevated token.
	sid := user.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;FA;;;SY)(A;;FA;;;" + sid + ")")
	if err != nil {
		return socketSecurity{}, fmt.Errorf("build socket security descriptor: %w", err)
	}
	return socketSecurity{user, sd}, nil
}

// CREATE_NEW and exclusive sharing keep this exact object under our control
// through publication or rollback. No nonce bytes are written until the
// filesystem and the effective security descriptor have been checked.
func (s socketSecurity) createTemp(path string, attributes uint32) (*os.File, error) {
	name := filepath.Join(filepath.Dir(path), ".omnisshagent-"+rand.Text()+".tmp")
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: s.descriptor,
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL|windows.DELETE,
		0, sa, windows.CREATE_NEW, windows.FILE_FLAG_OPEN_REPARSE_POINT|attributes, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), name)
	if err := s.verify(h); err != nil {
		return nil, errors.Join(err, deleteFile(f), f.Close())
	}
	return f, nil
}

func (s socketSecurity) verify(h windows.Handle) error {
	if err := checkSocketFile(h); err != nil {
		return err
	}
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return fmt.Errorf("check socket filesystem security: %w", err)
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return errors.New("Cygwin socket requires a filesystem with persistent Windows ACLs")
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read socket security: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(s.user) {
		return errors.New("unexpected socket file owner")
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("socket file DACL is not protected")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 2 {
		return errors.New("unexpected socket access list")
	}
	var system, current bool
	for i := range uint32(acl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		const fileAllAccess = 0x1f01ff
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 || ace.Mask != fileAllAccess {
			return errors.New("unexpected socket permissions")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		isSystem, isCurrent := sid.IsWellKnown(windows.WinLocalSystemSid), sid.Equals(s.user)
		if !isSystem && !isCurrent {
			return errors.New("unexpected socket file principal")
		}
		system = system || isSystem
		current = current || isCurrent
	}
	if !system || !current {
		return errors.New("socket access must be limited to the current user and SYSTEM")
	}
	return nil
}
