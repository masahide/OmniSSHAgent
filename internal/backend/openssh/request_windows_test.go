//go:build windows

package openssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh/agent"
)

func TestBlockedIOTimeoutAndRecovery(t *testing.T) {
	for _, stage := range []string{"read", "write"} {
		t.Run(stage, func(t *testing.T) {
			peer, client := net.Pipe()
			defer peer.Close()
			defer client.Close()
			calls := 0
			c := NewWithDialer("test", time.Second, func(context.Context, string) (io.ReadWriteCloser, error) {
				calls++
				if calls == 1 {
					return client, nil
				}
				server, next := net.Pipe()
				go func() { defer server.Close(); _ = agent.ServeAgent(agent.NewKeyring(), server) }()
				return next, nil
			})
			c.requestTimeout = 100 * time.Millisecond
			finished := make(chan error, 1)
			go func() { _, err := c.List(); finished <- err }()
			if stage == "read" {
				_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
				if _, err := io.CopyN(io.Discard, peer, 5); err != nil {
					t.Fatal("list request not received")
				}
			}
			select {
			case err := <-finished:
				if !backend.IsKind(err, backend.ErrorTimeout) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expected request timeout, got %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("stalled request never returned")
			}
			c.requestTimeout = defaultRequestTimeout
			if _, err := c.List(); err != nil {
				t.Fatal("subsequent request did not recover")
			}
		})
	}
}

func TestCancelAfterConnectIsScopedToCaller(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	c := NewWithDialer("test", 10*time.Millisecond, func(context.Context, string) (io.ReadWriteCloser, error) {
		return client, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scoped := backend.WithContext(c, ctx)
	done := make(chan error, 1)
	go func() { _, err := scoped.List(); done <- err }()
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.CopyN(io.Discard, server, 5); err != nil {
		t.Fatal("request not received")
	}
	select {
	case <-done:
		t.Fatal("a slow interactive response was limited to the dial timeout")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not interrupt the in-flight request")
	}
	if c.ctx.Err() != nil {
		t.Error("parent canceled")
	}
	if _, err := scoped.List(); !errors.Is(err, context.Canceled) {
		t.Error("closed scope accepted a request")
	}
}

func TestReturnedSignerUsesFreshRequestAndObservesCancellation(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("test key creation failed")
	}
	defer clear(key)
	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
		t.Fatal("test key add failed")
	}
	n := 0
	client := NewWithDialer("test", time.Second, func(context.Context, string) (io.ReadWriteCloser, error) {
		n++
		s, p := net.Pipe()
		go func() { defer s.Close(); _ = agent.ServeAgent(ring, s) }()
		return p, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signers, err := client.WithContext(ctx).Signers()
	if err != nil || len(signers) != 1 {
		t.Fatal("failed to list signers")
	}
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		t.Fatal("failed to generate test data")
	}
	sig, err := signers[0].Sign(rand.Reader, data)
	if err != nil || sig == nil || signers[0].PublicKey().Verify(data, sig) != nil {
		t.Fatal("returned signer failed")
	}
	cancel()
	if _, err := signers[0].Sign(rand.Reader, data); !errors.Is(err, context.Canceled) || n != 2 {
		t.Fatal("canceled signer attempted another request")
	}
}
