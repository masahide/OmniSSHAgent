//go:build windows

package tray

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/config"
)

type settingsConflictEditor struct {
	attempts int
	data     []byte
}

// Make a real editor change after each snapshot and before the production
// comparison. A comment alone is enough to invalidate the snapshot.
func conflictBeforeSave(t *testing.T, d *settingsDialog, conflicts int, edit func(*config.Config)) *settingsConflictEditor {
	t.Helper()
	editor := &settingsConflictEditor{}
	d.saveWithRollback = func(s config.Snapshot, cfg config.Config) (func() error, error) {
		editor.attempts++
		if editor.attempts <= conflicts {
			path := d.tray.configPath
			latest := s.Config
			if editor.attempts == conflicts && edit != nil {
				edit(&latest)
			}
			if latest != s.Config {
				if err := config.Save(path, latest); err != nil {
					return nil, err
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			editor.data = append(data, fmt.Sprintf("\r\n# editor %d\r\n", editor.attempts)...)
			if err := os.WriteFile(path, editor.data, 0600); err != nil {
				return nil, err
			}
		}
		return s.SaveWithRollback(cfg)
	}
	return editor
}

func TestSettingsConflictPreservesDraft(t *testing.T) {
	for _, tc := range []struct {
		name      string
		conflicts int
	}{
		{"comments", 2},
		{"unrelated edit", 2},
		{"log only", 2},
		{"timeout and registration", 2},
		{"backend switch", 2},
		{"automatic retry", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			loaded, running := d.loaded, d.tray.running
			var registrations int
			setAutoStartEnabled = func(enabled bool) error {
				registrations++
				registered = enabled
				return nil
			}
			switch tc.name {
			case "log only":
				comboSelect(d.logLevel, 0)
			case "timeout and registration":
				setWindowText(d.confirmTimeout, "23s")
				setChecked(d.autoStart, true)
			default:
				setChecked(d.alwaysConfirm, true)
			}
			draft := d.values()
			editor := conflictBeforeSave(t, d, tc.conflicts, func(latest *config.Config) {
				switch tc.name {
				case "unrelated edit":
					latest.Backend.AuditLog = true
				case "log only":
					latest.Backend.AlwaysConfirm = true
				case "backend switch":
					latest.Backend = config.Default().Backend
				}
			})
			if tc.conflicts == 2 {
				err := submitSettings(t, d, idApply, mbIconError)
				if !errors.Is(err, config.ErrConfigChanged) || editor.attempts != 2 {
					t.Fatalf("expected exactly one automatic retry, got %d attempts: %v", editor.attempts, err)
				}
				check := func() {
					t.Helper()
					if d.hwnd == 0 || d.values() != draft || d.loaded != loaded {
						t.Error("the final conflict discarded the draft or changed its baseline")
					}
					if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, editor.data) {
						t.Fatal("conflict overwrote the editor's file")
					}
					if editor.attempts != 2 || registrations != 0 || b.updates != 0 || d.tray.running != running {
						t.Fatal("conflict repeated a write, applied a policy or changed registration")
					}
				}
				check()
				if tc.name == "unrelated edit" {
					// One more change between the error and the user's retry.
					latest, err := config.Load(path)
					if err != nil {
						t.Fatal(err)
					}
					latest.Tray.ShowSignNotifications = true
					editor.data = saveEditedSettings(t, path, latest)
				}
				if tc.name == "backend switch" {
					err := submitSettings(t, d, idOK, mbIconError)
					if !strings.Contains(err.Error(), "backend changed") || !strings.Contains(err.Error(), "embedded confirmation") {
						t.Fatalf("missing backend review: %v", err)
					}
					check()
					checkKeyGuard(t, d, errSavedTarget)
					return
				}
			}
			submitSettings(t, d, idOK, 0)
			if d.hwnd != 0 || editor.attempts != tc.conflicts+1 {
				t.Fatalf("expected the draft to be saved once, attempts=%d", editor.attempts)
			}
			want, err := config.Decode(bytes.NewReader(editor.data))
			if err != nil {
				t.Fatal(err)
			}
			wantRunning := running
			wantUpdates, wantRegistrations := 1, 0
			switch tc.name {
			case "log only":
				want.Logging.Level, wantUpdates = "debug", 0
			case "timeout and registration":
				want.Backend.ConfirmTimeout = "23s"
				wantRunning.ConfirmTimeout = 23 * time.Second
				wantRegistrations = 1
			default:
				want.Backend.AlwaysConfirm, wantRunning.AlwaysConfirm = true, true
			}
			if got, err := config.Load(path); err != nil || got != want {
				t.Fatal("retry lost an edit or failed to save the draft")
			}
			if d.tray.running != wantRunning || b.updates != wantUpdates || registrations != wantRegistrations || registered != (wantRegistrations == 1) {
				t.Fatal("retry applied the wrong policy or registration")
			}
		})
	}
}

func TestSettingsConflictSavedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		locked       bool
		timeoutDraft bool
	}{
		{"fully saved", false, false},
		{"fully saved during blocked refresh", true, false},
		{"timeout still pending", false, true},
		{"timeout still pending during blocked refresh", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			setChecked(d.alwaysConfirm, true)
			setWindowText(d.confirmTimeout, "30s")
			setWindowText(d.defaultLifetime, "1h")
			draft := d.values()
			editor := conflictBeforeSave(t, d, 2, func(latest *config.Config) {
				latest.Backend.AlwaysConfirm = true
				latest.Backend.DefaultLifetime = "60m"
				if !tc.timeoutDraft {
					latest.Backend.ConfirmTimeout = "0.5m"
				}
			})
			var reader *os.File
			if tc.locked {
				save := d.saveWithRollback
				d.saveWithRollback = func(s config.Snapshot, cfg config.Config) (func() error, error) {
					rollback, err := save(s, cfg)
					if editor.attempts == 2 && errors.Is(err, config.ErrConfigChanged) {
						reader = holdSettingsReader(t, path, 0)
					}
					return rollback, err
				}
			}
			first := submitSettings(t, d, idOK, mbIconError)
			if !errors.Is(first, config.ErrConfigChanged) || editor.attempts != 2 || d.values() != draft || b.updates != 0 {
				t.Fatalf("unexpected result after conflict: %v", first)
			}
			if tc.locked {
				if !strings.Contains(first.Error(), "could not be verified") {
					t.Fatal("missing verification warning")
				}
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			} else if !strings.Contains(first.Error(), "off in the running agent") {
				t.Fatalf("unreported editor policy: %v", first)
			}
			second := submitSettings(t, d, idApply, mbIconWarning)
			if !strings.Contains(second.Error(), "off in the running agent") || d.tray.running.AlwaysConfirm || d.tray.running.DefaultLifetime != 0 {
				t.Fatalf("retry activated the editor's policy: %v", second)
			}
			checkKeyGuard(t, d, errSavedTarget)
			if tc.timeoutDraft {
				if editor.attempts != 3 || b.updates != 1 || d.tray.running.ConfirmTimeout != 30*time.Second {
					t.Fatal("explicit retry did not apply only the outstanding timeout")
				}
			} else if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, editor.data) || editor.attempts != 2 || b.updates != 0 {
				t.Fatal("unchanged retry rewrote the editor's policy")
			}
		})
	}
}
