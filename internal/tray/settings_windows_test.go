//go:build windows

package tray

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"github.com/masahide/OmniSSHAgent/internal/config"
	"github.com/masahide/OmniSSHAgent/internal/testutil"
	"golang.org/x/crypto/ssh"
)

func TestMergeSettingsValidatesAndPreservesReservedFields(t *testing.T) {
	cfg := config.Default()
	cfg.Tray.ShowSignNotifications = true
	cfg = mergeSettings(cfg, settingsValues{
		PageantEnabled: false,
		CygwinEnabled:  true,
		SocketPath:     "",
		BackendType:    config.BackendWindowsOpenSSH,
		Pipe:           "openssh-ssh-agent",
		ConnectTimeout: "3s",
		LogLevel:       "DEBUG",
	})
	if cfg.Interfaces.Pageant.Enabled {
		t.Fatal("pageant should be disabled")
	}
	if cfg.Logging.Level != "debug" {
		t.Fatalf("level=%q", cfg.Logging.Level)
	}
	if cfg.Backend.ConnectTimeout != "3s" {
		t.Fatalf("timeout=%q", cfg.Backend.ConnectTimeout)
	}
	if !cfg.Tray.ShowSignNotifications {
		t.Fatal("reserved tray field was lost")
	}
	if cfg.Backend.Type != config.BackendWindowsOpenSSH {
		t.Fatalf("type=%q", cfg.Backend.Type)
	}
	if _, err := config.Validate(cfg, `C:\cfg.toml`, "", `C:\Users\tester`); err != nil {
		t.Fatal(err)
	}
}

func TestMergeSettingsRejectsInvalidValues(t *testing.T) {
	cfg := mergeSettings(config.Default(), settingsValues{
		PageantEnabled: true,
		CygwinEnabled:  true,
		SocketPath:     "relative.sock",
		BackendType:    config.BackendWindowsOpenSSH,
		Pipe:           "openssh-ssh-agent",
		ConnectTimeout: "5s",
		LogLevel:       "info",
	})
	if _, err := config.Validate(cfg, `C:\cfg.toml`, "", `C:\Users\tester`); err == nil {
		t.Fatal("expected relative socket path to fail")
	}
}

func TestMergeSettingsSelectsEmbeddedBackend(t *testing.T) {
	cfg := mergeSettings(config.Default(), settingsValues{
		PageantEnabled: true,
		CygwinEnabled:  true,
		BackendType:    config.BackendEmbedded,
		Pipe:           "",
		ConnectTimeout: "ignored",
		LogLevel:       "info",
	})
	if cfg.Backend.Type != config.BackendEmbedded {
		t.Fatalf("type=%q", cfg.Backend.Type)
	}
	if _, err := config.Validate(cfg, `C:\cfg.toml`, "", `C:\Users\tester`); err != nil {
		t.Fatal(err)
	}
}

func TestAddKeyFromFile(t *testing.T) {
	dir := t.TempDir()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, encPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(dir, "id_ed25519")
	if err := writePrivateKey(plainPath, priv, nil); err != nil {
		t.Fatal(err)
	}
	encryptedPath := filepath.Join(dir, "id_ed25519_enc")
	if err := writePrivateKey(encryptedPath, encPriv, []byte("secret")); err != nil {
		t.Fatal(err)
	}

	b := testutil.NewBackend()
	if err := addKeyFromFile(b.Add, plainPath, nil); err != nil {
		t.Fatal(err)
	}
	keys, err := b.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
	if got := formatListedKey(keys[0]); got == "" || keys[0].Comment != "id_ed25519" {
		t.Fatalf("listed=%q comment=%q", got, keys[0].Comment)
	}

	asked := false
	if err := addKeyFromFile(b.Add, encryptedPath, func() ([]byte, bool) {
		asked = true
		return []byte("secret"), true
	}); err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Fatal("passphrase was not requested")
	}
	if err := addKeyFromFile(b.Add, filepath.Join(dir, "id.ppk"), nil); err == nil {
		t.Fatal("expected ppk rejection")
	}

	if err := b.Remove(keys[0]); err != nil {
		t.Fatal(err)
	}
	keys, err = b.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 {
		t.Fatalf("after remove remaining=%d", len(keys))
	}
}

func TestAddKeyFromFileCanceledPassphrase(t *testing.T) {
	dir := t.TempDir()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "id_ed25519")
	if err := writePrivateKey(path, priv, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	b := testutil.NewBackend()
	err = addKeyFromFile(b.Add, path, func() ([]byte, bool) { return nil, false })
	if !errors.Is(err, errDialogCanceled) {
		t.Fatalf("err=%v", err)
	}
	keys, err := b.List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
}

