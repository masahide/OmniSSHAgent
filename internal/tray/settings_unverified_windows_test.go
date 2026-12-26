//go:build windows

package tray

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/masahide/OmniSSHAgent/internal/config"
	"golang.org/x/sys/windows"
)

func checkUnverifiedPolicy(t *testing.T, d *settingsDialog, err error, live string) {
	t.Helper()
	for _, message := range []string{err.Error(), windowText(d.backendNote)} {
		if !strings.Contains(message, "could not be verified") || !strings.Contains(message, live) ||
			strings.Contains(message, "in config.toml") {
			t.Errorf("expected an unverified file and the known running value: %s", message)
		}
	}
	checkKeyGuard(t, d, errInvalidTarget)
}

func retainSettingsCopy(t *testing.T, d *settingsDialog) string {
	t.Helper()
	writer := holdSettingsWriter(t, d.tray.configPath)
	err := submitSettings(t, d, idApply, mbIconError)
	var installed *config.InstalledError
	if !errors.As(err, &installed) || installed.RecoveryPath == "" {
		t.Fatalf("missing recovery copy: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return installed.RecoveryPath
}

func TestSettingsUnverifiedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		running  bool
		snapshot bool
		latest   bool
		retained bool
	}{
		{name: "enable reverted", running: false, snapshot: true, latest: false},
		{name: "disable reverted", running: true, snapshot: false, latest: true},
		{name: "enable saved later", running: false, snapshot: false, latest: true},
		{name: "disable saved later", running: true, snapshot: true, latest: false},
		{name: "recovery still pending", running: false, snapshot: true, latest: true, retained: true},
		{name: "recovery resolved", running: true, snapshot: false, latest: true, retained: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			if tc.running {
				setChecked(d.alwaysConfirm, true)
				submitSettings(t, d, idApply, 0)
			}
			path := d.tray.configPath
			running, updates := d.tray.running, b.updates
			setChecked(d.alwaysConfirm, !tc.running)
			var recovery string
			if tc.retained {
				recovery = retainSettingsCopy(t, d)
			} else if tc.snapshot != tc.running {
				cfg, err := config.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Backend.AlwaysConfirm = tc.snapshot
				saveEditedSettings(t, path, cfg)
			}

			// After the snapshot, change the file and block both the save's
			// byte comparison and the dialog's refresh with an exclusive reader.
			comboSelect(d.logLevel, 0)
			var reader *os.File
			var saved []byte
			d.saveWithRollback = func(s config.Snapshot, cfg config.Config) (func() error, error) {
				editor := s.Config
				editor.Backend.AlwaysConfirm = tc.latest
				editor.Backend.AuditLog = true
				saved = saveEditedSettings(t, path, editor)
				reader = holdSettingsReader(t, path, 0)
				return s.SaveWithRollback(cfg)
			}
			err := submitSettings(t, d, idApply, mbIconError)
			d.saveWithRollback = config.Snapshot.SaveWithRollback
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || !d.tray.policyPending || d.tray.policyRecovery != recovery {
				t.Fatalf("missing sharing error or lost pending policy: %v", err)
			}
			live := "off in the running agent"
			if tc.running {
				live = "on in the running agent"
			}
			checkUnverifiedPolicy(t, d, err, live)
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.latest == tc.running {
				submitSettings(t, d, idApply, 0)
				if d.policyNotice != "" || d.tray.policyPending || d.tray.policyRecovery != "" {
					t.Fatal("fresh agreement did not clear the warning")
				}
				checkKeyGuard(t, d, nil)
			} else {
				warning := submitSettings(t, d, idApply, mbIconWarning)
				want := "in config.toml and " + live
				if !strings.Contains(warning.Error(), want) || !strings.Contains(windowText(d.backendNote), want) ||
					(recovery != "" && !strings.Contains(warning.Error(), recovery)) || d.tray.policyRecovery != recovery {
					t.Fatalf("incorrect warning after a successful read: %v", warning)
				}
				checkKeyGuard(t, d, errSavedTarget)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, saved) || b.updates != updates || d.tray.running != running {
				t.Fatal("failed save or unchanged retry modified the file or running policy")
			}
		})
	}
}

