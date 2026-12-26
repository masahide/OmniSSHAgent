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

// An editor sharing the file for deletion allows ReplaceFileW to move the
// original, but its open write handle prevents discarding the recovery copy.
func holdSettingsWriter(t *testing.T, path string) *os.File {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestSettingsLateSaveConflict(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	path := d.tray.configPath
	var writes int
	setAutoStartEnabled = func(enabled bool) error {
		writes++
		registered = enabled
		return nil
	}
	// Dispatch real Apply and OK commands, capturing only the modal message.
	show := showSettingsMessage
	t.Cleanup(func() { showSettingsMessage = show })
	submit := func(command, wantIcon uintptr) error {
		t.Helper()
		var message error
		var icon uintptr
		showSettingsMessage = func(_ uintptr, _ string, err error, style uintptr) {
			message, icon = err, style
		}
		sendMessage.Call(d.hwnd, wmCommand, command, 0)
		if message == nil || icon != wantIcon {
			t.Fatalf("command %d displayed %v with icon %d", command, message, icon)
		}
		return message
	}
	writer := holdSettingsWriter(t, path)
	setChecked(d.alwaysConfirm, true)
	setChecked(d.autoStart, true)
	err := submit(idOK, mbIconError)
	var installed *config.InstalledError
	if d.hwnd == 0 || !errors.As(err, &installed) || !strings.Contains(err.Error(), "running agent") || !strings.Contains(err.Error(), "Start with Windows was not changed") ||
		!strings.Contains(err.Error(), installed.RecoveryPath) {
		t.Fatalf("expected partial save with both statuses and recovery path: %v", err)
	}
	// The editor finishes saving a different version to the displaced file.
	editor := []byte("version = 1\n[backend]\ntype = 'embedded'\naudit_log = true\n[logging]\nlevel = 'info'\n")
	if err := writer.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(editor); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	// A fresh comment also detects an unwanted re-encode on retry.
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	original = append([]byte("# reviewed\r\n"), original...)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(wantRegistration bool) {
		t.Helper()
		active := testRunningConfig(t, path)
		if !active.AlwaysConfirm || active.AuditLog || !isChecked(d.alwaysConfirm) || isChecked(d.auditLog) ||
			b.updates != 0 || d.tray.running.AlwaysConfirm || registered != wantRegistration || isChecked(d.autoStart) != wantRegistration {
			t.Fatalf("unexpected saved, running or registration state: registered=%v updates=%d", registered, b.updates)
		}
		if !strings.Contains(windowText(d.backendNote), "off in the running agent") {
			t.Fatal("missing inline notice")
		}
		if current, err := os.ReadFile(path); err != nil || !bytes.Equal(original, current) {
			t.Fatal("completed replacement was repeated")
		}
		if got, err := os.ReadFile(installed.RecoveryPath); err != nil || !bytes.Equal(got, editor) {
			t.Fatal("lost editor save")
		}
		if copies, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".config-recovery-*")); err != nil || len(copies) != 1 {
			t.Fatalf("unexpected recovery copies %v", copies)
		}
		checkSettingsMenu(t, d, true, wantRegistration)
		checkKeyGuard(t, d, errSavedTarget)
	}
	check(false)
	if writes != 0 {
		t.Fatal("registration changed after partial save")
	}
	retry := func(command uintptr, wantStatus string) {
		t.Helper()
		err := submit(command, mbIconWarning)
		var warning *pendingPolicyWarning
		if !errors.As(err, &warning) || !strings.Contains(err.Error(), installed.RecoveryPath) ||
			!strings.Contains(err.Error(), "off in the running agent") || !strings.Contains(err.Error(), wantStatus) {
			t.Fatalf("retry did not report the pending policy: %v", err)
		}
	}
	retry(idApply, "Start with Windows is off")
	check(false)
	setChecked(d.autoStart, true)
	retry(idApply, "Start with Windows is on")
	check(true)
	retry(idOK, "Start with Windows is on")
	if d.hwnd != 0 {
		t.Fatal("OK should close after acknowledging the warning")
	}
	d = &settingsDialog{tray: d.tray, m: newMetrics()}
	settingsDlg = d
	t.Cleanup(d.close)
	if err := d.create(0); err != nil {
		t.Fatal(err)
	}
	check(true)
	retry(idApply, "Start with Windows is on")
	if writes != 1 {
		t.Fatalf("registration writes = %d", writes)
	}
	// Reconcile the saved version with the running policy. No live update
	// or second registration write is needed and the key guard clears.
	setChecked(d.alwaysConfirm, false)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	if b.updates != 0 || writes != 1 || d.policyNotice != "" || d.tray.policyRecovery != "" {
		t.Fatal("stale recovery status or repeated side effect")
	}
	checkKeyGuard(t, d, nil)
}

func TestSettingsLateConflictWithRegistrationRefreshFailure(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	setChecked(d.alwaysConfirm, true)
	if err := d.applyChanges(); err != nil {
		t.Fatal(err)
	}
	writer := holdSettingsWriter(t, d.tray.configPath)
	setChecked(d.alwaysConfirm, false)
	var installed *config.InstalledError
	if err := d.applyChanges(); !errors.As(err, &installed) {
		t.Fatalf("missing late conflict: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	// A later registration succeeds, then the shared refresh fails. Report
	// both outcomes and keep the still-active confirmation requirement.
	readErr := errors.New("registration unavailable")
	setAutoStartEnabled = func(value bool) error {
		registered = value
		autoStartEnabled = func() (bool, error) { return false, readErr }
		return nil
	}
	setChecked(d.autoStart, true)
	err := d.applyChanges()
	var refreshed *settingsRefreshWarning
	if !errors.As(err, &refreshed) || !errors.Is(err, readErr) ||
		!strings.Contains(err.Error(), "Start with Windows was enabled") ||
		!strings.Contains(err.Error(), "on in the running agent") || !strings.Contains(err.Error(), installed.RecoveryPath) {
		t.Fatalf("incomplete status on refresh failure: %v", err)
	}
	if !registered || !isChecked(d.autoStart) || isChecked(d.alwaysConfirm) || b.updates != 1 || !b.last.AlwaysConfirm {
		t.Fatal("registration retry changed the running policy or displayed the wrong values")
	}
	checkSettingsMenu(t, d, true, true)
	checkKeyGuard(t, d, errSavedTarget)
}
