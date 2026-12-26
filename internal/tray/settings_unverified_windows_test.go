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
				writer := holdSettingsWriter(t, path)
				first := submitSettings(t, d, idApply, mbIconError)
				var installed *config.InstalledError
				if !errors.As(first, &installed) {
					t.Fatalf("missing recovery copy: %v", first)
				}
				recovery = installed.RecoveryPath
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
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
