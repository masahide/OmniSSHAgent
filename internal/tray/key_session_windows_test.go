//go:build windows

package tray

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"github.com/masahide/OmniSSHAgent/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Use only hidden windows, a temporary config and inert test identities.
type keyRecorder struct {
	backend.Backend
	adds, removes int
}

func (b *keyRecorder) List() ([]*agent.Key, error) {
	return []*agent.Key{{Format: ssh.KeyAlgoED25519, Comment: "test identity"}}, nil
}

func (b *keyRecorder) Add(agent.AddedKey) error   { b.adds++; return nil }
func (b *keyRecorder) Remove(ssh.PublicKey) error { b.removes++; return nil }

func testTray(t *testing.T, cfg config.Config, b backend.Backend) *Tray {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	oldGet, oldSet := autoStartEnabled, setAutoStartEnabled
	autoStartEnabled = func() (bool, error) { return false, nil }
	setAutoStartEnabled = func(bool) error { return nil }
	t.Cleanup(func() { autoStartEnabled, setAutoStartEnabled = oldGet, oldSet })
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	tr := New(path, dir, nil)
	tr.SetBackend(b, testRunningConfig(t, path))
	return tr
}

func testRunningConfig(t *testing.T, path string) config.RuntimeConfig {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := config.Validate(cfg, path, "", os.Getenv("USERPROFILE"))
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func hiddenKeys(t *testing.T, tr *Tray, owner uintptr) *keysDialog {
	t.Helper()
	d, err := tr.newKeysDialog(owner)
	if err != nil {
		t.Fatal(err)
	}
	keysDlg = d
	t.Cleanup(func() {
		d.close()
		d.cancel()
		if keysDlg == d {
			keysDlg = nil
		}
	})
	if err := d.create(); err != nil {
		t.Fatal(err)
	}
	return d
}

func finishKeys(t *testing.T, d *keysDialog) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for d.busy() {
		if time.Now().After(deadline) {
			t.Fatal("key task did not complete")
		}
		sendMessage.Call(d.hwnd, wmTimer, keyTimerID, 0)
		if d.busy() {
			time.Sleep(time.Millisecond)
		}
	}
}

func enabled(hwnd uintptr) bool {
	r, _, _ := user32.NewProc("IsWindowEnabled").Call(hwnd)
	return r != 0
}

func TestManageKeysRunningTarget(t *testing.T) {
	const embeddedLabel = "Embedded agent (memory only)"
	const pipeLabel = "openssh-ssh-agent"
	for _, tc := range []struct {
		name, from, before, after string
		edit                      func(*settingsDialog)
	}{
		{"external to embedded", config.BackendWindowsOpenSSH, pipeLabel, embeddedLabel, func(s *settingsDialog) { comboSelect(s.backendType, 1) }},
		{"embedded to external", config.BackendEmbedded, embeddedLabel, pipeLabel, func(s *settingsDialog) { comboSelect(s.backendType, 0) }},
		{"pipe", config.BackendWindowsOpenSSH, pipeLabel, "other-agent", func(s *settingsDialog) { setWindowText(s.pipe, "other-agent") }},
		{"connect timeout", config.BackendWindowsOpenSSH, pipeLabel, pipeLabel, func(s *settingsDialog) { setWindowText(s.timeout, "3s") }},
		{"confirm", config.BackendEmbedded, embeddedLabel, embeddedLabel, func(s *settingsDialog) { setChecked(s.alwaysConfirm, true) }},
		{"confirm timeout", config.BackendEmbedded, embeddedLabel, embeddedLabel, func(s *settingsDialog) { setWindowText(s.confirmTimeout, "7s") }},
		{"lifetime", config.BackendEmbedded, embeddedLabel, embeddedLabel, func(s *settingsDialog) { setWindowText(s.defaultLifetime, "10m") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Backend.Type = tc.from
			old, next := &keyRecorder{}, &keyRecorder{}
			tr := testTray(t, cfg, old)
			settings := &settingsDialog{tray: tr, m: newMetrics()}
			settingsDlg = settings
			t.Cleanup(func() { settings.close(); settingsDlg = nil })
			if err := settings.create(0); err != nil {
				t.Fatal(err)
			}
			check := func(owner uintptr, label string, want error) *keysDialog {
				t.Helper()
				d := hiddenKeys(t, tr, owner)
				finishKeys(t, d)
				if !strings.Contains(windowText(d.hwnd), label) || len(d.keys) != 1 {
					t.Fatal("active backend or key list is missing")
				}
				if !errors.Is(d.mutationError(), want) || enabled(d.addButton) != (want == nil) || enabled(d.removeButton) != (want == nil) || !enabled(d.refreshButton) {
					t.Fatalf("guard=%v, want %v", d.mutationError(), want)
				}
				if want != nil {
					if windowText(d.status) != want.Error() {
						t.Fatal("missing restart instructions")
					}
					// A queued command must also respect the guard.
					d.begin("Adding", func(s keySession, _ *keyTask) error { return s.add(agent.AddedKey{}) })
					d.remove()
					if d.busy() {
						t.Fatal("mutation started despite pending restart")
					}
				}
				return d
			}
			mutate := func(d *keysDialog) {
				t.Helper()
				d.begin("Adding", func(s keySession, _ *keyTask) error { return s.add(agent.AddedKey{}) })
				finishKeys(t, d)
				const lbSetCurSel = 0x0186
				sendMessage.Call(d.list, lbSetCurSel, 0, 0)
				d.remove()
				finishKeys(t, d)
				d.close()
			}
			mutate(check(settings.hwnd, tc.before, nil))
			tc.edit(settings)
			settings.updateBackendControls()
			check(settings.hwnd, tc.before, errSelectedTarget).close()
			if !settings.apply() {
				t.Fatal("apply failed")
			}
			check(settings.hwnd, tc.before, errSavedTarget).close()
			settings.close()
			// Reopening from the tray must still be read-only.
			d := check(0, tc.before, errSavedTarget)
			if !errors.Is(d.session.add(agent.AddedKey{}), errSavedTarget) || !errors.Is(d.session.remove(d.keys[0]), errSavedTarget) {
				t.Fatal("worker did not check the latest saved settings")
			}
			d.close()
			if old.adds != 1 || old.removes != 1 || next.adds != 0 || next.removes != 0 {
				t.Fatal("mutated the wrong backend before restart")
			}
			restarted := New(tr.configPath, tr.logDirectory, nil)
			restarted.SetBackend(next, testRunningConfig(t, tr.configPath))
			tr = restarted
			mutate(check(0, tc.after, nil))
			if old.adds != 1 || old.removes != 1 || next.adds != 1 || next.removes != 1 {
				t.Fatal("mutated the wrong backend after restart")
			}
		})
	}
}

func TestManageKeysRechecksConfigDuringImport(t *testing.T) {
	cfg := config.Default()
	b := &keyRecorder{}
	tr := testTray(t, cfg, b)
	d := hiddenKeys(t, tr, 0)
	finishKeys(t, d)
	cfg.Backend.Pipe = `\\.\PIPE\OPENSSH-SSH-AGENT`
	cfg.Backend.ConnectTimeout = "5000ms"
	cfg.Interfaces.Pageant.Enabled = false
	if err := config.Save(tr.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if !d.canChange() {
		t.Fatal("equivalent active targets should allow changes")
	}
	if err := os.WriteFile(tr.configPath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(d.session.add(agent.AddedKey{}), errInvalidTarget) || d.canChange() || b.adds != 0 {
		t.Fatal("cannot mutate with unverified config")
	}
}
