//go:build windows

package tray

import (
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
