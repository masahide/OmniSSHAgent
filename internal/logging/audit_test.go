//go:build windows

// audit_test.go tests lazy opt-in creation, live enablement, strict allowlist
// sanitization, and size-based rotation for AuditLogger.

package logging

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
)

func TestAuditLoggerDisabledDoesNotCreateFile(t *testing.T) {
	dir := t.TempDir()
	logger := NewAuditLogger(dir, false, nil)
	defer logger.Close()

	logger.LogAudit(backend.AuditEvent{
		Outcome: backend.AuditAllowed,
		KeyType: "ssh-ed25519",
	})
	if _, err := os.Stat(filepath.Join(dir, AuditFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected no audit file when disabled, stat err=%v", err)
	}

	logger.SetEnabled(true)
	logger.LogAudit(backend.AuditEvent{
		Timestamp:              time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC),
		Outcome:                backend.AuditAllowed,
		KeyType:                "ssh-ed25519",
		Fingerprint:            "SHA256:test",
		ActionKind:             backend.ActionSSHSig,
		ActionCategory:         "custom-secret-namespace\nforged",
		Transport:              "OpenSSH Pipe",
		CallerPID:              1234,
		CallerPIDSource:        backend.PIDSourceOpenSSHPipeOS,
		CallerProcess:          "ssh-keygen.exe",
		CallerAncestryVerified: true,
		CallerParents: []backend.ProcessInfo{
			{PID: 500, Name: "git.exe"},
			{PID: 100, Name: "codex.exe"},
		},
		ConfirmRequired: true,
	})
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, AuditFileName))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	// Arbitrary namespace strings must never appear in the persisted audit file.
	if strings.Contains(text, "custom-secret-namespace") || strings.Contains(text, "forged") {
		t.Fatalf("signing-derived string leaked into audit log: %s", text)
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 JSONL line, got %d: %q", len(lines), text)
	}
	var decoded backend.AuditEvent
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("unmarshal audit line: %v", err)
	}
	if decoded.ActionCategory != "other" {
		t.Fatalf("action_category = %q, want %q", decoded.ActionCategory, "other")
	}
	if decoded.CallerPIDSource != backend.PIDSourceOpenSSHPipeOS || !decoded.CallerAncestryVerified {
		t.Fatalf("unexpected attribution metadata: %+v", decoded)
	}
	if len(decoded.CallerParents) != 2 || decoded.CallerParents[1].Name != "codex.exe" {
		t.Fatalf("unexpected caller parents: %+v", decoded.CallerParents)
	}
}

func TestAuditLoggerRotatesBySize(t *testing.T) {
	dir := t.TempDir()
	logger := NewAuditLoggerWithLimits(dir, true, 160, 2, nil)
	defer logger.Close()

	for i := 0; i < 6; i++ {
		logger.LogAudit(backend.AuditEvent{
			Outcome:       backend.AuditDenied,
			KeyType:       "ssh-ed25519",
			Fingerprint:   "SHA256:rotation-test-fingerprint",
			CallerProcess: "ssh.exe",
		})
	}
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{AuditFileName, AuditFileName + ".1", AuditFileName + ".2"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("expected rotated file %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, AuditFileName+".3")); !os.IsNotExist(err) {
		t.Fatalf("expected maxBackups=2 cap, but .3 exists: err=%v", err)
	}
}
