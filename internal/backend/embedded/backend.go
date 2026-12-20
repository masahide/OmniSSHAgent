package embedded

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

var (
	ErrConfirmBeforeUseUnsupported = errors.New("embedded backend does not support confirm-before-use")
	ErrUnsupportedConstraint       = errors.New("embedded backend does not support unknown key constraint extensions")
	ErrConfirmDenied               = errors.New("signature request denied by user")
)

const defaultConfirmTimeout = 60 * time.Second

// Options configures confirmation and lifetime policies for the embedded backend.
type Options struct {
	Context         context.Context
	Confirmer       backend.Confirmer
	AlwaysConfirm   bool
	ConfirmTimeout  time.Duration
	DefaultLifetime time.Duration
	Now             func() time.Time
}

type keyRecord struct {
	pub              ssh.PublicKey
	keyBlob          []byte
	fingerprint      string
	comment          string
	confirmBeforeUse bool
	expiresAt        time.Time
	generation       uint64
}

// Backend is an ephemeral, in-process SSH agent backend. Keys are retained
// only by this instance and are never persisted by this package.
type Backend struct {
	keyring agent.ExtendedAgent

	lifecycleCtx    context.Context
	confirmer       backend.Confirmer
	alwaysConfirm   bool
	confirmTimeout  time.Duration
	defaultLifetime time.Duration
	now             func() time.Time

	mu                 sync.Mutex
	locked             bool
	lockEpoch          uint64
	activePromptCancel context.CancelFunc
	nextGen            uint64
	meta               map[string]keyRecord
	confirmSem         chan struct{}
}

var (
	_ backend.Backend            = (*Backend)(nil)
	_ backend.CallerAwareBackend = (*Backend)(nil)
	_ backend.MetadataLister     = (*Backend)(nil)
)

func New() (*Backend, error) {
	return NewWithOptions(Options{})
}

