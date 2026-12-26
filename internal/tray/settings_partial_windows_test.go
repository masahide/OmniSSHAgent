//go:build windows

package tray

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/masahide/OmniSSHAgent/internal/config"
	"golang.org/x/sys/windows"
)

func TestSettingsPartialReplacementRecovery(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rollback     bool
		concurrent   bool
		archiveFirst bool
	}{
		{"save", false, true, false},
		{"save after archiving", false, true, true},
		{"rollback", true, true, false},
		{"rollback after archiving", true, true, true},
		{"save restored", false, false, false},
		{"rollback restored", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			running := d.tray.running
			writer := holdSettingsWriter(t, path)
			setChecked(d.alwaysConfirm, true)
			first := submitSettings(t, d, idApply, mbIconError)
			var installed *config.InstalledError
			if !errors.As(first, &installed) {
				t.Fatalf("missing first conflict: %v", first)
			}
			firstCopy := []byte("version = 1\n[backend]\ntype = 'embedded'\n[logging]\nlevel = 'warn'\n")
			finishSettingsWriter(t, writer, firstCopy)
			oldPath := installed.RecoveryPath
			firstPath := oldPath
			if tc.archiveFirst {
				firstPath = filepath.Join(filepath.Dir(path), "archived.toml")
				if err := os.Rename(oldPath, firstPath); err != nil {
					t.Fatal(err)
				}
			}

			// Model the two outcomes from TestRollbackPartialReplacement
			// at the dialog's save boundary. Only a retained copy has a path.
			newPath := filepath.Join(t.TempDir(), "config.toml")
			var active, displaced []byte
			partial := func() error {
				var err error
				displaced, err = os.ReadFile(path)
				if err != nil {
					return err
				}
				if err := os.Rename(path, newPath); err != nil {
					return err
				}
				if !tc.concurrent {
					active = displaced
					if err := os.Rename(newPath, path); err != nil {
						return err
					}
					return windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2
				}
				active = append([]byte("# concurrent edit\r\n"), displaced...)
				if err := os.WriteFile(path, active, 0600); err != nil {
					return err
				}
				return &config.PartialReplacementError{RecoveryPath: newPath, Err: windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2}
			}
			var saves, registrations int
			d.saveWithRollback = func(s config.Snapshot, cfg config.Config) (func() error, error) {
				saves++
				if !tc.rollback {
					return nil, partial()
				}
				if _, err := s.SaveWithRollback(cfg); err != nil {
					return nil, err
				}
				return partial, nil
			}
			regErr := errors.New("registration failed")
			setAutoStartEnabled = func(bool) error {
				registrations++
				return regErr
			}
			setChecked(d.autoStart, true)
			comboSelect(d.logLevel, 0)
			err := submitSettings(t, d, idApply, mbIconError)
			if !errors.Is(err, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2) || errors.As(err, &installed) ||
				errors.Is(err, regErr) != tc.rollback || strings.Contains(err.Error(), newPath) != tc.concurrent {
				t.Fatalf("wrong partial save status: %v", err)
			}

			wantRegistrations := 0
			if tc.rollback {
				wantRegistrations = 1
			}
			wantPath, stalePath := oldPath, newPath
			copies := map[string][]byte{firstPath: firstCopy, path: active}
			if tc.concurrent {
				wantPath, stalePath = newPath, oldPath
				copies[newPath] = displaced
			}
			for _, command := range []uintptr{idApply, idOK} {
				checkKeyGuard(t, d, errSavedTarget)
				if !strings.Contains(windowText(d.backendNote), "off in the running agent") {
					t.Fatal("pending confirmation notice disappeared")
				}
				err := submitSettings(t, d, command, mbIconWarning)
				if !strings.Contains(err.Error(), wantPath) || strings.Contains(err.Error(), stalePath) {
					t.Errorf("wrong recovery guidance after partial replacement: %v", err)
				}
				if registered || saves != 1 || registrations != wantRegistrations || b.updates != 0 || d.tray.running != running {
					t.Fatal("retry changed running state")
				}
				for p, data := range copies {
					if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, data) {
						t.Fatal("lost or rewrote a version")
					}
				}
				if command == idApply {
					d.close()
					d = reopenSettings(t, d)
				}
			}
		})
	}
}
