package embedded

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func newBackend(t *testing.T) *Backend {
	t.Helper()
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newKey(t *testing.T) (ssh.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return sshPublic, private
}

func TestAddListSignRemoveAndRemoveAll(t *testing.T) {
	b := newBackend(t)
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, Comment: "first"}); err != nil {
		t.Fatal(err)
	}
	keys, err := b.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
	if keys[0].Comment != "first" {
		t.Fatalf("comment=%q", keys[0].Comment)
	}
	message := []byte("embedded backend signing test")
	signature, err := b.Sign(public, message)
	if err != nil {
		t.Fatal(err)
	}
	if err := public.Verify(message, signature); err != nil {
		t.Fatalf("verify signature: %v", err)
	}
	if err := b.Remove(public); err != nil {
		t.Fatal(err)
	}
	keys, err = b.List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("after remove keys=%d err=%v", len(keys), err)
	}
	if err := b.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	if err := b.RemoveAll(); err != nil {
		t.Fatal(err)
	}
	keys, err = b.List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("after remove all keys=%d err=%v", len(keys), err)
	}
}

func TestLockAndUnlock(t *testing.T) {
	b := newBackend(t)
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	passphrase := []byte("test passphrase")
	if err := b.Lock(passphrase); err != nil {
		t.Fatal(err)
	}
	keys, err := b.List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("locked list keys=%d err=%v", len(keys), err)
	}
	if _, err := b.Sign(public, []byte("message")); err == nil {
		t.Fatal("expected signing to fail while locked")
	}
	if err := b.Unlock([]byte("wrong")); err == nil {
		t.Fatal("expected incorrect passphrase to fail")
	}
	if err := b.Unlock(passphrase); err != nil {
		t.Fatal(err)
	}
	keys, err = b.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("unlocked list keys=%d err=%v", len(keys), err)
	}
}

func TestRSASHA2SignatureFlags(t *testing.T) {
	b := newBackend(t)
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ssh.NewPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	message := []byte("rsa sha2 signing test")
	for _, test := range []struct {
		flags agent.SignatureFlags
		algo  string
	}{
		{flags: agent.SignatureFlagRsaSha256, algo: ssh.KeyAlgoRSASHA256},
		{flags: agent.SignatureFlagRsaSha512, algo: ssh.KeyAlgoRSASHA512},
	} {
		signature, err := b.SignWithFlags(public, message, test.flags)
		if err != nil {
			t.Fatal(err)
		}
		if signature.Format != test.algo {
			t.Fatalf("signature format=%q, want %q", signature.Format, test.algo)
		}
		if err := public.Verify(message, signature); err != nil {
			t.Fatalf("verify %s signature: %v", test.algo, err)
		}
	}
}

func TestLifetimeExpiry(t *testing.T) {
	b := newBackend(t)
	_, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, LifetimeSecs: 1}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		keys, err := b.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("key did not expire")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestConfirmBeforeUseIsRejected(t *testing.T) {
	b := newBackend(t)
	_, private := newKey(t)
	err := b.Add(agent.AddedKey{PrivateKey: private, ConfirmBeforeUse: true})
	if !errors.Is(err, ErrConfirmBeforeUseUnsupported) {
		t.Fatalf("err=%v", err)
	}
	keys, listErr := b.List()
	if listErr != nil || len(keys) != 0 {
		t.Fatalf("rejected key was retained: keys=%d err=%v", len(keys), listErr)
	}
}

func TestUnsupportedConstraintExtensionsRejected(t *testing.T) {
	b := newBackend(t)
	_, private := newKey(t)
	err := b.Add(agent.AddedKey{
		PrivateKey: private,
		Comment:    "constrained",
		ConstraintExtensions: []agent.ConstraintExtension{
			{ExtensionName: "restrict-destination-v00@openssh.com", ExtensionDetails: []byte("host")},
		},
	})
	if !errors.Is(err, ErrUnsupportedConstraint) {
		t.Fatalf("err=%v", err)
	}
	keys, listErr := b.List()
	if listErr != nil || len(keys) != 0 {
		t.Fatalf("rejected constrained key was retained: keys=%d err=%v", len(keys), listErr)
	}
}