func NewWithOptions(opts Options) (*Backend, error) {
	keyring := agent.NewKeyring()
	extended, ok := keyring.(agent.ExtendedAgent)
	if !ok {
		return nil, fmt.Errorf("embedded keyring does not implement agent.ExtendedAgent")
	}
	confirmTimeout := opts.ConfirmTimeout
	if confirmTimeout <= 0 {
		confirmTimeout = defaultConfirmTimeout
	}
	defaultLifetime := opts.DefaultLifetime
	if defaultLifetime < 0 {
		defaultLifetime = 0
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	baseCtx := opts.Context
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return &Backend{
		keyring:         extended,
		lifecycleCtx:    baseCtx,
		confirmer:       opts.Confirmer,
		alwaysConfirm:   opts.AlwaysConfirm,
		confirmTimeout:  confirmTimeout,
		defaultLifetime: defaultLifetime,
		now:             nowFn,
		meta:            make(map[string]keyRecord),
		confirmSem:      make(chan struct{}, 1),
	}, nil
}

// WithCaller returns a Backend view that attaches caller metadata to signing requests.
func (b *Backend) WithCaller(caller backend.CallerInfo) backend.Backend {
	return &callerBoundBackend{
		Backend: b,
		caller:  caller,
	}
}

// Add stores key in memory, enforcing lifetime defaults and recording
// confirm-before-use metadata. ConfirmBeforeUse without a configured Confirmer
// is rejected rather than silently weakening security semantics.
func (b *Backend) Add(key agent.AddedKey) error {
	if len(key.ConstraintExtensions) > 0 {
		return ErrUnsupportedConstraint
	}
	if key.ConfirmBeforeUse && b.confirmer == nil {
		return ErrConfirmBeforeUseUnsupported
	}
	pub, err := publicKeyFromAdded(key)
	if err != nil {
		return err
	}

	added := key
	confirmRequired := added.ConfirmBeforeUse
	// x/crypto's keyring ignores ConfirmBeforeUse; we enforce it ourselves.
	added.ConfirmBeforeUse = false

	b.mu.Lock()
	defer b.mu.Unlock()

	if added.LifetimeSecs == 0 && b.defaultLifetime > 0 {
		secs := uint64(math.Ceil(b.defaultLifetime.Seconds()))
		if secs > math.MaxUint32 {
			secs = math.MaxUint32
		}
		if secs > 0 {
			added.LifetimeSecs = uint32(secs)
		}
	}

	now := b.now()
	b.pruneExpiredLocked(now)
	if err := b.keyring.Add(added); err != nil {
		return err
	}

	blob := pub.Marshal()
	var expiresAt time.Time
	if added.LifetimeSecs > 0 {
		expiresAt = now.Add(time.Duration(added.LifetimeSecs) * time.Second)
	}
	b.nextGen++
	b.meta[string(blob)] = keyRecord{
		pub:              pub,
		keyBlob:          append([]byte(nil), blob...),
		fingerprint:      ssh.FingerprintSHA256(pub),
		comment:          added.Comment,
		confirmBeforeUse: confirmRequired,
		expiresAt:        expiresAt,
		generation:       b.nextGen,
	}
	return nil
}

func (b *Backend) List() ([]*agent.Key, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.listActiveLocked(b.now())
}

func (b *Backend) ListMetadata() ([]backend.KeyMetadata, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	keys, err := b.listActiveLocked(b.now())
	if err != nil {
		return nil, err
	}
	out := make([]backend.KeyMetadata, 0, len(keys))
	for _, k := range keys {
		blob := k.Marshal()
		rec, ok := b.meta[string(blob)]
		item := backend.KeyMetadata{
			Key:              k,
			KeyBlob:          blob,
			Fingerprint:      ssh.FingerprintSHA256(k),
			Comment:          k.Comment,
			ConfirmBeforeUse: b.alwaysConfirm,
		}
		if ok {
			item.ConfirmBeforeUse = rec.confirmBeforeUse || b.alwaysConfirm
			item.ExpiresAt = rec.expiresAt
		}
		out = append(out, item)
	}
	return out, nil
}

func (b *Backend) Remove(key ssh.PublicKey) error {
	if key == nil {
		return errors.New("agent: public key is nil")
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.keyring.Remove(key); err != nil {
		return err
	}
	delete(b.meta, string(key.Marshal()))
	return nil
}

func (b *Backend) RemoveAll() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.keyring.RemoveAll(); err != nil {
		return err
	}
	clear(b.meta)
	return nil
}

func (b *Backend) Lock(passphrase []byte) error {
	b.mu.Lock()
	if err := b.keyring.Lock(passphrase); err != nil {
		b.mu.Unlock()
		return err
	}
	b.locked = true
	b.lockEpoch++
	cancelPrompt := b.activePromptCancel
	b.activePromptCancel = nil
	b.mu.Unlock()

	if cancelPrompt != nil {
		cancelPrompt()
	}
	return nil
}

func (b *Backend) Unlock(passphrase []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.keyring.Unlock(passphrase); err != nil {
		return err
	}
	b.locked = false
	b.pruneExpiredLocked(b.now())
	return nil
}

func (b *Backend) Extension(extensionType string, contents []byte) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.keyring.Extension(extensionType, contents)
}

func (b *Backend) Signers() ([]ssh.Signer, error) {
	return b.signersWithCaller(backend.CallerInfo{})
}

func (b *Backend) signersWithCaller(caller backend.CallerInfo) ([]ssh.Signer, error) {
	keys, err := b.List()
	if err != nil {
		return nil, err
	}
	signers := make([]ssh.Signer, 0, len(keys))
	for _, k := range keys {
		signers = append(signers, &gatedSigner{
			backend: b,
			caller:  caller,
			pub:     k,
		})
	}
	return signers, nil
}

func (b *Backend) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return b.signWithCaller(key, data, 0, backend.CallerInfo{})
}

func (b *Backend) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	return b.signWithCaller(key, data, flags, backend.CallerInfo{})
}

