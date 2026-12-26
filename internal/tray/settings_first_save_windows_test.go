//go:build windows

package tray

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/masahide/OmniSSHAgent/internal/config"
	"golang.org/x/sys/windows"
)

// Hold the file through a single Apply or OK. FILE_SHARE_READ lets the
// dialog read the editor's version but keeps Windows from replacing it.
func holdSettingsReader(t *testing.T, path string, share uint32) *os.File {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func submitBlockedSave(t *testing.T, d *settingsDialog, reader bool) error {
	t.Helper()
	path := d.tray.configPath
	if reader {
		defer holdSettingsReader(t, path, windows.FILE_SHARE_READ).Close()
	} else {
		if err := os.Chmod(path, 0400); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(path, 0600)
	}
	failure := submitSettings(t, d, idOK, mbIconError)
	if !errors.Is(failure, windows.ERROR_ACCESS_DENIED) && !errors.Is(failure, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("unexpected file error: %v", failure)
	}
	return failure
}

// Model error 1177 after Windows has moved the original aside. A competing
// editor can take the active name before automatic restoration.
func submitPartialSave(t *testing.T, d *settingsDialog, editor []byte, blockRefresh bool) (error, string) {
	t.Helper()
	path := d.tray.configPath
	copyPath := filepath.Join(t.TempDir(), "config.toml")
	var reader *os.File
	d.saveWithRollback = func(config.Snapshot, config.Config) (func() error, error) {
		if err := os.Rename(path, copyPath); err != nil {
			return nil, err
		}
		if editor == nil {
			if err := os.Rename(copyPath, path); err != nil {
				return nil, err
			}
			return nil, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2
		}
		if err := os.WriteFile(path, editor, 0600); err != nil {
			return nil, err
		}
		if blockRefresh {
			reader = holdSettingsReader(t, path, 0)
		}
		return nil, &config.PartialReplacementError{RecoveryPath: copyPath, Err: windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2}
	}
	failure := submitSettings(t, d, idOK, mbIconError)
	d.saveWithRollback = config.Snapshot.SaveWithRollback
	if !errors.Is(failure, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2) || strings.Contains(failure.Error(), copyPath) != (editor != nil) {
		t.Fatalf("unexpected partial replacement status: %v", failure)
	}
	if reader != nil {
		if !strings.Contains(failure.Error(), "could not be verified") || !strings.Contains(windowText(d.backendNote), "could not be verified") {
			t.Fatalf("an unreadable file was treated as confirmed: %v", failure)
		}
		checkKeyGuard(t, d, errInvalidTarget)
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if editor == nil {
		return failure, ""
	}
	return failure, copyPath
}

func TestSettingsFirstSaveFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		running bool
		failure string
	}{
		{"enable read only", false, "readonly"},
		{"disable read only", true, "readonly"},
		{"enable reader", false, "reader"},
		{"disable reader", true, "reader"},
		{"enable partial", false, "partial"},
		{"disable partial", true, "partial"},
		{"partial with blocked refresh", false, "unreadable"},
		{"restored matching editor save", false, "restored"},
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
			comboSelect(d.logLevel, 0)
			setChecked(d.autoStart, true)
			setAutoStartEnabled = func(bool) error {
				t.Error("registration changed after failed save")
				return nil
			}

			editor, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			editor.Backend.AlwaysConfirm = !tc.running
			editor.Backend.AuditLog = true
			var saved, original []byte
			var recovery string
			var failure error
			switch tc.failure {
			case "partial", "unreadable":
				original, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				saved = saveEditedSettings(t, filepath.Join(t.TempDir(), "editor.toml"), editor)
				failure, recovery = submitPartialSave(t, d, saved, tc.failure == "unreadable")
			case "restored":
				saved = saveEditedSettings(t, path, editor)
				failure, recovery = submitPartialSave(t, d, nil, false)
			default:
				saved = saveEditedSettings(t, path, editor)
				failure = submitBlockedSave(t, d, tc.failure == "reader")
			}

			want := "on in config.toml and off in the running agent"
			if tc.running {
				want = "off in config.toml and on in the running agent"
			}
			checkMessage := func(err error) {
				t.Helper()
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing policy difference: %v", err)
				}
				if recovery == "" {
					if strings.Contains(strings.ToLower(err.Error()), "recovery") {
						t.Errorf("unexpected recovery path: %v", err)
					}
				} else if !strings.Contains(err.Error(), recovery) {
					t.Errorf("missing recovery path: %v", err)
				}
			}
			if tc.failure == "unreadable" {
				d.close()
				d = reopenSettings(t, d)
			} else {
				checkMessage(failure)
			}
			check := func() {
				t.Helper()
				if d.hwnd == 0 || isChecked(d.alwaysConfirm) == tc.running || !strings.Contains(windowText(d.backendNote), want) {
					t.Errorf("missing saved setting or inline difference")
				}
				if registered || isChecked(d.autoStart) || d.tray.running != running || b.updates != updates || d.tray.policyRecovery != recovery {
					t.Errorf("unexpected live state or recovery path")
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, saved) {
					t.Fatal("failed save or unchanged retry rewrote the editor's file")
				}
				checkKeyGuard(t, d, errSavedTarget)
			}
			check()
			checkMessage(submitSettings(t, d, idApply, mbIconWarning))
			check()
			checkMessage(submitSettings(t, d, idOK, mbIconWarning))
			d = reopenSettings(t, d)
			check()

			comboSelect(d.logLevel, 0)
			checkMessage(submitSettings(t, d, idApply, mbIconWarning))
			editor.Logging.Level = "debug"
			if cfg, err := config.Load(path); err != nil || cfg != editor || d.tray.running != running || b.updates != updates {
				t.Fatal("log-level retry changed the policy or lost an editor change")
			}
			checkKeyGuard(t, d, errSavedTarget)
			setChecked(d.alwaysConfirm, tc.running)
			submitSettings(t, d, idApply, 0)
			if d.policyNotice != "" || d.tray.policyPending || d.tray.policyRecovery != "" || b.updates != updates {
				t.Fatal("reconciliation left a stale warning or updated the running policy")
			}
			checkKeyGuard(t, d, nil)
			if recovery != "" {
				if got, err := os.ReadFile(recovery); err != nil || !bytes.Equal(got, original) {
					t.Fatal("lost the retained copy")
				}
			}
		})
	}
}