func TestBackendsDoNotShareKeys(t *testing.T) {
	first := newBackend(t)
	_, private := newKey(t)
	if err := first.Add(agent.AddedKey{PrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	second := newBackend(t)
	keys, err := second.List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("new backend keys=%d err=%v", len(keys), err)
	}
}

func TestConfirmBeforeUseAllowAndDeny(t *testing.T) {
	var allow atomic.Bool
	var lastReq backend.ConfirmRequest
	var calls atomic.Int32
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, req backend.ConfirmRequest) (bool, error) {
			calls.Add(1)
			lastReq = req
			return allow.Load(), nil
		}),
		ConfirmTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{
		PrivateKey:       private,
		Comment:          "work-key",
		ConfirmBeforeUse: true,
	}); err != nil {
		t.Fatal(err)
	}

	caller := backend.CallerInfo{Transport: "OpenSSH Pipe", PID: 9001, ProcessName: "ssh.exe"}
	bound := b.WithCaller(caller)

	allow.Store(false)
	if _, err := bound.SignWithFlags(public, []byte("payload"), 0); !errors.Is(err, ErrConfirmDenied) {
		t.Fatalf("expected ErrConfirmDenied, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1", calls.Load())
	}
	if lastReq.Caller.PID != 9001 || lastReq.Key == nil || lastReq.Key.Comment != "work-key" {
		t.Fatalf("unexpected confirm request: %+v", lastReq)
	}

	allow.Store(true)
	sig, err := bound.SignWithFlags(public, []byte("payload"), 0)
	if err != nil {
		t.Fatalf("expected allowed signature, got %v", err)
	}
	if err := public.Verify([]byte("payload"), sig); err != nil {
		t.Fatalf("verify signature: %v", err)
	}
}

func TestAlwaysConfirmAndLockedSkipsPrompt(t *testing.T) {
	var calls atomic.Int32
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, _ backend.ConfirmRequest) (bool, error) {
			calls.Add(1)
			return true, nil
		}),
		AlwaysConfirm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, Comment: "plain"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Sign(public, []byte("msg")); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 confirmation call for always_confirm, got %d", calls.Load())
	}

	if err := b.Lock([]byte("secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Sign(public, []byte("msg")); err == nil {
		t.Fatal("expected error while locked")
	}
	if calls.Load() != 1 {
		t.Fatalf("locked agent should not invoke confirmer, calls=%d", calls.Load())
	}
}

func TestDefaultLifetimeAndMetadata(t *testing.T) {
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, _ backend.ConfirmRequest) (bool, error) {
			return true, nil
		}),
		DefaultLifetime: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, private := newKey(t)
	if err := b.Add(agent.AddedKey{
		PrivateKey:       private,
		Comment:          "ephemeral",
		ConfirmBeforeUse: true,
	}); err != nil {
		t.Fatal(err)
	}
	meta, err := b.ListMetadata()
	if err != nil || len(meta) != 1 {
		t.Fatalf("meta=%d err=%v", len(meta), err)
	}
	if !meta[0].ConfirmBeforeUse || meta[0].ExpiresAt.IsZero() {
		t.Fatalf("unexpected metadata: %+v", meta[0])
	}
	if err := b.Remove(meta[0].Key); err != nil {
		t.Fatal(err)
	}
	meta, err = b.ListMetadata()
	if err != nil || len(meta) != 0 {
		t.Fatalf("expected empty metadata after remove, got %d err=%v", len(meta), err)
	}
}