func (b *Backend) signWithCaller(key ssh.PublicKey, data []byte, flags agent.SignatureFlags, caller backend.CallerInfo) (*ssh.Signature, error) {
	if key == nil {
		return nil, errors.New("agent: public key is nil")
	}
	if err := b.lifecycleCtx.Err(); err != nil {
		return nil, fmt.Errorf("agent shutting down: %w", err)
	}

	b.mu.Lock()
	if b.locked {
		b.mu.Unlock()
		return nil, errors.New("agent: locked")
	}

	now := b.now()
	wantedBlob := key.Marshal()
	rec, hasMeta := b.meta[string(wantedBlob)]
	if hasMeta && isExpired(rec, now) {
		b.pruneExpiredLocked(now)
		b.mu.Unlock()
		return nil, errors.New("agent: key expired")
	}

	activeKey, err := b.findActiveKeyLocked(key, now)
	if err != nil {
		b.mu.Unlock()
		return nil, err
	}
	if activeKey == nil {
		b.mu.Unlock()
		return nil, errors.New("agent: key not found")
	}
	// Fail closed if a key exists in the keyring without policy metadata.
	if !hasMeta {
		b.mu.Unlock()
		return nil, errors.New("agent: key metadata missing")
	}

	needConfirm := b.alwaysConfirm || rec.confirmBeforeUse
	if !needConfirm {
		sig, signErr := b.signWithKeyringLocked(key, data, flags)
		b.mu.Unlock()
		return sig, signErr
	}

	expectedGen := rec.generation
	expectedLockEpoch := b.lockEpoch
	confirmTimeout := b.confirmTimeout
	b.mu.Unlock()

	if b.confirmer == nil {
		return nil, ErrConfirmDenied
	}

	// Start the overall deadline on request arrival so queued requests cannot
	// accumulate unbounded waits, and acquire the confirmation slot with ctx.
	ctx, cancel := context.WithTimeout(b.lifecycleCtx, confirmTimeout)
	defer cancel()

	select {
	case b.confirmSem <- struct{}{}:
		defer func() { <-b.confirmSem }()
	case <-ctx.Done():
		return nil, fmt.Errorf("signature confirmation failed: %w", ctx.Err())
	}

	// Re-validate state after waiting in queue before displaying the prompt,
	// and register a cancel hook so Lock() closes any visible dialog immediately.
	promptCtx, promptCancel := context.WithCancel(ctx)
	defer promptCancel()

	b.mu.Lock()
	if err := b.verifyKeyStateLocked(key, wantedBlob, expectedGen, expectedLockEpoch); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	remaining := time.Until(deadlineOrNow(promptCtx, b.now()))
	if remaining <= 0 {
		b.mu.Unlock()
		return nil, fmt.Errorf("signature confirmation failed: %w", context.DeadlineExceeded)
	}
	b.activePromptCancel = promptCancel
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.activePromptCancel = nil
		b.mu.Unlock()
	}()

	resolvedCaller := backend.ResolveCallerDetails(caller)
	req := backend.ConfirmRequest{
		Key:         activeKey,
		Fingerprint: ssh.FingerprintSHA256(activeKey),
		Caller:      resolvedCaller,
		Action:      backend.ParseSignData(data),
		Timeout:     remaining,
	}
	allowed, confirmErr := b.confirmer.Confirm(promptCtx, req)
	if err := promptCtx.Err(); err != nil {
		return nil, fmt.Errorf("signature confirmation failed: %w", err)
	}
	if confirmErr != nil {
		return nil, fmt.Errorf("signature confirmation failed: %w", confirmErr)
	}
	if !allowed {
		return nil, ErrConfirmDenied
	}

	// Re-acquire lock and verify lifecycle, lock epoch, key presence, expiry, and generation.
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.lifecycleCtx.Err(); err != nil {
		return nil, fmt.Errorf("agent shutting down: %w", err)
	}
	if err := promptCtx.Err(); err != nil {
		return nil, fmt.Errorf("signature confirmation failed: %w", err)
	}
	if err := b.verifyKeyStateLocked(key, wantedBlob, expectedGen, expectedLockEpoch); err != nil {
		return nil, err
	}
	return b.signWithKeyringLocked(key, data, flags)
}

func (b *Backend) verifyKeyStateLocked(key ssh.PublicKey, wantedBlob []byte, expectedGen, expectedLockEpoch uint64) error {
	if b.locked {
		return errors.New("agent: locked")
	}
	if b.lockEpoch != expectedLockEpoch {
		return errors.New("agent: invalidated by lock")
	}
	now := b.now()
	rec, hasMeta := b.meta[string(wantedBlob)]
	if hasMeta && isExpired(rec, now) {
		b.pruneExpiredLocked(now)
		return errors.New("agent: key expired")
	}
	activeKey, err := b.findActiveKeyLocked(key, now)
	if err != nil {
		return err
	}
	if activeKey == nil {
		return errors.New("agent: key not found")
	}
	if !hasMeta {
		return errors.New("agent: key metadata missing")
	}
	if expectedGen != 0 && rec.generation != expectedGen {
		return errors.New("agent: key changed during confirmation")
	}
	return nil
}

