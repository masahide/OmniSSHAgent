//go:build windows

// audit_test.go tests lazy opt-in creation, strict allowlist
// sanitization, and size-based rotation for AuditLogger.

package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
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
}

func TestAuditLoggerRestrictsMetadata(t *testing.T) {
	dir := t.TempDir()
	logger := NewAuditLogger(dir, true, nil)
	defer logger.Close()
	logger.LogAudit(backend.AuditEvent{
		Timestamp:              time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC),
		Outcome:                backend.AuditAllowed,
		KeyType:                "ssh-ed25519",
		Fingerprint:            "SHA256:" + strings.Repeat("A", 43),
		ActionKind:             backend.ActionSSHSig,
		ActionCategory:         "custom-secret-namespace\nforged",
		Transport:              "OpenSSH Pipe",
		CallerPID:              1234,
		CallerPIDSource:        backend.PIDSourceOpenSSHPipeOS,
		CallerProcess:          `C:\Users\private-path\ssh-keygen.exe`,
		CallerAncestryVerified: true,
		CallerParents: []backend.ProcessInfo{
			{PID: 500, Name: `C:\private-path\git.exe`},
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
	if strings.Contains(text, "custom-secret-namespace") || strings.Contains(text, "forged") || strings.Contains(text, "private-path") {
		t.Fatal("unexpected namespace or path in audit log")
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
	if decoded.KeyType != "ssh-ed25519" || decoded.Fingerprint != "SHA256:"+strings.Repeat("A", 43) {
		t.Fatal("missing key metadata")
	}
	if decoded.CallerProcess != "ssh-keygen.exe" || len(decoded.CallerParents) != 2 || decoded.CallerParents[0].Name != "git.exe" || decoded.CallerParents[1].Name != "codex.exe" {
		t.Fatalf("unexpected caller parents: %+v", decoded.CallerParents)
	}
}

func TestAuditLoggerRotatesBySize(t *testing.T) {
	dir := t.TempDir()
	logger := NewAuditLoggerWithLimits(dir, true, 256, 2, nil)
	defer logger.Close()

	for i := 0; i < 6; i++ {
		logger.LogAudit(backend.AuditEvent{
			Outcome:       backend.AuditDenied,
			KeyType:       "ssh-ed25519",
			CallerProcess: "ssh.exe",
		})
	}
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{AuditFileName, AuditFileName + ".1", AuditFileName + ".2"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(data) > 256 || !json.Valid(data) {
			t.Fatalf("invalid rotated file %s (size=%d err=%v)", name, len(data), err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, AuditFileName+".3")); !os.IsNotExist(err) {
		t.Fatalf("expected maxBackups=2 cap, but .3 exists: err=%v", err)
	}
}

func TestAuditLoggerCountsExistingDataAndStaysClosed(t *testing.T) {
	logger := NewAuditLoggerWithLimits(t.TempDir(), true, 256, 1, nil)
	defer logger.Close()
	previous := bytes.Repeat([]byte(" "), 252)
	if err := os.WriteFile(logger.Path(), previous, 0600); err != nil {
		t.Fatal(err)
	}
	event := backend.AuditEvent{Outcome: backend.AuditDenied}
	logger.LogAudit(event)
	if err := logger.Close(); err != nil {
		t.Fatal(err)
	}
	logger.LogAudit(event)
	backup, err := os.ReadFile(logger.Path() + ".1")
	if err != nil || !bytes.Equal(backup, previous) {
		t.Fatalf("existing file was not rotated intact: %v", err)
	}
	current, err := os.ReadFile(logger.Path())
	if err != nil || !json.Valid(current) || bytes.Count(current, []byte("\n")) != 1 {
		t.Fatalf("expected one record after restart: %v", err)
	}
}

func TestAuditLoggerRecoversAfterBlockedRotation(t *testing.T) {
	var warnings bytes.Buffer
	dir := t.TempDir()
	logger := NewAuditLoggerWithLimits(dir, true, 256, 1, slog.New(slog.NewTextHandler(&warnings, nil)))
	defer logger.Close()
	previous := bytes.Repeat([]byte(" "), 252)
	if err := os.WriteFile(logger.Path(), previous, 0600); err != nil {
		t.Fatal(err)
	}
	backup := logger.Path() + ".1"
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	event := backend.AuditEvent{Outcome: backend.AuditDenied, CallerProcess: "unused-process.exe"}
	for range 2 {
		logger.LogAudit(event)
	}
	data, err := os.ReadFile(logger.Path())
	if err != nil || !bytes.Equal(data, previous) {
		t.Fatalf("blocked rotation modified the active file: %v", err)
	}
	if strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), "unused-process") {
		t.Fatal("expected one rotation warning without event metadata")
	}
	if err := os.Rename(backup, filepath.Join(dir, "aside")); err != nil {
		t.Fatal(err)
	}
	logger.LogAudit(event)
	data, err = os.ReadFile(logger.Path())
	if err != nil || !json.Valid(data) || len(data) > 256 {
		t.Fatalf("rotation did not recover: %v", err)
	}
	data, err = os.ReadFile(backup)
	if err != nil || !bytes.Equal(data, previous) {
		t.Fatalf("lost earlier data after recovery: %v", err)
	}
}

func TestAuditLoggerSkipsOversizeEntriesAndLimitsWarnings(t *testing.T) {
	var warnings bytes.Buffer
	logger := NewAuditLoggerWithLimits(t.TempDir(), true, 32, 0, slog.New(slog.NewTextHandler(&warnings, nil)))
	defer logger.Close()
	for range 3 {
		logger.LogAudit(backend.AuditEvent{Outcome: backend.AuditDenied, CallerProcess: "unused-process.exe"})
	}
	if _, err := os.Stat(logger.Path()); !os.IsNotExist(err) {
		t.Fatal("oversize entry created an audit file")
	}
	if strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), "unused-process") {
		t.Fatal("expected one generic warning without event metadata")
	}
}

func TestAuditLoggerExactSSHSigCategories(t *testing.T) {
	log := NewAuditLogger(t.TempDir(), true, nil)
	defer log.Close()
	cases := []struct{ namespace, category string }{
		{"git", "git"}, {"file", "file"}, {"Git", "other"}, {"git ", "other"},
		{"FILE", "other"}, {" file", "other"}, {" ", "other"}, {"custom-private", "other"}, {"", ""},
	}
	for _, tc := range cases {
		log.LogAudit(backend.AuditEvent{Outcome: backend.AuditAllowed, ActionKind: backend.ActionSSHSig, ActionCategory: tc.namespace})
	}
	log.LogAudit(backend.AuditEvent{Outcome: backend.AuditAllowed, ActionKind: backend.ActionSSHAuth, ActionCategory: "git"})
	data, err := os.ReadFile(log.Path())
	if err != nil || bytes.Contains(data, []byte("custom-private")) {
		t.Fatalf("failed to read redacted categories: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(lines) != len(cases)+1 || bytes.Contains(lines[len(cases)], []byte("action_category")) {
		t.Fatal("unexpected record count or category for SSH auth")
	}
	for i, tc := range cases {
		var event backend.AuditEvent
		if json.Unmarshal(lines[i], &event) != nil || event.ActionCategory != tc.category {
			t.Errorf("record %d category = %q, want %q", i, event.ActionCategory, tc.category)
		}
	}
}
