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

func finishSettingsWriter(t *testing.T, writer *os.File, editor []byte) {
	t.Helper()
	if err := writer.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(editor); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

// Dispatch a real Apply or OK command and capture only the modal message.
func submitSettings(t *testing.T, d *settingsDialog, command, wantIcon uintptr) error {
	t.Helper()
	show := showSettingsMessage
	defer func() { showSettingsMessage = show }()
	var message error
	var icon uintptr
	showSettingsMessage = func(_ uintptr, _ string, err error, style uintptr) {
		message, icon = err, style
	}
	sendMessage.Call(d.hwnd, wmCommand, command, 0)
	if (message == nil) != (wantIcon == 0) || icon != wantIcon {
		t.Fatalf("command %d displayed %v with icon %d, want icon %d", command, message, icon, wantIcon)
	}
	return message
}

func reopenSettings(t *testing.T, closed *settingsDialog) *settingsDialog {
	t.Helper()
	if closed.hwnd != 0 {
		t.Fatal("OK should close after acknowledging the warning")
	}
	d := &settingsDialog{tray: closed.tray, m: newMetrics()}
	settingsDlg = d
	t.Cleanup(d.close)
	if err := d.create(0); err != nil {
		t.Fatal(err)
	}
	return d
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
	writer := holdSettingsWriter(t, path)
	setChecked(d.alwaysConfirm, true)
	setChecked(d.autoStart, true)
	err := submitSettings(t, d, idOK, mbIconError)
	var installed *config.InstalledError
	if d.hwnd == 0 || !errors.As(err, &installed) || !strings.Contains(err.Error(), "running agent") || !strings.Contains(err.Error(), "Start with Windows was not changed") ||
		!strings.Contains(err.Error(), installed.RecoveryPath) {
		t.Fatalf("expected partial save with both statuses and recovery path: %v", err)
	}
	// The editor finishes saving a different version to the displaced file.
	editor := []byte("version = 1\n[backend]\ntype = 'embedded'\naudit_log = true\n[logging]\nlevel = 'info'\n")
	finishSettingsWriter(t, writer, editor)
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
		err := submitSettings(t, d, command, mbIconWarning)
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
	d = reopenSettings(t, d)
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

func TestSettingsConsecutiveLateConflicts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		archiveFirst bool
		editPolicy   bool
	}{
		{"log level", false, false},
		{"log level after archiving", true, false},
		{"confirmation timeout", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			path := d.tray.configPath
			running := d.tray.running
			conflict := func(editor []byte) string {
				t.Helper()
				writer := holdSettingsWriter(t, path)
				err := submitSettings(t, d, idApply, mbIconError)
				var installed *config.InstalledError
				if !errors.As(err, &installed) || !strings.Contains(err.Error(), installed.RecoveryPath) {
					t.Fatalf("missing displaced version: %v", err)
				}
				finishSettingsWriter(t, writer, editor)
				return installed.RecoveryPath
			}
			setChecked(d.alwaysConfirm, true)
			first := []byte("version = 1\n[backend]\ntype = 'embedded'\n[logging]\nlevel = 'warn'\n")
			oldPath := conflict(first)
			firstPath := oldPath
			if tc.archiveFirst {
				firstPath = filepath.Join(filepath.Dir(path), "archived.toml")
				if err := os.Rename(oldPath, firstPath); err != nil {
					t.Fatal(err)
				}
			}
			if tc.editPolicy {
				setWindowText(d.confirmTimeout, "30s")
			} else {
				comboSelect(d.logLevel, 0)
			}
			second := []byte("version = 1\n[backend]\ntype = 'embedded'\nconfirm_timeout = '47s'\naudit_log = true\n[logging]\nlevel = 'info'\n")
			latestPath := conflict(second)
			if latestPath == oldPath {
				t.Fatal("reused the first recovery path")
			}
			cfg, err := config.Load(path)
			if err != nil || !cfg.Backend.AlwaysConfirm || cfg.Backend.AuditLog ||
				(tc.editPolicy && cfg.Backend.ConfirmTimeout != "30s") || (!tc.editPolicy && cfg.Logging.Level != "debug") {
				t.Fatalf("unexpected active settings after the second conflict: %v", err)
			}
			// A comment detects any unexpected re-encode on an unchanged retry.
			active, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			active = append([]byte("# reviewed\r\n"), active...)
			if err := os.WriteFile(path, active, 0600); err != nil {
				t.Fatal(err)
			}
			checkCopies := func() {
				t.Helper()
				for file, want := range map[string][]byte{firstPath: first, latestPath: second} {
					if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
						t.Fatal("lost a displaced version")
					}
				}
			}
			for _, command := range []uintptr{idApply, idOK} {
				checkKeyGuard(t, d, errSavedTarget)
				err := submitSettings(t, d, command, mbIconWarning)
				var pending *pendingPolicyWarning
				if !errors.As(err, &pending) || !strings.Contains(err.Error(), latestPath) || strings.Contains(err.Error(), oldPath) {
					t.Errorf("retry did not identify the latest recovery copy: %v", err)
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, active) || b.updates != 0 || d.tray.running != running {
					t.Fatal("unchanged retry repeated a save or applied a policy")
				}
				checkCopies()
				if command == idApply {
					d.close()
					d = reopenSettings(t, d)
				}
			}
			d = reopenSettings(t, d)
			setChecked(d.alwaysConfirm, running.AlwaysConfirm)
			setWindowText(d.confirmTimeout, running.ConfirmTimeout.String())
			submitSettings(t, d, idApply, 0)
			if b.updates != 0 || d.policyNotice != "" || d.tray.policyPending || d.tray.policyRecovery != "" {
				t.Fatal("reconciliation changed the live policy or left stale guidance")
			}
			checkCopies()
			checkKeyGuard(t, d, nil)
		})
	}
}