func deadlineOrNow(ctx context.Context, fallback time.Time) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return fallback
}

func (b *Backend) signWithKeyringLocked(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	if flags == 0 {
		return b.keyring.Sign(key, data)
	}
	return b.keyring.SignWithFlags(key, data, flags)
}

func (b *Backend) listActiveLocked(now time.Time) ([]*agent.Key, error) {
	b.pruneExpiredLocked(now)
	keys, err := b.keyring.List()
	if err != nil {
		return nil, err
	}
	active := make([]*agent.Key, 0, len(keys))
	for _, k := range keys {
		if rec, ok := b.meta[string(k.Marshal())]; ok && isExpired(rec, now) {
			continue
		}
		active = append(active, k)
	}
	return active, nil
}

func (b *Backend) findActiveKeyLocked(target ssh.PublicKey, now time.Time) (*agent.Key, error) {
	keys, err := b.listActiveLocked(now)
	if err != nil {
		return nil, err
	}
	wanted := target.Marshal()
	for _, k := range keys {
		if bytes.Equal(k.Marshal(), wanted) {
			return k, nil
		}
	}
	return nil, nil
}

// pruneExpiredLocked removes expired keys from both keyring and b.meta.
// If the agent is locked, records are retained in b.meta so expired keys never
// lose their expiry/confirmation metadata before removal succeeds.
func (b *Backend) pruneExpiredLocked(now time.Time) {
	if b.locked {
		return
	}
	for k, rec := range b.meta {
		if !isExpired(rec, now) {
			continue
		}
		if rec.pub != nil {
			_ = b.keyring.Remove(rec.pub)
		}
		if !b.keyPresentLocked(rec.keyBlob) {
			delete(b.meta, k)
		}
	}
}

func (b *Backend) keyPresentLocked(blob []byte) bool {
	keys, err := b.keyring.List()
	if err != nil {
		return true
	}
	for _, k := range keys {
		if bytes.Equal(k.Marshal(), blob) {
			return true
		}
	}
	return false
}

func isExpired(rec keyRecord, now time.Time) bool {
	return !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt)
}

func publicKeyFromAdded(key agent.AddedKey) (ssh.PublicKey, error) {
	if key.Certificate != nil {
		return key.Certificate, nil
	}
	signer, err := ssh.NewSignerFromKey(key.PrivateKey)
	if err != nil {
		return nil, err
	}
	return signer.PublicKey(), nil
}

type callerBoundBackend struct {
	*Backend
	caller backend.CallerInfo
}

func (c *callerBoundBackend) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return c.Backend.signWithCaller(key, data, 0, c.caller)
}

func (c *callerBoundBackend) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	return c.Backend.signWithCaller(key, data, flags, c.caller)
}

func (c *callerBoundBackend) Signers() ([]ssh.Signer, error) {
	return c.Backend.signersWithCaller(c.caller)
}

type gatedSigner struct {
	backend *Backend
	caller  backend.CallerInfo
	pub     ssh.PublicKey
}

var _ ssh.AlgorithmSigner = (*gatedSigner)(nil)

func (s *gatedSigner) PublicKey() ssh.PublicKey {
	return s.pub
}

func (s *gatedSigner) Sign(_ io.Reader, data []byte) (*ssh.Signature, error) {
	return s.backend.signWithCaller(s.pub, data, 0, s.caller)
}

func (s *gatedSigner) SignWithAlgorithm(_ io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	var flags agent.SignatureFlags
	switch algorithm {
	case "", s.pub.Type():
		flags = 0
	case ssh.KeyAlgoRSASHA256:
		flags = agent.SignatureFlagRsaSha256
	case ssh.KeyAlgoRSASHA512:
		flags = agent.SignatureFlagRsaSha512
	default:
		return nil, fmt.Errorf("agent: unsupported signature algorithm %q", algorithm)
	}
	return s.backend.signWithCaller(s.pub, data, flags, s.caller)
}
