//go:build windows

package tray

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/masahide/OmniSSHAgent/internal/config"
)

// Use a hidden dialog and menu. testTray restores both registry hooks.
func hiddenSettings(t *testing.T, registered *bool) (*settingsDialog, *livePolicyRecorder) {
	t.Helper()
	cfg := config.Default()
	cfg.Backend.Type = config.BackendEmbedded
	b := &livePolicyRecorder{}
	tr := testTray(t, cfg, b)
	autoStartEnabled = func() (bool, error) { return *registered, nil }
	menu, _, err := createPopupMenu.Call()
	if menu == 0 {
		t.Fatal(err)
	}
	t.Cleanup(func() { destroyMenu.Call(menu) })
	tr.menu = menu
	for _, item := range requiredMenuEntries() {
		if err := appendMenuItem(menu, item.flags, item.id, item.text); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.applyMenuChecks(); err != nil {
		t.Fatal(err)
	}
	d := &settingsDialog{tray: tr, m: newMetrics()}
	settingsDlg = d
	t.Cleanup(func() { d.close(); settingsDlg = nil })
	if err := d.create(0); err != nil {
		t.Fatal(err)
	}
	return d, b
}

func checkSettingsMenu(t *testing.T, d *settingsDialog, pageant, autoStart bool) {
	t.Helper()
	getMenuState := user32.NewProc("GetMenuState")
	for id, want := range map[uintptr]bool{menuPageant: pageant, menuAutoStart: autoStart} {
		state, _, _ := getMenuState.Call(d.tray.menu, id, 0)
		if uint32(state) == 0xffffffff || (state&mfChecked != 0) != want {
			t.Fatalf("menu item %d state=%x, want checked=%v", id, state, want)
		}
	}
}

func TestSettingsApplyUpdatesOnlyChangedRegistration(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	writes := 0
	setAutoStartEnabled = func(enabled bool) error {
		writes++
		registered = enabled
		return nil
	}
	setChecked(d.alwaysConfirm, true)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	if writes != 0 || !b.last.AlwaysConfirm || !testRunningConfig(t, d.tray.configPath).AlwaysConfirm {
		t.Fatal("a policy edit should update only the saved and running policy")
	}
	setChecked(d.autoStart, true)
	setChecked(d.pageant, false)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	if !registered || writes != 1 {
		t.Fatalf("registered=%v writes=%d", registered, writes)
	}
	checkSettingsMenu(t, d, false, true)
	// A subsequent unrelated edit must preserve an external change.
	registered = false
	comboSelect(d.logLevel, 0)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	if registered || isChecked(d.autoStart) || writes != 1 {
		t.Fatal("unrelated Apply overwrote an external registration change")
	}
	checkSettingsMenu(t, d, false, false)
}

func TestSettingsApplyFailure(t *testing.T) {
	for _, failure := range []string{"validation", "file", "registry", "rollback"} {
		t.Run(failure, func(t *testing.T) {
			registered := true
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			original = append([]byte("# Keep this comment.\r\n"), original...)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			makeReadOnly := func() {
				if err := os.Chmod(path, 0400); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
			}
			setChecked(d.autoStart, false)
			setChecked(d.pageant, false)
			setChecked(d.alwaysConfirm, true)
			comboSelect(d.logLevel, 0)
			switch failure {
			case "validation":
				setWindowText(d.confirmTimeout, "0s")
			case "file":
				makeReadOnly()
			}
			registryErr := errors.New("registry write failed")
			writes := 0
			setAutoStartEnabled = func(bool) error {
				writes++
				if failure == "rollback" {
					makeReadOnly()
				}
				return registryErr
			}
			err = d.applyChanges()
			if err == nil || b.updates != 0 || d.tray.running.AlwaysConfirm {
				t.Fatalf("err=%v live updates=%d", err, b.updates)
			}
			if failure == "registry" || failure == "rollback" {
				if writes != 1 || !errors.Is(err, registryErr) {
					t.Fatalf("registry writes=%d err=%v", writes, err)
				}
			} else if writes != 0 {
				t.Fatal("registry changed before validation and file save succeeded")
			}
			saved := failure == "rollback"
			if saved && (!strings.Contains(err.Error(), "config.toml was saved") || !strings.Contains(err.Error(), "previous settings")) {
				t.Fatalf("missing partial save warning: %v", err)
			}
			if failure != "validation" {
				v := d.values()
				if !v.AutoStart || v.PageantEnabled == saved || v.AlwaysConfirm != saved {
					t.Fatalf("controls do not reflect persisted values: %+v", v)
				}
			}
			checkSettingsMenu(t, d, !saved, true)
			d.close()
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !saved && !bytes.Equal(original, after) {
				t.Fatal("failed Apply changed the original file")
			}
			if testRunningConfig(t, path).AlwaysConfirm != saved || !registered {
				t.Fatal("closing Settings changed the persisted state")
			}
		})
	}
}

func TestSettingsRetryAfterRegistryFailure(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	setAutoStartEnabled = func(bool) error { return errors.New("registry unavailable") }
	setChecked(d.autoStart, true)
	setChecked(d.alwaysConfirm, true)
	if err := d.applyChanges(); err == nil || b.updates != 0 {
		t.Fatalf("failed apply: err=%v updates=%d", err, b.updates)
	}
	setAutoStartEnabled = func(enabled bool) error { registered = enabled; return nil }
	setChecked(d.autoStart, true)
	setChecked(d.alwaysConfirm, true)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	if !registered || b.updates != 1 || !b.last.AlwaysConfirm || !testRunningConfig(t, d.tray.configPath).AlwaysConfirm {
		t.Fatal("retry did not commit the registration, file and running policy together")
	}
	checkSettingsMenu(t, d, true, true)
}

func TestSettingsAuditChangeRequiresRestart(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	if isChecked(d.auditLog) || !enabled(d.auditLog) {
		t.Fatal("embedded logging should start unchecked and available")
	}
	setChecked(d.auditLog, true)
	setChecked(d.alwaysConfirm, true)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	saved := testRunningConfig(t, d.tray.configPath)
	if !saved.AuditLog || d.tray.running.AuditLog || !b.last.AlwaysConfirm || !sameKeyTarget(saved, d.tray.running) {
		t.Fatal("audit selection should persist while confirmation changes apply live")
	}
	if err := d.load(); err != nil || !isChecked(d.auditLog) {
		t.Fatalf("audit setting did not survive reload: %v", err)
	}
	comboSelect(d.backendType, 0)
	d.updateBackendControls()
	if enabled(d.auditLog) {
		t.Fatal("Windows OpenSSH must not offer embedded audit logging")
	}
}