func TestSettingsLogConflictDoesNotPromoteFilePolicy(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	path := d.tray.configPath
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Backend.AlwaysConfirm = true
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	writer := holdSettingsWriter(t, path)
	comboSelect(d.logLevel, 0)
	var installed *config.InstalledError
	if err := d.applyChanges(); !errors.As(err, &installed) {
		t.Fatalf("missing log-level conflict: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	submitSettings(t, d, idApply, 0)
	if b.updates != 0 || d.tray.running.AlwaysConfirm || !isChecked(d.alwaysConfirm) ||
		d.tray.policyPending || d.tray.policyRecovery != "" {
		t.Fatal("a file-only policy was treated as a Settings policy edit")
	}
	checkKeyGuard(t, d, errSavedTarget)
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

	// Moving the copy after review must not hide the pending policy or
	// leave a link to a file that no longer exists.
	if err := os.Rename(installed.RecoveryPath, installed.RecoveryPath+".reviewed"); err != nil {
		t.Fatal(err)
	}
	autoStartEnabled = func() (bool, error) { return registered, nil }
	err = submitSettings(t, d, idApply, mbIconWarning)
	if !strings.Contains(err.Error(), "on in the running agent") || strings.Contains(err.Error(), "recovery") {
		t.Fatalf("unexpected guidance after moving the copy: %v", err)
	}
}

// Exclude every other open of the saved file, like an exclusive reader.
func holdExclusiveSettingsFile(t *testing.T, path string) *os.File {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// A failed refresh that cannot read config.toml must not present its stale
// fallback as the saved policy, even when that fallback differs from the
// running agent. Only a successful read can confirm or contradict it.
func TestSettingsStaleFallbackPolicyNotice(t *testing.T) {
	const unverifiedNotice = "The saved signing policy could not be verified."
	for _, tc := range []struct {
		name    string
		running bool
		saved   string
	}{
		{"enable confirmation", false, "on in config.toml and off in the running agent"},
		{"disable confirmation", true, "off in config.toml and on in the running agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			if tc.running {
				setChecked(d.alwaysConfirm, true)
				if err := d.applyChanges(); err != nil {
					t.Fatal(err)
				}
			}
			path := d.tray.configPath
			running, updates := d.tray.running, b.updates
			const recovery = "retained-recovery.toml"
			d.tray.policyRecovery = recovery

			// The registration write fails after the policy was saved, and an
			// exclusive reader blocks the refresh that follows the failure.
			var reader *os.File
			writeErr := errors.New("registration unavailable")
			setAutoStartEnabled = func(bool) error {
				reader = holdExclusiveSettingsFile(t, path)
				return writeErr
			}
			setChecked(d.alwaysConfirm, !tc.running)
			setChecked(d.autoStart, true)
			err := d.applyChanges()
			if err == nil || !errors.Is(err, writeErr) || !strings.Contains(err.Error(), unverifiedNotice) ||
				strings.Contains(err.Error(), "Always confirm is") {
				t.Fatalf("stale fallback was reported as the saved policy: %v", err)
			}
			if !d.tray.policyPending || d.tray.policyRecovery != recovery || d.policyNotice != unverifiedNotice ||
				!strings.Contains(windowText(d.backendNote), unverifiedNotice) {
				t.Fatal("unverified refresh dropped the pending policy or recovery path")
			}
			if registered || b.updates != updates || d.tray.running != running {
				t.Fatal("unverified refresh changed registration or the running policy")
			}

			// Once the file is readable, the saved policy is compared again.
			if reader == nil {
				t.Fatal("registration hook did not block the file")
			}
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			err = submitSettings(t, d, idApply, mbIconWarning)
			var pending *pendingPolicyWarning
			if !errors.As(err, &pending) || !strings.Contains(err.Error(), tc.saved) ||
				strings.Contains(err.Error(), unverifiedNotice) || !d.tray.policyPending {
				t.Fatalf("subsequent real disagreement was not reported: %v", err)
			}
			checkKeyGuard(t, d, errSavedTarget)

			// An editor now saves the policy that matches the running agent.
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Backend.AlwaysConfirm = tc.running
			saveEditedSettings(t, path, cfg)
			submitSettings(t, d, idApply, 0)
			if d.policyNotice != "" || d.tray.policyPending || d.tray.policyRecovery != "" ||
				b.updates != updates || d.tray.running != running || registered {
				t.Fatal("subsequent agreement left stale guidance or changed the running policy")
			}
			checkKeyGuard(t, d, nil)
		})
	}
}

func TestSettingsRegistrationRollbackNotice(t *testing.T) {
	for _, tc := range []struct {
		name     string
		running  bool
		rollback string
	}{
		{"enable confirmation", false, "editor"},
		{"disable confirmation", true, "editor"},
		{"read only", false, "readonly"},
		{"unavailable during refresh", false, "moved"},
		{"restored", false, "success"},
		{"matching enable without write", false, "matching"},
		{"matching disable without write", true, "matching"},
		{"matching enable with rollback", false, "restore editor"},
		{"matching disable with rollback", true, "restore editor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			if tc.running {
				setChecked(d.alwaysConfirm, true)
				if err := d.applyChanges(); err != nil {
					t.Fatal(err)
				}
			}
			path := d.tray.configPath
			updates := b.updates
			var writes int
			var saved []byte
			writeErr := errors.New("registration failed")
			setAutoStartEnabled = func(enabled bool) error {
				writes++
				if writes > 1 {
					registered = enabled
					return nil
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if saved != nil {
					if bytes.Equal(data, saved) != (tc.rollback == "matching") {
						return errors.New("unexpected file state before registration")
					}
					return writeErr
				}
				saved = data
				switch tc.rollback {
				case "editor":
					saved = append([]byte("# editor change\r\n"), data...)
					if err := os.WriteFile(path, saved, 0600); err != nil {
						return err
					}
				case "readonly":
					if err := os.Chmod(path, 0400); err != nil {
						return err
					}
					t.Cleanup(func() { _ = os.Chmod(path, 0600) })
				case "moved":
					if err := os.Rename(path, path+".tmp"); err != nil {
						return err
					}
				}
				return writeErr
			}
			setChecked(d.alwaysConfirm, !tc.running)
			setChecked(d.autoStart, true)
			if tc.rollback == "matching" || tc.rollback == "restore editor" {
				// Before Apply reads its snapshot, another editor saves the same
				// confirmation choice plus a file-only change. Only a separate
				// log-level edit should require a write and subsequent rollback.
				if tc.rollback == "restore editor" {
					comboSelect(d.logLevel, 0)
				}
				cfg, err := config.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Backend.AlwaysConfirm = !tc.running
				cfg.Backend.AuditLog = true
				saved = saveEditedSettings(t, path, cfg)
			}
			err := submitSettings(t, d, idOK, mbIconError)
			var installed *config.InstalledError
			if d.hwnd == 0 || writes != 1 || !errors.Is(err, writeErr) || errors.As(err, &installed) || d.tray.policyRecovery != "" {
				t.Fatalf("unexpected registration failure: %v", err)
			}
			if tc.rollback == "success" {
				if d.policyNotice != "" || isChecked(d.alwaysConfirm) || b.updates != updates || registered {
					t.Fatal("successful rollback left a pending policy or changed live settings")
				}
				checkKeyGuard(t, d, nil)
				submitSettings(t, d, idOK, 0)
				return
			}
			switch tc.rollback {
			case "readonly":
				if err := os.Chmod(path, 0600); err != nil {
					t.Fatal(err)
				}
			case "moved":
				if err := os.Rename(path+".tmp", path); err != nil {
					t.Fatal(err)
				}
			}
			want := "on in config.toml and off in the running agent"
			if tc.running {
				want = "off in config.toml and on in the running agent"
			}
			// While the file is unavailable, no difference can be confirmed.
			initial, inline := want, want
			if tc.rollback == "moved" {
				initial, inline = "could not be verified", "could not be verified"
			}
			if !strings.Contains(err.Error(), initial) {
				t.Errorf("initial error omitted the inactive policy: %v", err)
			}
			check := func(wantRegistration bool) {
				t.Helper()
				if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, saved) {
					t.Fatal("rollback or retry overwrote the installed file")
				}
				if testRunningConfig(t, path).AlwaysConfirm == tc.running || isChecked(d.alwaysConfirm) == tc.running ||
					d.tray.running.AlwaysConfirm != tc.running || d.tray.running.AuditLog || b.updates != updates ||
					registered != wantRegistration || isChecked(d.autoStart) != wantRegistration {
					t.Fatal("unexpected saved, running or registration state")
				}
				if note := windowText(d.backendNote); !strings.Contains(note, inline) || strings.Contains(note, "both files") {
					t.Errorf("wrong inline notice: %q", note)
				}
				checkSettingsMenu(t, d, true, wantRegistration)
				checkKeyGuard(t, d, errSavedTarget)
			}
			retry := func(command uintptr, wantStatus string) {
				t.Helper()
				err := submitSettings(t, d, command, mbIconWarning)
				var pending *pendingPolicyWarning
				if !errors.As(err, &pending) || !strings.Contains(err.Error(), want) ||
					!strings.Contains(err.Error(), wantStatus) || strings.Contains(strings.ToLower(err.Error()), "recovery") {
					t.Fatalf("incorrect pending policy or nonexistent recovery copy: %v", err)
				}
			}
			check(false)
			// The first successful retry reads the restored file again.
			inline = want
			retry(idApply, "Start with Windows is off")
			retry(idOK, "Start with Windows is off")
			if writes != 1 {
				t.Fatal("OK repeated registration")
			}
			d = reopenSettings(t, d)
			check(false)
			setChecked(d.autoStart, true)
			retry(idApply, "Start with Windows is on")
			check(true)
			setChecked(d.alwaysConfirm, tc.running)
			submitSettings(t, d, idApply, 0)
			if d.policyNotice != "" || b.updates != updates || writes != 2 || !registered {
				t.Fatal("reconciliation left a stale notice or repeated a side effect")
			}
			checkKeyGuard(t, d, nil)
		})
	}
}
