package embedded

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// Options configures confirmation, lifetime, and audit policies for the embedded backend.
type Options struct {
	Context         context.Context
	Confirmer       backend.Confirmer
	Auditor         backend.Auditor
	AlwaysConfirm   bool
	ConfirmTimeout  time.Duration
	DefaultLifetime time.Duration
	AuditLog        bool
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
	auditor         backend.Auditor
	alwaysConfirm   bool
	confirmTimeout  time.Duration
	defaultLifetime time.Duration
	auditLog        bool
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
	_ backend.PolicyUpdater      = (*Backend)(nil)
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
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	baseCtx := opts.Context
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	b := &Backend{
		keyring:      extended,
		lifecycleCtx: baseCtx,
		confirmer:    opts.Confirmer,
		auditor:      opts.Auditor,
		auditLog:     opts.AuditLog,
		now:          nowFn,
		meta:         make(map[string]keyRecord),
		confirmSem:   make(chan struct{}, 1),
	}
	b.UpdatePolicy(backend.PolicyConfig{
		AlwaysConfirm:   opts.AlwaysConfirm,
		ConfirmTimeout:  opts.ConfirmTimeout,
		DefaultLifetime: opts.DefaultLifetime,
	})
	return b, nil
}

// UpdatePolicy applies confirmation and default lifetime settings immediately
// without restarting the agent or dropping loaded keys.
func (b *Backend) UpdatePolicy(p backend.PolicyConfig) {
	if p.ConfirmTimeout <= 0 {
		p.ConfirmTimeout = defaultConfirmTimeout
	}
	b.mu.Lock()
	b.alwaysConfirm = p.AlwaysConfirm
	b.confirmTimeout = p.ConfirmTimeout
	b.defaultLifetime = max(p.DefaultLifetime, 0)
	b.mu.Unlock()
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
	return backend.SignersFor(b)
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

	action := backend.ParseSignData(data)
	newAuditBase := func(c backend.CallerInfo) backend.AuditEvent {
		return backend.AuditEvent{
			KeyType:                key.Type(),
			Fingerprint:            ssh.FingerprintSHA256(key),
			ActionKind:             action.Kind,
			ActionCategory:         backend.ClassifySSHSigNamespace(action.Namespace),
			ActionHostBound:        action.HostBound,
			Transport:              c.Transport,
			CallerPID:              c.PID,
			CallerPIDSource:        c.PIDSource,
			CallerProcess:          c.ProcessName,
			CallerExecutable:       c.ExecutablePath,
			CallerAncestryVerified: c.AncestryVerified,
			CallerParents:          c.Parents,
		}
	}

	if err := b.lifecycleCtx.Err(); err != nil {
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditCanceled, false, 0)
		return nil, fmt.Errorf("agent shutting down: %w", err)
	}

	b.mu.Lock()
	if b.locked {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditLocked, false, 0)
		return nil, errors.New("agent: locked")
	}

	now := b.now()
	wantedBlob := key.Marshal()
	rec, hasMeta := b.meta[string(wantedBlob)]
	if hasMeta && isExpired(rec, now) {
		b.pruneExpiredLocked(now)
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditExpired, false, 0)
		return nil, errors.New("agent: key expired")
	}

	activeKey, err := b.findActiveKeyLocked(key, now)
	if err != nil {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditError, false, 0)
		return nil, err
	}
	if activeKey == nil {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditKeyNotFound, false, 0)
		return nil, errors.New("agent: key not found")
	}
	// Fail closed if a key exists in the keyring without policy metadata.
	if !hasMeta {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditError, false, 0)
		return nil, errors.New("agent: key metadata missing")
	}

	needConfirm := b.alwaysConfirm || rec.confirmBeforeUse
	if !needConfirm {
		sig, signErr := b.signWithKeyringLocked(key, data, flags)
		b.mu.Unlock()
		if signErr != nil {
			b.emitAuditForCaller(newAuditBase, caller, backend.AuditError, false, 0)
		} else {
			b.emitAuditForCaller(newAuditBase, caller, backend.AuditAutoAllowed, false, 0)
		}
		return sig, signErr
	}

	expectedGen := rec.generation
	expectedLockEpoch := b.lockEpoch
	confirmTimeout := b.confirmTimeout
	b.mu.Unlock()

	if b.confirmer == nil {
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditDenied, true, 0)
		return nil, ErrConfirmDenied
	}

	// Start the overall deadline on request arrival so queued requests cannot
	// accumulate unbounded waits, and acquire the confirmation slot with ctx.
	confirmStart := b.now()
	ctx, cancel := context.WithTimeout(b.lifecycleCtx, confirmTimeout)
	defer cancel()

	select {
	case b.confirmSem <- struct{}{}:
		defer func() { <-b.confirmSem }()
	case <-ctx.Done():
		b.emitAuditForCaller(newAuditBase, caller, outcomeFromContextErr(ctx.Err()), true, b.now().Sub(confirmStart))
		return nil, fmt.Errorf("signature confirmation failed: %w", ctx.Err())
	}

	// Re-validate state after waiting in queue before displaying the prompt,
	// apply any live timeout shortening, and register a cancel hook so Lock()
	// closes any visible dialog immediately.
	b.mu.Lock()
	if outcome, err := b.verifyKeyStateLocked(key, wantedBlob, expectedGen, expectedLockEpoch); err != nil {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, outcome, true, b.now().Sub(confirmStart))
		return nil, err
	}
	latestTimeout := b.confirmTimeout
	remaining := time.Until(deadlineOrNow(ctx, b.now()))
	if remaining <= 0 {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, caller, backend.AuditTimeout, true, b.now().Sub(confirmStart))
		return nil, fmt.Errorf("signature confirmation failed: %w", context.DeadlineExceeded)
	}
	var promptCtx context.Context
	var promptCancel context.CancelFunc
	if latestTimeout > 0 && latestTimeout < remaining {
		remaining = latestTimeout
		promptCtx, promptCancel = context.WithTimeout(ctx, latestTimeout)
	} else {
		promptCtx, promptCancel = context.WithCancel(ctx)
	}
	defer promptCancel()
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
		Action:      action,
		Timeout:     remaining,
	}
	allowed, confirmErr := b.confirmer.Confirm(promptCtx, req)
	confirmElapsed := b.now().Sub(confirmStart)
	if err := promptCtx.Err(); err != nil {
		b.emitAuditForCaller(newAuditBase, resolvedCaller, outcomeFromContextErr(err), true, confirmElapsed)
		return nil, fmt.Errorf("signature confirmation failed: %w", err)
	}
	if confirmErr != nil {
		b.emitAuditForCaller(newAuditBase, resolvedCaller, outcomeFromConfirmErr(confirmErr), true, confirmElapsed)
		return nil, fmt.Errorf("signature confirmation failed: %w", confirmErr)
	}
	if !allowed {
		b.emitAuditForCaller(newAuditBase, resolvedCaller, backend.AuditDenied, true, confirmElapsed)
		return nil, ErrConfirmDenied
	}

	// Re-acquire lock and verify lifecycle, lock epoch, key presence, expiry, and generation.
	b.mu.Lock()
	if err := b.lifecycleCtx.Err(); err != nil {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, resolvedCaller, backend.AuditCanceled, true, confirmElapsed)
		return nil, fmt.Errorf("agent shutting down: %w", err)
	}
	if err := promptCtx.Err(); err != nil {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, resolvedCaller, outcomeFromContextErr(err), true, confirmElapsed)
		return nil, fmt.Errorf("signature confirmation failed: %w", err)
	}
	if outcome, err := b.verifyKeyStateLocked(key, wantedBlob, expectedGen, expectedLockEpoch); err != nil {
		b.mu.Unlock()
		b.emitAuditForCaller(newAuditBase, resolvedCaller, outcome, true, confirmElapsed)
		return nil, err
	}
	sig, signErr := b.signWithKeyringLocked(key, data, flags)
	b.mu.Unlock()
	if signErr != nil {
		b.emitAuditForCaller(newAuditBase, resolvedCaller, backend.AuditError, true, confirmElapsed)
		return nil, signErr
	}
	b.emitAuditForCaller(newAuditBase, resolvedCaller, backend.AuditAllowed, true, confirmElapsed)
	return sig, nil
}