func TestExpiredKeyNeverPromptsOrSignsWithCustomClock(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var prompts atomic.Int32
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, _ backend.ConfirmRequest) (bool, error) {
			prompts.Add(1)
			return true, nil
		}),
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{
		PrivateKey:       private,
		Comment:          "short-lived",
		LifetimeSecs:     3600, // far in future for real time.Now()
		ConfirmBeforeUse: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Advance virtual clock past expiry before real wall-clock expires keyring.
	mu.Lock()
	now = now.Add(3600 * time.Second)
	mu.Unlock()

	if _, err := b.SignWithFlags(public, []byte("msg"), 0); err == nil {
		t.Fatal("expected expired key signing to fail")
	}
	// Repeat sign attempt: must still fail and must NOT bypass confirm!
	if _, err := b.SignWithFlags(public, []byte("msg"), 0); err == nil {
		t.Fatal("expected second sign attempt on expired key to fail")
	}
	if prompts.Load() != 0 {
		t.Fatalf("expired key should never invoke confirmer, prompts=%d", prompts.Load())
	}
	keys, err := b.List()
	if err != nil || len(keys) != 0 {
		t.Fatalf("expected expired key to be pruned from List(), got %d err=%v", len(keys), err)
	}
}

func TestSignersEnforceConfirmationAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	var allow atomic.Bool
	var prompts atomic.Int32
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, _ backend.ConfirmRequest) (bool, error) {
			prompts.Add(1)
			return allow.Load(), nil
		}),
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, private := newKey(t)
	if err := b.Add(agent.AddedKey{
		PrivateKey:       private,
		Comment:          "signer-test",
		LifetimeSecs:     60,
		ConfirmBeforeUse: true,
	}); err != nil {
		t.Fatal(err)
	}

	signers, err := b.WithCaller(backend.CallerInfo{
		Transport: "OpenSSH Pipe",
		PID:       77,
		PIDSource: backend.PIDSourceOpenSSHPipeOS,
	}).Signers()
	if err != nil || len(signers) != 1 {
		t.Fatalf("signers=%d err=%v", len(signers), err)
	}

	allow.Store(false)
	if _, err := signers[0].Sign(rand.Reader, []byte("hello")); !errors.Is(err, ErrConfirmDenied) {
		t.Fatalf("expected ErrConfirmDenied via Signers(), got %v", err)
	}
	allow.Store(true)
	if _, err := signers[0].Sign(rand.Reader, []byte("hello")); err != nil {
		t.Fatalf("expected allowed signature via Signers(), got %v", err)
	}
	if prompts.Load() != 2 {
		t.Fatalf("expected 2 confirmation calls, got %d", prompts.Load())
	}

	// Advance past expiry: retained signer must fail without prompting.
	clockMu.Lock()
	now = now.Add(60 * time.Second)
	clockMu.Unlock()
	if _, err := signers[0].Sign(rand.Reader, []byte("after-expiry")); err == nil {
		t.Fatal("expected expired retained signer to fail")
	}
	if prompts.Load() != 2 {
		t.Fatalf("expired retained signer should not prompt, prompts=%d", prompts.Load())
	}
}

func TestConfirmationRespectsLifecycleCancelAndRemoveNil(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	b, err := NewWithOptions(Options{
		Context: ctx,
		Confirmer: backend.ConfirmerFunc(func(c context.Context, _ backend.ConfirmRequest) (bool, error) {
			close(started)
			<-c.Done()
			return false, c.Err()
		}),
		ConfirmTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(nil); err == nil {
		t.Fatal("expected Remove(nil) to return error without panicking")
	}

	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, ConfirmBeforeUse: true}); err != nil {
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, signErr := b.Sign(public, []byte("data"))
		errCh <- signErr
	}()
	<-started
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("confirmation did not unblock on lifecycle cancel")
	}
}

func TestConcurrentAddSignAndListMetadata(t *testing.T) {
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, _ backend.ConfirmRequest) (bool, error) {
			return false, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				b.UpdatePolicy(backend.PolicyConfig{
					AlwaysConfirm:   j%2 == 0,
					ConfirmTimeout:  time.Duration(10+j) * time.Second,
					DefaultLifetime: time.Duration(j) * time.Minute,
				})
				_ = b.Add(agent.AddedKey{PrivateKey: private, ConfirmBeforeUse: true})
				_, _ = b.ListMetadata()
				if sig, err := b.Sign(public, []byte("concurrent")); err == nil && sig != nil {
					t.Errorf("confirm-protected key signed without approval")
				}
			}
		}()
	}
	wg.Wait()
}