func TestSettingsPendingSnapshotError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		running bool
		failure string
		wantErr string
	}{
		{"enable locked", false, "locked", "read configuration"},
		{"disable locked", true, "locked", "read configuration"},
		{"enable malformed", false, "malformed", "decode configuration"},
		{"disable malformed", true, "malformed", "decode configuration"},
		{"enable invalid log", false, "log", "logging.level"},
		{"disable invalid log", true, "log", "logging.level"},
		{"enable invalid draft", false, "draft", "backend.confirm_timeout"},
		{"disable invalid draft", true, "draft", "backend.confirm_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			live := "off in the running agent"
			if tc.running {
				setChecked(d.alwaysConfirm, true)
				submitSettings(t, d, idApply, 0)
				live = "on in the running agent"
			}
			path := d.tray.configPath
			running, updates := d.tray.running, b.updates
			setChecked(d.alwaysConfirm, !tc.running)
			recovery := retainSettingsCopy(t, d)
			want := "in config.toml and " + live
			if !strings.Contains(windowText(d.backendNote), want) {
				t.Fatal("missing initial difference")
			}
			editor, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			setChecked(d.autoStart, true)
			setAutoStartEnabled = func(bool) error { t.Fatal("unexpected registration change"); return nil }
			var reader *os.File
			var saved []byte
			switch tc.failure {
			case "locked":
				editor.Backend.AlwaysConfirm = tc.running
				saved = saveEditedSettings(t, path, editor)
				reader = holdSettingsReader(t, path, 0)
			case "malformed":
				saved = []byte("[backend\r\n")
				if err := os.WriteFile(path, saved, 0600); err != nil {
					t.Fatal(err)
				}
			case "log":
				editor.Logging.Level = "invalid"
				saved = saveEditedSettings(t, path, editor)
			case "draft":
				saved = saveEditedSettings(t, path, editor)
				setWindowText(d.confirmTimeout, "0s")
			}
			draft, baseline := d.values(), d.loaded
			err = submitSettings(t, d, idOK, mbIconError)
			if !strings.Contains(err.Error(), tc.wantErr) || (reader != nil && !errors.Is(err, windows.ERROR_SHARING_VIOLATION)) {
				t.Fatalf("lost initial failure: %v", err)
			}
			if d.hwnd == 0 || d.values() != draft || d.loaded != baseline || !d.tray.policyPending || d.tray.policyRecovery != recovery {
				t.Fatal("failed Apply discarded the draft, baseline or recovery path")
			}
			if tc.failure == "draft" {
				if !strings.Contains(windowText(d.backendNote), want) || strings.Contains(err.Error(), "could not be verified") {
					t.Fatalf("invalid input obscured a valid file: %v", err)
				}
				checkKeyGuard(t, d, errSavedTarget)
				setWindowText(d.confirmTimeout, baseline.ConfirmTimeout)
			} else {
				checkUnverifiedPolicy(t, d, err, live)
			}
			if reader != nil {
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, saved) {
				t.Fatal("failed command overwrote the editor's file")
			}

			// Remove the unrelated draft. A fresh disagreement must still name
			// the copy. A fresh agreement must clear the notice immediately.
			setChecked(d.autoStart, false)
			if tc.failure != "locked" {
				editor.Logging.Level = "info"
				saveEditedSettings(t, path, editor)
				warning := submitSettings(t, d, idApply, mbIconWarning)
				if !strings.Contains(warning.Error(), recovery) || !strings.Contains(warning.Error(), want) ||
					!strings.Contains(windowText(d.backendNote), want) {
					t.Fatalf("missing verified difference or recovery path: %v", warning)
				}
				checkKeyGuard(t, d, errSavedTarget)
				editor.Backend.AlwaysConfirm = tc.running
				saved = saveEditedSettings(t, path, editor)
			}
			submitSettings(t, d, idApply, 0)
			if d.policyNotice != "" || d.tray.policyPending || d.tray.policyRecovery != "" ||
				registered || b.updates != updates || d.tray.running != running {
				t.Fatal("agreement left a pending notice or changed the running state")
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, saved) {
				t.Fatal("unchanged Apply rewrote the editor's file")
			}
			checkKeyGuard(t, d, nil)
		})
	}
}

func TestSettingsSnapshotErrorWithoutNotice(t *testing.T) {
	var registered bool
	d, _ := hiddenSettings(t, &registered)
	setChecked(d.alwaysConfirm, true)
	draft, baseline, note := d.values(), d.loaded, windowText(d.backendNote)
	holdSettingsReader(t, d.tray.configPath, 0)
	err := submitSettings(t, d, idApply, mbIconError)
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || d.values() != draft || d.loaded != baseline ||
		d.tray.policyPending || d.policyNotice != "" || windowText(d.backendNote) != note {
		t.Fatalf("ordinary read error changed the draft or started a notice: %v", err)
	}
}

func TestSettingsPendingBackendConflict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		attempt int
		invalid bool
	}{
		{"first switch", 1, false},
		{"final switch", 2, false},
		{"first unsupported", 1, true},
		{"final unsupported", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			running := d.tray.running
			setChecked(d.alwaysConfirm, true)
			recovery := retainSettingsCopy(t, d)
			if !strings.Contains(windowText(d.backendNote), "on in config.toml") {
				t.Fatal("missing initial confirmation notice")
			}

			setWindowText(d.confirmTimeout, "23s")
			setChecked(d.autoStart, true)
			setAutoStartEnabled = func(bool) error { t.Fatal("unexpected registration change"); return nil }
			draft, baseline := d.values(), d.loaded
			editor := conflictBeforeSave(t, d, tc.attempt, func(latest *config.Config) {
				latest.Backend = config.Default().Backend
				if tc.invalid {
					latest.Backend.Type = "unsupported"
				}
			})
			want, guard := "saved backend differs", errSavedTarget
			if tc.invalid {
				want, guard = "could not be verified. Always confirm is off in the running agent", errInvalidTarget
			}
			for _, command := range []uintptr{idApply, idOK} {
				err := submitSettings(t, d, command, mbIconError)
				// Only the exhausted retry returns the pre-installation conflict.
				if errors.Is(err, config.ErrConfigChanged) != (tc.attempt == 2 && command == idApply) ||
					!strings.Contains(err.Error(), "backend changed") || !strings.Contains(err.Error(), "embedded confirmation") {
					t.Fatalf("missing or unexpected conflict details: %v", err)
				}
				for _, message := range []string{err.Error(), windowText(d.backendNote)} {
					if !strings.Contains(message, want) || strings.Contains(message, "on in config.toml") {
						t.Errorf("incorrect backend notice: %s", message)
					}
				}
				if d.hwnd == 0 || d.values() != draft || d.loaded != baseline || !d.tray.policyPending || d.tray.policyRecovery != recovery {
					t.Fatal("backend change lost the draft, baseline or recovery path")
				}
				if editor.attempts != tc.attempt || registered || b.updates != 0 || d.tray.running != running {
					t.Fatal("backend change repeated a write or changed live settings")
				}
				for file, expected := range map[string][]byte{path: editor.data, recovery: original} {
					if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, expected) {
						t.Fatal("backend change modified the editor's file or recovery copy")
					}
				}
				checkKeyGuard(t, d, guard)
			}
		})
	}
}