func (b *Backend) emitAuditForCaller(build func(backend.CallerInfo) backend.AuditEvent, caller backend.CallerInfo, outcome backend.AuditOutcome, confirmRequired bool, confirmDuration time.Duration) {
	b.mu.Lock()
	enabled := b.auditLog
	auditor := b.auditor
	b.mu.Unlock()
	if !enabled || auditor == nil {
		return
	}
	evt := build(backend.ResolveCallerDetails(caller))
	evt.Timestamp = b.now().UTC()
	evt.Outcome = outcome
	evt.ConfirmRequired = confirmRequired
	if confirmDuration > 0 {
		evt.ConfirmDurationMs = confirmDuration.Milliseconds()
	}
	auditor.LogAudit(evt)
}

func outcomeFromContextErr(err error) backend.AuditOutcome {
	if errors.Is(err, context.DeadlineExceeded) {
		return backend.AuditTimeout
	}
	if errors.Is(err, context.Canceled) {
		return backend.AuditCanceled
	}
	return backend.AuditError
}

func outcomeFromConfirmErr(err error) backend.AuditOutcome {
	switch {
	case errors.Is(err, ErrConfirmDenied):
		return backend.AuditDenied
	case errors.Is(err, context.DeadlineExceeded):
		return backend.AuditTimeout
	case errors.Is(err, context.Canceled):
		return backend.AuditCanceled
	default:
		return backend.AuditError
	}
}

func (b *Backend) verifyKeyStateLocked(key ssh.PublicKey, wantedBlob []byte, expectedGen, expectedLockEpoch uint64) (backend.AuditOutcome, error) {
	if b.locked {
		return backend.AuditLocked, errors.New("agent: locked")
	}
	if b.lockEpoch != expectedLockEpoch {
		return backend.AuditLocked, errors.New("agent: invalidated by lock")
	}
	now := b.now()
	rec, hasMeta := b.meta[string(wantedBlob)]
	if hasMeta && isExpired(rec, now) {
		b.pruneExpiredLocked(now)
		return backend.AuditExpired, errors.New("agent: key expired")
	}
	activeKey, err := b.findActiveKeyLocked(key, now)
	if err != nil {
		return backend.AuditError, err
	}
	if activeKey == nil {
		return backend.AuditKeyNotFound, errors.New("agent: key not found")
	}
	if !hasMeta {
		return backend.AuditError, errors.New("agent: key metadata missing")
	}
	if expectedGen != 0 && rec.generation != expectedGen {
		return backend.AuditError, errors.New("agent: key changed during confirmation")
	}
	return "", nil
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
	return backend.SignersFor(c)
}
