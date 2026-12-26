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
)

func TestSettingsBackendChangedWhileOpen(t *testing.T) {
	for _, tc := range []struct {
		name     string
		external bool
		edit     func(*settingsDialog)
	}{
		{"confirmation", false, func(d *settingsDialog) { setChecked(d.alwaysConfirm, true) }},
		{"timeout", false, func(d *settingsDialog) { setWindowText(d.confirmTimeout, "30s") }},
		{"lifetime", false, func(d *settingsDialog) { setWindowText(d.defaultLifetime, "3h") }},
		{"audit", false, func(d *settingsDialog) { setChecked(d.auditLog, true) }},
		{"pipe", true, func(d *settingsDialog) { setWindowText(d.pipe, "another-agent") }},
		{"connect timeout", true, func(d *settingsDialog) { setWindowText(d.timeout, "8s") }},
		{"log only from embedded", false, nil},
		{"log only from external", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			saved := config.Default()
			wantReview := "confirmation"
			if tc.external {
				if err := config.Save(path, saved); err != nil {
					t.Fatal(err)
				}
				d.tray.SetBackend(b, testRunningConfig(t, path))
				if err := d.load(); err != nil {
					t.Fatal(err)
				}
				saved.Backend.Type = config.BackendEmbedded
				wantReview = "pipe"
			}
			before := d.tray.running
			setAutoStartEnabled = func(bool) error { t.Fatal("unexpected registration write"); return nil }
			comboSelect(d.logLevel, 0)
			if tc.edit != nil {
				tc.edit(d)
				setChecked(d.autoStart, true)
			}
			pending := d.values()
			if err := config.Save(path, saved); err != nil {
				t.Fatal(err)
			}
			err := d.applyChanges()
			if tc.edit != nil {
				if err == nil || !strings.Contains(err.Error(), "backend") || !strings.Contains(err.Error(), wantReview) {
					t.Fatalf("missing backend conflict guidance: %v", err)
				}
				if d.values() != pending || d.loaded == pending {
					t.Fatal("lost pending edits or marked them saved")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				saved.Logging.Level = "debug"
				if d.values().BackendType != saved.Backend.Type {
					t.Fatal("new backend was not loaded")
				}
			}
			if got, err := config.Load(path); err != nil || got != saved {
				t.Fatalf("unexpected configuration after Apply: %+v, %v", got, err)
			}
			if b.updates != 0 || d.tray.running != before {
				t.Fatal("Apply changed the running backend")
			}
			checkSettingsMenu(t, d, true, false)
			checkKeyGuard(t, d, errSavedTarget)
		})
	}
}

func saveEditedSettings(t *testing.T, path string, cfg config.Config) []byte {
	t.Helper()
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Preserve a comment to detect unintended rewrites and verify rollback.
	data = append([]byte("# editor comment\r\n"), data...)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

// A registration read can complete after an editor has already saved the file.
func TestSettingsEditorSaveDuringApply(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		log, registration, fail, policy bool
	}{
		{name: "log only", log: true},
		{name: "registration only", registration: true},
		{name: "both", log: true, registration: true},
		{name: "registration fails", registration: true, fail: true},
		{name: "both with rollback", log: true, registration: true, fail: true},
		{name: "matching policy", registration: true, policy: true},
		{name: "matching policy with log", log: true, registration: true, policy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Backend.AlwaysConfirm, cfg.Backend.AuditLog = true, true
			var editorFile []byte
			autoStartEnabled = func() (bool, error) {
				if editorFile == nil {
					editorFile = saveEditedSettings(t, path, cfg)
				}
				return registered, nil
			}
			var writes int
			writeFailure := errors.New("registration failed")
			setAutoStartEnabled = func(enabled bool) error {
				writes++
				if tc.fail {
					return writeFailure
				}
				registered = enabled
				return nil
			}
			if tc.log {
				comboSelect(d.logLevel, 0)
			}
			setChecked(d.autoStart, tc.registration)
			setChecked(d.alwaysConfirm, tc.policy)
			err = d.applyChanges()
			if (tc.fail && !errors.Is(err, writeFailure)) || (!tc.fail && err != nil) {
				t.Fatalf("Apply error = %v", err)
			}
			if tc.log && !tc.fail {
				cfg.Logging.Level = "debug"
			} else {
				data, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(data, editorFile) {
					t.Fatalf("editor bytes changed: %v", err)
				}
			}
			if got, err := config.Load(path); err != nil || got != cfg {
				t.Fatalf("lost editor settings: %+v, %v", got, err)
			}
			wantWrites := 0
			if tc.registration {
				wantWrites = 1
			}
			wantUpdates, wantGuard := 0, errSavedTarget
			if tc.policy {
				wantUpdates, wantGuard = 1, nil
			}
			if writes != wantWrites || registered != (tc.registration && !tc.fail) || b.updates != wantUpdates ||
				d.tray.running.AlwaysConfirm != tc.policy || d.tray.running.AuditLog || d.policyNotice != "" {
				t.Fatalf("writes=%d registered=%v live updates=%d", writes, registered, b.updates)
			}
			if v := d.values(); v.AutoStart != registered || !v.AlwaysConfirm || !v.AuditLog || v.LogLevel != cfg.Logging.Level {
				t.Fatalf("stale controls: %+v", v)
			}
			if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
				t.Fatalf("unexpected files: %v, %v", entries, err)
			}
			checkSettingsMenu(t, d, true, registered)
			checkKeyGuard(t, d, wantGuard)
		})
	}
}

