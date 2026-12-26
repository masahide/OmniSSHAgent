package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultValidate(t *testing.T) {
	rt, err := Validate(Default(), `C:\cfg.toml`, `C:\logs`, `C:\Users\tester`)
	if err != nil {
		t.Fatal(err)
	}
	if rt.BackendPipePath != `\\.\pipe\openssh-ssh-agent` {
		t.Fatalf("pipe = %q", rt.BackendPipePath)
	}
	if rt.BackendType != BackendWindowsOpenSSH {
		t.Fatalf("backend type = %q", rt.BackendType)
	}
	if !rt.PageantEnabled || !rt.CygwinEnabled {
		t.Fatal("interfaces should be enabled")
	}
}

func TestEmbeddedBackendIgnoresExternalBackendFields(t *testing.T) {
	cfg := Default()
	cfg.Backend.Type = BackendEmbedded
	cfg.Backend.Pipe = ""
	cfg.Backend.ConnectTimeout = "not-a-duration"
	rt, err := Validate(cfg, `C:\cfg.toml`, `C:\logs`, `C:\Users\tester`)
	if err != nil {
		t.Fatal(err)
	}
	if rt.BackendType != BackendEmbedded {
		t.Fatalf("backend type = %q", rt.BackendType)
	}
	if rt.BackendPipePath != "" {
		t.Fatalf("embedded backend pipe = %q", rt.BackendPipePath)
	}
	if rt.ConnectTimeout != DefaultConnectTimeout {
		t.Fatalf("embedded internal timeout = %s", rt.ConnectTimeout)
	}
}

func TestDecodeRejectsUnknownFields(t *testing.T) {
	_, err := Decode(strings.NewReader("version=1\nunknown=true\n"))
	if err == nil {
		t.Fatal("expected unknown field error")
	}
}

func TestValidationFailures(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
	}{
		{"version", func(c *Config) { c.Version = 2 }},
		{"backend", func(c *Config) { c.Backend.Type = "local" }},
		{"pipe", func(c *Config) { c.Backend.Pipe = "" }},
		{"timeout", func(c *Config) { c.Backend.ConnectTimeout = "0s" }},
		{"confirm_timeout_zero", func(c *Config) { c.Backend.Type = BackendEmbedded; c.Backend.ConfirmTimeout = "0s" }},
		{"confirm_timeout_invalid", func(c *Config) { c.Backend.Type = BackendEmbedded; c.Backend.ConfirmTimeout = "nope" }},
		{"confirm_timeout_too_large", func(c *Config) { c.Backend.Type = BackendEmbedded; c.Backend.ConfirmTimeout = "24h" }},
		{"default_lifetime_zero", func(c *Config) { c.Backend.Type = BackendEmbedded; c.Backend.DefaultLifetime = "-5m" }},
		{"default_lifetime_invalid", func(c *Config) { c.Backend.Type = BackendEmbedded; c.Backend.DefaultLifetime = "abc" }},
		{"path", func(c *Config) { c.Interfaces.Cygwin.SocketPath = "relative" }},
		{"level", func(c *Config) { c.Logging.Level = "trace" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			tt.edit(&cfg)
			if _, err := Validate(cfg, `C:\cfg`, `C:\logs`, `C:\Users\x`); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestCreateDefaultDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	created, err := CreateDefault(path)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	created, err = CreateDefault(path)
	if err != nil || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "sentinel" {
		t.Fatal("existing file overwritten")
	}
}

func TestRollbackPreservesLaterEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := Default()
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Logging.Level = "debug"
	rollback, err := SaveWithRollback(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Logging.Level = "warn"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err == nil {
		t.Fatal("rollback should report an intervening edit")
	}
	if got, err := Load(path); err != nil || got != cfg {
		t.Fatalf("lost the intervening edit: got=%+v err=%v", got, err)
	}
}

func TestConfirmationAndLifetimeConfig(t *testing.T) {
	cfg := Default()
	cfg.Backend.Type = BackendEmbedded
	cfg.Backend.AlwaysConfirm = true
	cfg.Backend.ConfirmTimeout = "45s"
	cfg.Backend.DefaultLifetime = "8h"
	cfg.Backend.AuditLog = true
	rt, err := Validate(cfg, `C:\cfg.toml`, `C:\logs`, `C:\Users\tester`)
	if err != nil {
		t.Fatal(err)
	}
	if !rt.AlwaysConfirm || !rt.AuditLog {
		t.Fatalf("expected AlwaysConfirm=true and AuditLog=true, got %+v", rt)
	}
	if rt.ConfirmTimeout != 45*time.Second {
		t.Fatalf("confirm timeout = %s", rt.ConfirmTimeout)
	}
	if rt.DefaultLifetime != 8*time.Hour {
		t.Fatalf("default lifetime = %s", rt.DefaultLifetime)
	}

	// Empty confirm_timeout falls back to default for backwards compatibility.
	cfg.Backend.ConfirmTimeout = ""
	cfg.Backend.DefaultLifetime = ""
	rt, err = Validate(cfg, `C:\cfg.toml`, `C:\logs`, `C:\Users\tester`)
	if err != nil {
		t.Fatal(err)
	}
	if rt.ConfirmTimeout != DefaultConfirmTimeout {
		t.Fatalf("fallback confirm timeout = %s", rt.ConfirmTimeout)
	}
	if rt.DefaultLifetime != 0 {
		t.Fatalf("expected zero default lifetime, got %s", rt.DefaultLifetime)
	}

	// External windows-openssh mode ignores invalid unused embedded fields.
	extCfg := Default()
	extCfg.Backend.Type = BackendWindowsOpenSSH
	extCfg.Backend.ConfirmTimeout = "not-a-duration"
	extCfg.Backend.DefaultLifetime = "-10s"
	extCfg.Backend.AuditLog = true
	if external, err := Validate(extCfg, `C:\cfg.toml`, `C:\logs`, `C:\Users\tester`); err != nil {
		t.Fatalf("external backend should ignore unused embedded fields: %v", err)
	} else if external.AuditLog {
		t.Fatal("external mode must not enable embedded audit logging")
	}
}
