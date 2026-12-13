//go:build windows

// audit_windows_test.go verifies that audit.jsonl receives a protected Windows
// DACL restricted to SYSTEM and the current user SID.

package logging

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/sys/windows"
)

func TestAuditLoggerEnforcesWindowsDACL(t *testing.T) {
	dir := t.TempDir()
	logger := NewAuditLogger(dir, true, nil)
	defer logger.Close()

	logger.LogAudit(backend.AuditEvent{
		Outcome:       backend.AuditAllowed,
		KeyType:       "ssh-ed25519",
		Fingerprint:   "SHA256:acl-check",
		CallerProcess: "ssh.exe",
	})
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, AuditFileName)
	sd, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	sddl := sd.String()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user.User.Sid == nil {
		t.Fatalf("resolve user SID: %v", err)
	}
	if !strings.HasPrefix(sddl, "D:P") {
		t.Fatalf("expected protected DACL (D:P...), got %q", sddl)
	}
	if !strings.Contains(sddl, "SY)") || !strings.Contains(sddl, user.User.Sid.String()+")") {
		t.Fatalf("expected SYSTEM and current user ACEs in DACL, got %q", sddl)
	}
	if strings.Contains(sddl, ";WD)") || strings.Contains(sddl, ";BU)") || strings.Contains(sddl, ";AU)") {
		t.Fatalf("unexpected broad principal in audit DACL: %q", sddl)
	}
}