func writePrivateKey(path string, key any, passphrase []byte) error {
	var block *pem.Block
	var err error
	if len(passphrase) == 0 {
		block, err = ssh.MarshalPrivateKey(key, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "", passphrase)
	}
	if err != nil {
		return err
	}
	return os.WriteFile(path, pem.EncodeToMemory(block), 0600)
}

func TestSettingsCommandOpensDialogHook(t *testing.T) {
	old := openSettingsDialog
	defer func() { openSettingsDialog = old }()
	opened := 0
	openSettingsDialog = func(*Tray) { opened++ }
	tray := New(`C:\Config\config.toml`, `C:\Logs`, nil)
	tray.command(menuSettings)
	if opened != 1 {
		t.Fatalf("opened=%d", opened)
	}
}

func TestMergeSettingsEmbeddedConfirmationAndPreservesDisabledFields(t *testing.T) {
	cfg := config.Default()
	cfg = mergeSettings(cfg, settingsValues{
		PageantEnabled:  true,
		CygwinEnabled:   true,
		BackendType:     config.BackendEmbedded,
		AlwaysConfirm:   true,
		ConfirmTimeout:  "45s",
		DefaultLifetime: "4h",
		AuditLog:        true,
		LogLevel:        "info",
	})
	if _, err := config.Validate(cfg, `C:\cfg.toml`, "", `C:\Users\tester`); err != nil {
		t.Fatal(err)
	}
	if !cfg.Backend.AlwaysConfirm || !cfg.Backend.AuditLog || cfg.Backend.ConfirmTimeout != "45s" || cfg.Backend.DefaultLifetime != "4h" {
		t.Fatalf("unexpected embedded settings: %+v", cfg.Backend)
	}

	// Switching back to Windows OpenSSH preserves embedded fields even if disabled UI inputs are invalid.
	cfg = mergeSettings(cfg, settingsValues{
		PageantEnabled:  true,
		CygwinEnabled:   true,
		BackendType:     config.BackendWindowsOpenSSH,
		Pipe:            "openssh-ssh-agent",
		ConnectTimeout:  "5s",
		AlwaysConfirm:   false,
		ConfirmTimeout:  "invalid",
		DefaultLifetime: "invalid",
		AuditLog:        false,
		LogLevel:        "info",
	})
	if _, err := config.Validate(cfg, `C:\cfg.toml`, "", `C:\Users\tester`); err != nil {
		t.Fatalf("disabled embedded fields should not invalidate windows-openssh config: %v", err)
	}
	if !cfg.Backend.AuditLog || cfg.Backend.ConfirmTimeout != "45s" || cfg.Backend.DefaultLifetime != "4h" {
		t.Fatalf("expected embedded fields to be preserved, got %+v", cfg.Backend)
	}
}

type stubPolicyBackend struct {
	backend.Backend
	calls int
	last  backend.PolicyConfig
}

func (s *stubPolicyBackend) UpdatePolicy(p backend.PolicyConfig) {
	s.calls++
	s.last = p
}

func TestApplyPolicyUpdateDispatch(t *testing.T) {
	rtEmbedded := config.RuntimeConfig{
		BackendType:     config.BackendEmbedded,
		AlwaysConfirm:   true,
		ConfirmTimeout:  30 * time.Second,
		DefaultLifetime: 10 * time.Minute,
	}
	rtExternal := config.RuntimeConfig{
		BackendType:     config.BackendWindowsOpenSSH,
		AlwaysConfirm:   true,
		ConfirmTimeout:  30 * time.Second,
		DefaultLifetime: 10 * time.Minute,
	}

	applyPolicyUpdate(nil, rtEmbedded)
	applyPolicyUpdate(testutil.NewBackend(), rtEmbedded)

	stub := &stubPolicyBackend{Backend: testutil.NewBackend()}
	applyPolicyUpdate(stub, rtExternal)
	if stub.calls != 0 {
		t.Fatalf("expected 0 policy updates for windows-openssh, got %d", stub.calls)
	}

	applyPolicyUpdate(stub, rtEmbedded)
	if stub.calls != 1 || !stub.last.AlwaysConfirm || stub.last.ConfirmTimeout != 30*time.Second || stub.last.DefaultLifetime != 10*time.Minute {
		t.Fatalf("unexpected policy update: calls=%d policy=%+v", stub.calls, stub.last)
	}
}
