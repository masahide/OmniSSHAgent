//go:build windows

package cygwin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Use a real, distinct local account SID without creating an account or
// switching identities. Windows computes the rights granted by the ACL.
func localServiceCanRead(t *testing.T, sd *windows.SECURITY_DESCRIPTOR) bool {
	t.Helper()
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		t.Fatalf("missing DACL: %v", err)
	}
	other, err := windows.CreateWellKnownSid(windows.WinLocalServiceSid)
	if err != nil {
		t.Fatal(err)
	}
	trustee := windows.TRUSTEE{
		TrusteeForm:  windows.TRUSTEE_IS_SID,
		TrusteeType:  windows.TRUSTEE_IS_USER,
		TrusteeValue: windows.TrusteeValueFromSID(other),
	}
	var rights uint32
	proc := windows.NewLazySystemDLL("advapi32.dll").NewProc("GetEffectiveRightsFromAclW")
	code, _, _ := proc.Call(uintptr(unsafe.Pointer(acl)), uintptr(unsafe.Pointer(&trustee)), uintptr(unsafe.Pointer(&rights)))
	if code != 0 {
		t.Fatal(windows.Errno(code))
	}
	return rights&windows.FILE_READ_DATA != 0
}

func socketSecurityInfo(t *testing.T, path string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}

func setSocketDirDACL(t *testing.T, dir, dacl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(dacl)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func sharedSocketDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setSocketDirDACL(t, dir, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;"+user.User.Sid.String()+")(A;OICI;FR;;;LS)")
	control := filepath.Join(dir, "inherited.txt")
	if err := os.WriteFile(control, []byte("inherited"), 0600); err != nil {
		t.Fatal(err)
	}
	if !localServiceCanRead(t, socketSecurityInfo(t, control)) {
		t.Fatal("ordinary files must inherit Local Service read access in this fixture")
	}
	return dir
}

func checkPrivateSocket(t *testing.T, sd *windows.SECURITY_DESCRIPTOR) {
	t.Helper()
	if localServiceCanRead(t, sd) {
		t.Fatal("Local Service can read a private socket file")
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("DACL is not protected: %v", err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 2 {
		t.Fatalf("unexpected socket ACL: %v", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
		t.Fatalf("unexpected socket owner: %v", err)
	}
	var foundUser, foundSystem bool
	for i := range uint32(acl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 || ace.Mask&windows.FILE_READ_DATA == 0 {
			t.Fatal("unexpected socket access entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		foundUser = foundUser || sid.Equals(user.User.Sid)
		foundSystem = foundSystem || sid.IsWellKnown(windows.WinLocalSystemSid)
	}
	if !foundUser || !foundSystem {
		t.Fatal("expected only current user and SYSTEM")
	}
}

func TestPrivateSocketStaging(t *testing.T) {
	dir := sharedSocketDir(t)
	security, err := newSocketSecurity()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		name       string
		attributes uint32
	}{
		{"agent.sock", windows.FILE_ATTRIBUTE_SYSTEM | windows.FILE_ATTRIBUTE_READONLY},
		{"agent.sock.owner", windows.FILE_ATTRIBUTE_NORMAL},
	} {
		t.Run(file.name, func(t *testing.T) {
			f, err := security.createTemp(filepath.Join(dir, file.name), file.attributes)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			defer func() {
				if err := deleteFile(f); err != nil {
					t.Error(err)
				}
			}()
			if info, err := f.Stat(); err != nil || info.Size() != 0 {
				t.Fatalf("expected an empty staging file: %v", err)
			}
			sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
			if err != nil {
				t.Fatal(err)
			}
			checkPrivateSocket(t, sd)
		})
	}
}

func TestSocketPublicationRejectsUnsafeACL(t *testing.T) {
	security, err := newSocketSecurity()
	if err != nil {
		t.Fatal(err)
	}
	sid := security.user.String()
	for _, tc := range []struct{ name, dacl string }{
		{"inherited", ""},
		{"extra reader", "D:P(A;;FA;;;SY)(A;;FA;;;" + sid + ")(A;;FR;;;LS)"},
		{"wrong principal", "D:P(A;;FA;;;LS)(A;;FA;;;" + sid + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := sharedSocketDir(t)
			bad := socketSecurity{user: security.user}
			if tc.dacl != "" {
				sd, err := windows.SecurityDescriptorFromString("O:" + sid + tc.dacl)
				if err != nil {
					t.Fatal(err)
				}
				bad.descriptor = sd
			}
			path := filepath.Join(dir, "agent.sock")
			if _, err := bad.installFile(path, []byte("test"), windows.FILE_ATTRIBUTE_SYSTEM|windows.FILE_ATTRIBUTE_READONLY); err == nil {
				t.Fatal("published a file with unsafe permissions")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 || entries[0].Name() != "inherited.txt" {
				t.Fatalf("unexpected files after failed protection check: %v", err)
			}
		})
	}
}

func TestSocketRejectsAlternateDataStream(t *testing.T) {
	path := filepath.Join(sharedSocketDir(t), "inherited.txt")
	c := New(nil, path+":socket", time.Second, nil)
	if err := c.prepareExisting(); err == nil {
		t.Fatal("accepted an alternate data stream as a socket path")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "inherited" {
		t.Fatal("changed the host file")
	}
}

func TestSocketStartupFailsWhenDirectoryDeniesCreation(t *testing.T) {
	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	// Deny FILE_ADD_FILE only on this directory, leaving cleanup possible.
	setSocketDirDACL(t, dir, "D:P(D;;0x2;;;"+sid+")(A;;FA;;;SY)(A;;FA;;;"+sid+")")
	c := New(nil, filepath.Join(dir, "agent.sock"), time.Second, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := c.Start(ctx); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("expected access denied during startup, got %v", err)
	}
	select {
	case err := <-c.Ready():
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Fatalf("expected failed readiness, got %v", err)
		}
	default:
		t.Fatal("startup failure was not reported")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected files after startup failure: %v", err)
	}
}
