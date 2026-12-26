//go:build windows

package tray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"github.com/masahide/OmniSSHAgent/internal/config"
	"golang.org/x/crypto/ssh/agent"
)

// keySession is an immutable snapshot of the running backend. Only the UI
// thread reads pending controls. Workers recheck the saved target immediately
// before sending a mutation, including after a file or password prompt.
type keySession struct {
	ctx        context.Context
	agent      backend.Backend
	running    config.RuntimeConfig
	configPath string
}

func (t *Tray) SetBackend(b backend.Backend, running config.RuntimeConfig) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.agent, t.running = b, running
	t.backendGen++
}

func (t *Tray) applyPolicyUpdate(rt config.RuntimeConfig, edits policyEdits) bool {
	if rt.BackendType != config.BackendEmbedded || edits == (policyEdits{}) {
		return false
	}
	t.mu.Lock()
	b := t.agent
	gen := t.backendGen
	running := t.running
	t.mu.Unlock()
	if !edits.alwaysConfirm {
		rt.AlwaysConfirm = running.AlwaysConfirm
	}
	if !edits.confirmTimeout {
		rt.ConfirmTimeout = running.ConfirmTimeout
	}
	if !edits.defaultLifetime {
		rt.DefaultLifetime = running.DefaultLifetime
	}
	if running.BackendType != config.BackendEmbedded || sameKeyTarget(running, rt) || !applyPolicyUpdate(b, rt) {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.backendGen == gen && t.running.BackendType == config.BackendEmbedded {
		t.running.AlwaysConfirm = rt.AlwaysConfirm
		t.running.ConfirmTimeout = rt.ConfirmTimeout
		t.running.DefaultLifetime = rt.DefaultLifetime
		return true
	}
	return false
}

func (t *Tray) newKeysDialog(owner uintptr) (*keysDialog, error) {
	t.mu.Lock()
	b, rt := t.agent, t.running
	t.mu.Unlock()
	if b == nil {
		return nil, errors.New("the SSH agent backend is unavailable until the configuration is valid")
	}
	ctx, cancel := context.WithCancel(t.ctx)
	return &keysDialog{
		tray: t, owner: owner, m: newMetrics(), cancel: cancel,
		session: keySession{ctx: ctx, agent: backend.WithContext(b, ctx), running: rt, configPath: t.configPath},
	}, nil
}

func (s keySession) label() string {
	if s.running.BackendType == config.BackendEmbedded {
		return "Embedded agent (memory only)"
	}
	return "External agent — " + backend.SanitizeDisplayString(s.running.BackendPipePath, 256)
}

func sameKeyTarget(a, b config.RuntimeConfig) bool {
	if a.BackendType != b.BackendType {
		return false
	}
	switch a.BackendType {
	case config.BackendWindowsOpenSSH:
		return strings.EqualFold(a.BackendPipePath, b.BackendPipePath) && a.ConnectTimeout == b.ConnectTimeout
	case config.BackendEmbedded:
		return a.AlwaysConfirm == b.AlwaysConfirm && a.ConfirmTimeout == b.ConfirmTimeout && a.DefaultLifetime == b.DefaultLifetime
	}
	return false
}

var (
	errInvalidTarget  = errors.New("Cannot verify saved settings. Check config.toml before changing keys.")
	errSavedTarget    = errors.New("Backend settings changed. Quit and restart OmniSSHAgent before adding or removing keys.")
	errSelectedTarget = errors.New("Apply or undo pending backend edits before changing keys.")
)

func (s keySession) checkTarget(selected *settingsValues) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	cfg, err := config.Load(s.configPath)
	if err != nil {
		return errInvalidTarget
	}
	profile := os.Getenv("USERPROFILE")
	saved, err := config.Validate(cfg, s.configPath, "", profile)
	if err != nil {
		return errInvalidTarget
	}
	if !sameKeyTarget(s.running, saved) {
		return errSavedTarget
	}
	if selected != nil {
		cfg.Backend = mergeSettings(cfg, *selected).Backend
		edit, err := config.Validate(cfg, s.configPath, "", profile)
		if err != nil || !sameKeyTarget(s.running, edit) {
			return errSelectedTarget
		}
	}
	return s.ctx.Err()
}

func (d *keysDialog) mutationError() error {
	if settingsDlg != nil && settingsDlg.tray == d.tray && settingsDlg.hwnd != 0 {
		v := settingsDlg.values()
		return d.session.checkTarget(&v)
	}
	return d.session.checkTarget(nil)
}

func (s keySession) add(key agent.AddedKey) error {
	if err := s.checkTarget(nil); err != nil {
		return err
	}
	if err := s.agent.Add(key); err != nil {
		return s.mutationFailure("add", err)
	}
	return nil
}

func (s keySession) remove(key *agent.Key) error {
	if err := s.checkTarget(nil); err != nil {
		return err
	}
	if err := s.agent.Remove(key); err != nil {
		return s.mutationFailure("remove", err)
	}
	return nil
}

func (s keySession) mutationFailure(action string, err error) error {
	if s.running.BackendType == config.BackendWindowsOpenSSH {
		return fmt.Errorf("Could not confirm the request to %s this key. Refresh before retrying. If the external agent restricts changes, use its own key manager.\n\n%w", action, err)
	}
	return err
}
