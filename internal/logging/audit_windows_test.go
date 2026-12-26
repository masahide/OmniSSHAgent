//go:build windows

package logging

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"unsafe"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/sys/windows"
)

func TestAuditLoggerAllowsReadersAndExcludesOtherWriters(t *testing.T) {
	logger := NewAuditLogger(t.TempDir(), true, nil)
	defer logger.Close()
	logger.LogAudit(backend.AuditEvent{Outcome: backend.AuditDenied})
	if _, err := os.ReadFile(logger.Path()); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(logger.Path(), os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		t.Fatal("concurrent audit writer opened the file")
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("unexpected error opening second writer: %v", err)
	}
}

func TestAuditLoggerEnforcesWindowsDACL(t *testing.T) {
	logger := NewAuditLoggerWithLimits(t.TempDir(), true, 256, 3, nil)
	for range 12 {
		logger.LogAudit(backend.AuditEvent{Outcome: backend.AuditAllowed, KeyType: "ssh-ed25519"})
	}
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		path := logger.Path()
		if i != 0 {
			path += "." + strconv.Itoa(i)
		}
		checkAuditAccess(t, path, user.User.Sid)
	}
}

func TestAuditLoggerRejectsHardLinkedDestination(t *testing.T) {
	dir := t.TempDir()
	logger := NewAuditLogger(dir, true, nil)
	defer logger.Close()
	other := filepath.Join(dir, "another-file")
	const original = "unchanged"
	if err := os.WriteFile(other, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, logger.Path()); err != nil {
		t.Fatal(err)
	}
	before, err := windows.GetNamedSecurityInfo(other, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	logger.LogAudit(backend.AuditEvent{Outcome: backend.AuditAllowed})
	after, err := windows.GetNamedSecurityInfo(other, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(other)
	if err != nil || string(data) != original || before.String() != after.String() {
		t.Fatalf("linked destination changed: %v", err)
	}
}

// SDDL can abbreviate the current user's SID (for example, LA). Inspect
// the actual entries so extra principals and incorrect rights also fail.
func checkAuditAccess(t *testing.T, path string, user *windows.SID) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%s: unprotected audit DACL (err=%v)", path, err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 2 {
		t.Fatalf("%s: expected two access entries (err=%v)", path, err)
	}
	var foundUser, foundSystem bool
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			t.Fatal(err)
		}
		const fileAllAccess = 0x1f01ff
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 || ace.Mask != fileAllAccess {
			t.Fatalf("%s: unexpected permissions at entry %d", path, i)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		foundUser = foundUser || sid.Equals(user)
		foundSystem = foundSystem || sid.IsWellKnown(windows.WinLocalSystemSid)
	}
	if !foundUser || !foundSystem {
		t.Fatalf("%s: expected only SYSTEM and the current user", path)
	}
}
