//go:build windows

// confirm_windows_test.go tests confirmation dialog text formatting,
// WM_COMMAND Allow-button origin validation, and key metadata badges.

package tray

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func TestFormatConfirmDetails(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := &agent.Key{
		Format:  sshPub.Type(),
		Blob:    sshPub.Marshal(),
		Comment: "prod-admin",
	}
	details := formatConfirmDetails(backend.ConfirmRequest{
		Key:         key,
		Fingerprint: ssh.FingerprintSHA256(sshPub),
		Caller: backend.CallerInfo{
			Transport:   "OpenSSH Pipe",
			PID:         1234,
			PIDSource:   backend.PIDSourceOpenSSHPipeOS,
			ProcessName: "ssh.exe",
		},
		Action: backend.ActionInfo{
			Kind:     backend.ActionSSHAuth,
			Username: "deploy",
		},
	})
	if details.action != `SSH authentication as "deploy"` {
		t.Fatalf("action = %q", details.action)
	}
	if details.caller != "ssh.exe (PID 1234) via OpenSSH Pipe" {
		t.Fatalf("caller = %q", details.caller)
	}
	if details.keyLabel != "prod-admin (ssh-ed25519)" {
		t.Fatalf("keyLabel = %q", details.keyLabel)
	}
	if !strings.HasPrefix(details.fingerprint, "SHA256:") {
		t.Fatalf("fingerprint = %q", details.fingerprint)
	}
}

func TestFormatListedKeyWithMeta(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := &agent.Key{
		Format:  sshPub.Type(),
		Blob:    sshPub.Marshal(),
		Comment: "work-key",
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	meta := &backend.KeyMetadata{
		ConfirmBeforeUse: true,
		ExpiresAt:        now.Add(95 * time.Minute),
	}
	got := formatListedKeyWithMeta(key, meta, now)
	if !strings.Contains(got, "[confirm, expires in 1h35m]") {
		t.Fatalf("formatted key = %q", got)
	}

	// Untrusted NUL / BiDi chars in comment must be stripped.
	key.Comment = "bad\x00\u202ename"
	got = formatListedKeyWithMeta(key, meta, now)
	if strings.ContainsRune(got, 0) || strings.ContainsRune(got, '\u202e') {
		t.Fatalf("unsanitized key label: %q", got)
	}
}

func TestFormatDurationShortBoundaries(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{45 * time.Second, "45s"},
		{59*time.Second + 800*time.Millisecond, "1m"},
		{59*time.Minute + 45*time.Second, "1h"},
		{2*time.Hour + 5*time.Minute, "2h5m"},
	}
	for _, tc := range tests {
		if got := formatDurationShort(tc.d); got != tc.want {
			t.Fatalf("formatDurationShort(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestIsValidAllowCommand(t *testing.T) {
	const btn uintptr = 0x1234
	if !isValidAllowCommand(idConfirmAllow|(bnClicked<<16), btn, btn) {
		t.Fatal("expected exact allow button BN_CLICKED to be valid")
	}
	if isValidAllowCommand(idConfirmAllow|(bnClicked<<16), 0, btn) {
		t.Fatal("expected synthetic lParam=0 command to be rejected")
	}
	if isValidAllowCommand(idConfirmAllow|(bnClicked<<16), 0x9999, btn) {
		t.Fatal("expected mismatched control HWND to be rejected")
	}
	if isValidAllowCommand(idConfirmAllow|(1<<16), btn, btn) {
		t.Fatal("expected non-BN_CLICKED notification to be rejected")
	}
}