func TestSettingsFirstSaveControls(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
		editor   bool
		failure  string
	}{
		{"successful matching save", true, true, ""},
		{"failed without editor", true, false, "readonly"},
		{"file-only confirmation", false, true, "readonly"},
		{"partial agrees with running", true, false, "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			setChecked(d.alwaysConfirm, tc.explicit)
			comboSelect(d.logLevel, 0)
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.editor {
				cfg.Backend.AlwaysConfirm = true
				saveEditedSettings(t, path, cfg)
			}
			if tc.failure != "" {
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var failure error
				if tc.failure == "partial" {
					failure, _ = submitPartialSave(t, d, before, false)
				} else {
					failure = submitBlockedSave(t, d, false)
				}
				if strings.Contains(failure.Error(), "running agent") || d.tray.policyPending || d.tray.policyRecovery != "" {
					t.Fatalf("unexpected policy warning: %v", failure)
				}
				if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, before) || b.updates != 0 || d.tray.running.AlwaysConfirm {
					t.Fatal("failed save changed the file or running policy")
				}
				comboSelect(d.logLevel, 0)
			}
			submitSettings(t, d, idApply, 0)
			cfg.Logging.Level = "debug"
			if saved, err := config.Load(path); err != nil || saved != cfg || d.tray.policyPending || d.policyNotice != "" || d.tray.policyRecovery != "" {
				t.Fatal("unexpected configuration or policy notice")
			}
			if tc.failure != "" {
				if b.updates != 0 || d.tray.running.AlwaysConfirm {
					t.Fatal("retry activated a file-only policy")
				}
			} else if b.updates != 1 || !d.tray.running.AlwaysConfirm {
				t.Fatal("successful first save did not apply the policy")
			}
			if tc.editor && !tc.explicit {
				checkKeyGuard(t, d, errSavedTarget)
			} else {
				checkKeyGuard(t, d, nil)
			}
		})
	}
}

func TestSettingsFirstSaveConflictRetry(t *testing.T) {
	for _, attempts := range []int{1, 2} {
		t.Run(fmt.Sprintf("conflicts=%d", attempts), func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			setChecked(d.alwaysConfirm, true)
			comboSelect(d.logLevel, 0)
			var writes int
			d.saveWithRollback = func(s config.Snapshot, cfg config.Config) (func() error, error) {
				writes++
				if writes <= attempts {
					editor := s.Config
					editor.Backend.AlwaysConfirm = true
					editor.Backend.AuditLog = !editor.Backend.AuditLog
					if err := config.Save(path, editor); err != nil {
						return nil, err
					}
				}
				return s.SaveWithRollback(cfg)
			}
			if attempts == 1 {
				submitSettings(t, d, idApply, 0)
				if writes != 2 || b.updates != 1 || !d.tray.running.AlwaysConfirm || d.tray.policyPending {
					t.Fatal("the first conflict prevented a successful retry")
				}
				return
			}
			failure := submitSettings(t, d, idApply, mbIconError)
			if !errors.Is(failure, config.ErrConfigChanged) || !strings.Contains(failure.Error(), "off in the running agent") {
				t.Fatalf("missing policy notice on final conflict: %v", failure)
			}
			// The editor saved the policy, but the log edit is still ours.
			if writes != 2 || d.values().LogLevel != "debug" || b.updates != 0 {
				t.Fatal("lost the outstanding log edit or repeated the save")
			}
			submitSettings(t, d, idOK, mbIconWarning)
			saved, err := config.Load(path)
			if err != nil || !saved.Backend.AlwaysConfirm || saved.Logging.Level != "debug" || writes != 3 {
				t.Fatal("explicit retry did not save the remaining log edit")
			}
			d = reopenSettings(t, d)
			submitSettings(t, d, idApply, mbIconWarning)
			if writes != 3 || b.updates != 0 || d.tray.running.AlwaysConfirm || d.tray.policyRecovery != "" {
				t.Fatal("an unchanged retry repeated the save or activated the editor's policy")
			}
			checkKeyGuard(t, d, errSavedTarget)
		})
	}
}