func TestSettingsFileRefreshFailure(t *testing.T) {
	registered := true
	d, b := hiddenSettings(t, &registered)
	path := d.tray.configPath
	// Make the committed file unavailable only during the refresh.
	setAutoStartEnabled = func(enabled bool) error {
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		registered = enabled
		return nil
	}
	setChecked(d.pageant, false)
	setChecked(d.autoStart, false)
	setChecked(d.alwaysConfirm, true)
	pending := d.values()
	err := d.applyChanges()
	var warning *settingsRefreshWarning
	if !errors.As(err, &warning) || !errors.Is(err, os.ErrNotExist) ||
		!strings.Contains(err.Error(), "Start with Windows was disabled") ||
		!strings.Contains(err.Error(), "confirmation for every signature") {
		t.Fatalf("missing post-save warning: %v", err)
	}
	if registered || d.values() != pending || d.loaded != pending || b.updates != 1 || !b.last.AlwaysConfirm {
		t.Fatal("failed refresh did not preserve the committed values")
	}
	checkSettingsMenu(t, d, false, false)
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if err := d.applyChanges(); err != nil || b.updates != 1 || !testRunningConfig(t, path).AlwaysConfirm {
		t.Fatalf("unexpected retry result: %v", err)
	}
}

func TestSettingsRegistrationReadFailure(t *testing.T) {
	for _, failAt := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("read %d", failAt), func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			setChecked(d.alwaysConfirm, true)
			if err := d.applyChanges(); err != nil {
				t.Fatal(err)
			}
			var reads, writes int
			readFailure := errors.New("temporary registration read failure")
			autoStartEnabled = func() (bool, error) {
				reads++
				if reads == failAt {
					return false, readFailure
				}
				return registered, nil
			}
			setAutoStartEnabled = func(enabled bool) error {
				writes++
				registered = enabled
				return nil
			}
			setChecked(d.alwaysConfirm, false)
			setChecked(d.autoStart, true)
			pending := d.values()
			err := d.applyChanges()
			var warning *settingsRefreshWarning
			if errors.As(err, &warning) != (failAt == 2) {
				t.Fatalf("unexpected commit status on registration read %d: %v", failAt, err)
			}
			switch failAt {
			case 1:
				if !errors.Is(err, readFailure) || d.values() != pending || d.loaded == pending || writes != 0 || registered ||
					b.updates != 1 || !d.tray.running.AlwaysConfirm || !testRunningConfig(t, d.tray.configPath).AlwaysConfirm {
					t.Fatalf("pre-save error discarded pending changes or committed them: %v", err)
				}
				checkSettingsMenu(t, d, true, false)
				if err := d.applyChanges(); err != nil {
					t.Fatal(err)
				}
			case 2:
				if !errors.Is(err, readFailure) || !strings.Contains(err.Error(), "saved") ||
					!strings.Contains(err.Error(), "Start with Windows was enabled") ||
					!strings.Contains(err.Error(), "running agent now requires confirmation only for keys") {
					t.Fatalf("missing post-save warning: %v", err)
				}
			case 3:
				if err != nil || reads != 2 {
					t.Fatalf("tray re-read the registration: reads=%d err=%v", reads, err)
				}
			}
			check := func() {
				t.Helper()
				if !registered || writes != 1 || b.updates != 2 || b.last.AlwaysConfirm || d.tray.running.AlwaysConfirm || testRunningConfig(t, d.tray.configPath).AlwaysConfirm ||
					d.values() != pending || d.loaded != pending {
					t.Fatalf("inconsistent Apply: controls=%+v registered=%v writes=%d updates=%d", d.values(), registered, writes, b.updates)
				}
				checkSettingsMenu(t, d, true, true)
			}
			check()
			if failAt == 3 {
				if err := d.applyChanges(); !errors.Is(err, readFailure) {
					t.Fatalf("retry error = %v", err)
				}
				check()
			}
			if err := d.applyChanges(); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}