func TestLateApprovalAfterTimeoutIsRejected(t *testing.T) {
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(ctx context.Context, _ backend.ConfirmRequest) (bool, error) {
			<-ctx.Done()
			// Simulate a buggy/late UI returning allowed=true after deadline expiry.
			return true, nil
		}),
		ConfirmTimeout: 25 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, ConfirmBeforeUse: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Sign(public, []byte("late")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded for late approval, got %v", err)
	}
}

func TestLockUnlockInvalidatesOutstandingConfirmation(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(ctx context.Context, _ backend.ConfirmRequest) (bool, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			// Even if the UI raced and returned allowed=true, it must be rejected.
			return true, nil
		}),
		ConfirmTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, ConfirmBeforeUse: true}); err != nil {
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, signErr := b.Sign(public, []byte("data"))
		errCh <- signErr
	}()
	<-started

	// Locking must immediately cancel the active confirmation prompt.
	if err := b.Lock([]byte("pw")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(1 * time.Second):
		t.Fatal("Lock() did not immediately cancel the active confirmation prompt")
	}
	if err := b.Unlock([]byte("pw")); err != nil {
		t.Fatal(err)
	}

	if err := <-errCh; err == nil {
		t.Fatal("expected confirmation predating Lock/Unlock to be invalidated")
	}
}

func TestUpdatePolicyAppliesLive(t *testing.T) {
	var prompts atomic.Int32
	var lastTimeout time.Duration
	b, err := NewWithOptions(Options{
		Confirmer: backend.ConfirmerFunc(func(_ context.Context, req backend.ConfirmRequest) (bool, error) {
			prompts.Add(1)
			lastTimeout = req.Timeout
			return true, nil
		}),
		AlwaysConfirm:  false,
		ConfirmTimeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: private, Comment: "live-key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Sign(public, []byte("before")); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 0 {
		t.Fatalf("expected 0 prompts before policy update, got %d", prompts.Load())
	}

	b.UpdatePolicy(backend.PolicyConfig{
		AlwaysConfirm:   true,
		ConfirmTimeout:  15 * time.Second,
		DefaultLifetime: 5 * time.Minute,
	})
	if _, err := b.Sign(public, []byte("after")); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 {
		t.Fatalf("expected 1 prompt after live UpdatePolicy, got %d", prompts.Load())
	}
	if lastTimeout <= 0 || lastTimeout > 15*time.Second {
		t.Fatalf("timeout = %s, want (0, 15s]", lastTimeout)
	}

	// DefaultLifetime applies to newly added keys without altering existing keys' ExpiresAt.
	pubNew, privNew := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: privNew, Comment: "new-key", ConfirmBeforeUse: true}); err != nil {
		t.Fatal(err)
	}
	metas, err := b.ListMetadata()
	if err != nil || len(metas) != 2 {
		t.Fatalf("metas=%d err=%v", len(metas), err)
	}
	for _, m := range metas {
		switch m.Comment {
		case "live-key":
			if !m.ExpiresAt.IsZero() {
				t.Fatalf("existing key should not gain an expiration: %v", m.ExpiresAt)
			}
		case "new-key":
			if m.ExpiresAt.IsZero() {
				t.Fatal("newly added key should inherit updated DefaultLifetime")
			}
		}
	}

	// Disabling AlwaysConfirm and clearing DefaultLifetime must not weaken per-key ConfirmBeforeUse.
	b.UpdatePolicy(backend.PolicyConfig{
		AlwaysConfirm:   false,
		ConfirmTimeout:  20 * time.Second,
		DefaultLifetime: 0,
	})
	if _, err := b.Sign(public, []byte("plain-after-off")); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 {
		t.Fatalf("plain key should not prompt after AlwaysConfirm=false, prompts=%d", prompts.Load())
	}
	if _, err := b.Sign(pubNew, []byte("confirm-key-after-off")); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 2 {
		t.Fatalf("per-key ConfirmBeforeUse must still prompt after AlwaysConfirm=false, prompts=%d", prompts.Load())
	}

	// Key added after clearing DefaultLifetime has no expiration.
	_, privNoTTL := newKey(t)
	if err := b.Add(agent.AddedKey{PrivateKey: privNoTTL, Comment: "no-ttl"}); err != nil {
		t.Fatal(err)
	}
	metas, err = b.ListMetadata()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range metas {
		if m.Comment == "no-ttl" && !m.ExpiresAt.IsZero() {
			t.Fatalf("expected zero ExpiresAt after clearing DefaultLifetime, got %v", m.ExpiresAt)
		}
		if m.Comment == "new-key" && !m.ConfirmBeforeUse {
			t.Fatal("expected per-key ConfirmBeforeUse metadata to remain true")
		}
	}
}

