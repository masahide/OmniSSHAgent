// caller_test.go verifies SSH payload action parsing, caller summary
// formatting, and control/BiDi character sanitization.

package backend

import (
	"encoding/binary"
	"testing"
)

func appendSSHString(dst []byte, s []byte) []byte {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s)))
	dst = append(dst, lenBuf[:]...)
	return append(dst, s...)
}

func TestParseSignDataSSHAuth(t *testing.T) {
	var payload []byte
	payload = appendSSHString(payload, []byte("session-id-bytes"))
	payload = append(payload, sshMsgUserAuthRequest)
	payload = appendSSHString(payload, []byte("deploy"))
	payload = appendSSHString(payload, []byte("ssh-connection"))
	payload = appendSSHString(payload, []byte("publickey"))
	payload = append(payload, 1)
	payload = appendSSHString(payload, []byte("ssh-ed25519"))
	payload = appendSSHString(payload, []byte("fake-pubkey-blob"))

	info := ParseSignData(payload)
	if info.Kind != ActionSSHAuth || info.Username != "deploy" || info.HostBound {
		t.Fatalf("unexpected info: %+v", info)
	}
	if got := info.Summary(); got != `SSH authentication as "deploy"` {
		t.Fatalf("summary = %q", got)
	}
}

func TestParseSignDataSSHAuthHostBound(t *testing.T) {
	var payload []byte
	payload = appendSSHString(payload, []byte("session-id-bytes"))
	payload = append(payload, sshMsgUserAuthRequest)
	payload = appendSSHString(payload, []byte("admin"))
	payload = appendSSHString(payload, []byte("ssh-connection"))
	payload = appendSSHString(payload, []byte("publickey-hostbound-v00@openssh.com"))
	payload = append(payload, 1)
	payload = appendSSHString(payload, []byte("ssh-ed25519"))
	payload = appendSSHString(payload, []byte("fake-pubkey-blob"))
	payload = appendSSHString(payload, []byte("fake-hostkey-blob"))

	info := ParseSignData(payload)
	if info.Kind != ActionSSHAuth || info.Username != "admin" || !info.HostBound {
		t.Fatalf("unexpected info: %+v", info)
	}
}

func TestParseSignDataSSHSig(t *testing.T) {
	var payload []byte
	payload = append(payload, []byte("SSHSIG")...)
	payload = appendSSHString(payload, []byte("git"))
	payload = appendSSHString(payload, nil)
	payload = appendSSHString(payload, []byte("sha512"))
	payload = appendSSHString(payload, []byte("hash-bytes"))

	info := ParseSignData(payload)
	if info.Kind != ActionSSHSig || info.Namespace != "git" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if got := info.Summary(); got != `SSH signature (namespace: "git")` {
		t.Fatalf("summary = %q", got)
	}
}

func TestParseSignDataUnknown(t *testing.T) {
	info := ParseSignData([]byte("arbitrary signing payload"))
	if info.Kind != ActionUnknown {
		t.Fatalf("unexpected info: %+v", info)
	}
}

func TestCallerSummaryAndSanitization(t *testing.T) {
	verified := CallerInfo{
		Transport:      "OpenSSH Pipe",
		PID:            4242,
		PIDSource:      PIDSourceOpenSSHPipeOS,
		ProcessName:    "ssh.exe",
		ExecutablePath: `C:\Windows\System32\OpenSSH\ssh.exe`,
	}
	if got := verified.Summary(); got != `ssh.exe (PID 4242) via OpenSSH Pipe [C:\Windows\System32\OpenSSH\ssh.exe]` {
		t.Fatalf("verified summary = %q", got)
	}

	unverified := CallerInfo{
		Transport:   "Pageant",
		PID:         99,
		PIDSource:   PIDSourcePageantWindowUnverified,
		ProcessName: "putty.exe",
	}
	if got := unverified.Summary(); got != "putty.exe (PID 99, unverified) via Pageant" {
		t.Fatalf("unverified summary = %q", got)
	}

	dirty := "git\x00\r\n\u2028\u2029\u202eevil"
	if got := SanitizeDisplayString(dirty, 64); got != "gitevil" {
		t.Fatalf("sanitized = %q", got)
	}

	withParents := CallerInfo{
		Transport:        "OpenSSH Pipe",
		PID:              4242,
		PIDSource:        PIDSourceOpenSSHPipeOS,
		ProcessName:      "ssh.exe",
		ExecutablePath:   `C:\Windows\System32\OpenSSH\ssh.exe`,
		AncestryVerified: true,
		Parents: []ProcessInfo{
			{PID: 3000, Name: "git.exe"},
			{PID: 2000, Name: "codex.exe"},
		},
	}
	if got := withParents.Summary(); got != `ssh.exe (PID 4242) via OpenSSH Pipe [C:\Windows\System32\OpenSSH\ssh.exe] <- git.exe <- codex.exe` {
		t.Fatalf("parent chain summary = %q", got)
	}
}
