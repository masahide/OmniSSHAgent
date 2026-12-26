//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"github.com/masahide/OmniSSHAgent/internal/config"
	"github.com/masahide/OmniSSHAgent/internal/logging"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func TestEmbeddedBackendCompositionIncludesAllInterfaces(t *testing.T) {
	runtimeConfig := config.RuntimeConfig{
		BackendType:    config.BackendEmbedded,
		ConnectTimeout: time.Second,
		CygwinPath:     `C:\Users\tester\.ssh\test.sock`,
		PageantEnabled: true,
		CygwinEnabled:  true,
	}
	b, err := newBackend(context.Background(), runtimeConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	components := newComponents(runtimeConfig, b, logger)
	want := []string{"openssh", "pageant", "cygwin"}
	if len(components) != len(want) {
		t.Fatalf("components=%d, want %d", len(components), len(want))
	}
	for i, name := range want {
		if components[i].Name() != name {
			t.Fatalf("component[%d]=%q, want %q", i, components[i].Name(), name)
		}
	}
}

func TestEmbeddedAuditRecordsOnlyMetadata(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := logging.NewAuditLogger(t.TempDir(), true, nil)
	defer log.Close()
	b, err := newBackend(ctx, config.RuntimeConfig{BackendType: config.BackendEmbedded, AuditLog: true}, log)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Add(agent.AddedKey{PrivateKey: priv, Comment: "omit-key-comment"}); err != nil {
		t.Fatal(err)
	}
	client := backend.WithCaller(b, backend.CallerInfo{
		Transport: "OpenSSH Pipe", PIDSource: backend.PIDSourceOpenSSHPipeOS,
		PID: 42, ProcessName: "ssh-keygen.exe", ExecutablePath: `C:\omit-path\ssh-keygen.exe`,
	})
	body := ssh.Marshal(struct{ Namespace, Reserved, Hash, Digest string }{
		"omit-namespace", "", "sha512", "omit-signing-data",
	})
	if _, err := client.Sign(key, append([]byte("SSHSIG"), body...)); err != nil {
		t.Fatal(err)
	}
	auth := ssh.Marshal(struct {
		SessionID                 string
		Message                   byte
		Username, Service, Method string
		HasSignature              bool
		Algorithm                 string
		PublicKey                 []byte
	}{
		"omit-session", 50, "omit-username", "ssh-connection", "publickey", true, key.Type(), key.Marshal(),
	})
	if _, err := client.Sign(key, auth); err != nil {
		t.Fatal(err)
	}
	if err := b.Lock([]byte("omit-passphrase")); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Sign(key, nil); err == nil {
		t.Fatal("expected locked key error")
	}
	if err := b.Unlock([]byte("omit-passphrase")); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Sign(&agent.Key{Format: "omit-client-format", Blob: []byte("omit-blob")}, nil); err == nil {
		t.Fatal("expected missing key error")
	}
	cancel()
	if _, err := client.Sign(key, nil); err == nil {
		t.Fatal("expected cancellation")
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("omit-")) {
		t.Fatal("private or untrusted text reached audit.jsonl")
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	want := []backend.AuditOutcome{backend.AuditAutoAllowed, backend.AuditAutoAllowed, backend.AuditLocked, backend.AuditKeyNotFound, backend.AuditCanceled}
	if len(lines) != len(want) {
		t.Fatalf("got %d audit records, want %d", len(lines), len(want))
	}
	for i, line := range lines {
		var event backend.AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event.Outcome != want[i] || event.CallerProcess != "ssh-keygen.exe" || event.CallerPID != 42 {
			t.Fatalf("incorrect outcome or caller for record %d", i)
		}
		if i == 0 && (event.Fingerprint != ssh.FingerprintSHA256(key) || event.ActionCategory != "other" || event.ActionKind != backend.ActionSSHSig) {
			t.Fatal("missing key fingerprint or action metadata")
		}
		if i == 1 && (event.ActionKind != backend.ActionSSHAuth || event.ActionCategory != "") {
			t.Fatal("missing or misclassified SSH authentication")
		}
	}
}

func TestWindowsOpenSSHBackendDoesNotOwnOpenSSHPipe(t *testing.T) {
	runtimeConfig := config.RuntimeConfig{
		BackendType:     config.BackendWindowsOpenSSH,
		BackendPipePath: `\\.\pipe\test-agent`,
		ConnectTimeout:  time.Second,
		PageantEnabled:  true,
	}
	b, err := newBackend(context.Background(), runtimeConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	components := newComponents(runtimeConfig, b, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if len(components) != 1 || components[0].Name() != "pageant" {
		t.Fatalf("unexpected components: %#v", components)
	}
}