func TestUpdatePolicyQueuedConfirmTimeout(t *testing.T) {
	for _, tc := range []struct {
		name             string
		newTimeout, want time.Duration
	}{
		{"shorten", 5 * time.Second, 5 * time.Second},
		{"do not extend original deadline", time.Minute, 8 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var shown time.Duration
				b, err := NewWithOptions(Options{
					Confirmer: backend.ConfirmerFunc(func(ctx context.Context, req backend.ConfirmRequest) (bool, error) {
						shown = req.Timeout
						if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != tc.want {
							t.Errorf("prompt deadline in %s, want %s", time.Until(deadline), tc.want)
						}
						return true, nil
					}),
					ConfirmTimeout: 10 * time.Second,
				})
				if err != nil {
					t.Fatal(err)
				}
				public, private := newKey(t)
				if err := b.Add(agent.AddedKey{PrivateKey: private, ConfirmBeforeUse: true}); err != nil {
					t.Fatal(err)
				}

				// Hold the confirmation slot until the request is waiting with its original deadline.
				b.confirmSem <- struct{}{}
				done := make(chan error, 1)
				go func() {
					_, err := b.Sign(public, []byte("queued"))
					done <- err
				}()
				synctest.Wait()
				time.Sleep(2 * time.Second)
				b.UpdatePolicy(backend.PolicyConfig{ConfirmTimeout: tc.newTimeout})
				<-b.confirmSem
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if shown != tc.want {
					t.Fatalf("prompt timeout = %s, want %s", shown, tc.want)
				}
			})
		})
	}
}

func TestAuditAfterLivePolicyChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b *Backend
		var events []backend.AuditEvent
		auditor := backend.AuditorFunc(func(e backend.AuditEvent) {
			if !b.mu.TryLock() {
				t.Fatal("audit write held the keyring lock")
			}
			b.mu.Unlock()
			if len(b.confirmSem) != 0 {
				t.Fatal("audit write held the confirmation slot")
			}
			events = append(events, e)
		})
		var err error
		b, err = NewWithOptions(Options{
			AuditLog: true,
			Auditor:  auditor,
			Confirmer: backend.ConfirmerFunc(func(context.Context, backend.ConfirmRequest) (bool, error) {
				time.Sleep(25 * time.Millisecond)
				return true, nil
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		pub, priv := newKey(t)
		if err := b.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Sign(pub, nil); err != nil {
			t.Fatal(err)
		}
		b.UpdatePolicy(backend.PolicyConfig{AlwaysConfirm: true, ConfirmTimeout: time.Second})
		if _, err := b.Sign(pub, nil); err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 || events[0].Outcome != backend.AuditAutoAllowed || events[0].ConfirmRequired ||
			events[1].Outcome != backend.AuditAllowed || !events[1].ConfirmRequired || events[1].ConfirmDurationMs != 25 {
			t.Fatal("audit events do not reflect the running policy")
		}
	})
}

func TestAuditLoggingDisabledAndOutcomes(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	var evMu sync.Mutex
	var events []backend.AuditEvent
	var mode atomic.Int32 // 0=deny, 1=allow, 2=timeout

	confirmer := backend.ConfirmerFunc(func(_ context.Context, _ backend.ConfirmRequest) (bool, error) {
		switch mode.Load() {
		case 1:
			return true, nil
		case 2:
			return false, context.DeadlineExceeded
		default:
			return false, nil
		}
	})
	auditor := backend.AuditorFunc(func(e backend.AuditEvent) {
		evMu.Lock()
		events = append(events, e)
		evMu.Unlock()
	})
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	caller := backend.CallerInfo{
		Transport:        "OpenSSH Pipe",
		PID:              555,
		PIDSource:        backend.PIDSourceOpenSSHPipeOS,
		ProcessName:      "ssh.exe",
		AncestryVerified: true,
		Parents:          []backend.ProcessInfo{{PID: 100, Name: "claude.exe"}},
	}

	// Audit disabled: no events recorded.
	disabled, err := NewWithOptions(Options{
		Confirmer: confirmer,
		Auditor:   auditor,
		AuditLog:  false,
		Now:       nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	pubDisabled, privDisabled := newKey(t)
	if err := disabled.Add(agent.AddedKey{PrivateKey: privDisabled, ConfirmBeforeUse: true}); err != nil {
		t.Fatal(err)
	}
	mode.Store(0)
	_, _ = disabled.WithCaller(caller).Sign(pubDisabled, []byte("msg"))
	evMu.Lock()
	if len(events) != 0 {
		t.Fatalf("expected 0 audit events while disabled, got %d", len(events))
	}
	evMu.Unlock()

	// Audit enabled: record denied, timeout, allowed, and expired outcomes with verified lineage.
	b, err := NewWithOptions(Options{
		Confirmer:      confirmer,
		Auditor:        auditor,
		AuditLog:       true,
		ConfirmTimeout: 30 * time.Second,
		Now:            nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	if err := b.Add(agent.AddedKey{
		PrivateKey:       private,
		Comment:          "sensitive-filename-key",
		LifetimeSecs:     60,
		ConfirmBeforeUse: true,
	}); err != nil {
		t.Fatal(err)
	}
	bound := b.WithCaller(caller)

	mode.Store(0)
	_, _ = bound.Sign(public, []byte("msg-denied"))
	mode.Store(2)
	_, _ = bound.Sign(public, []byte("msg-timeout"))
	mode.Store(1)
	if _, err := bound.Sign(public, []byte("msg-allowed")); err != nil {
		t.Fatal(err)
	}

	// Advance clock past TTL: expired key must audit as AuditExpired (not key_not_found).
	clockMu.Lock()
	now = now.Add(60 * time.Second)
	clockMu.Unlock()
	if _, err := bound.Sign(public, []byte("msg-expired")); err == nil {
		t.Fatal("expected expired key signing to fail")
	}

	evMu.Lock()
	defer evMu.Unlock()
	if len(events) != 4 {
		t.Fatalf("expected 4 audit events, got %d: %+v", len(events), events)
	}
	wantOutcomes := []backend.AuditOutcome{
		backend.AuditDenied,
		backend.AuditTimeout,
		backend.AuditAllowed,
		backend.AuditExpired,
	}
	for i, want := range wantOutcomes {
		if events[i].Outcome != want {
			t.Fatalf("event[%d].Outcome = %q, want %q", i, events[i].Outcome, want)
		}
	}
	if events[2].CallerPIDSource != backend.PIDSourceOpenSSHPipeOS || !events[2].CallerAncestryVerified || len(events[2].CallerParents) != 1 || events[2].CallerParents[0].Name != "claude.exe" {
		t.Fatalf("unexpected audit metadata: %+v", events[2])
	}
}
