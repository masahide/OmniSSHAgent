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

// A blocked first read defers comparison. A failing validation on the next
// attempt must leave the draft's baseline available for the eventual retry.
func TestSettingsConflictInvalidRetry(t *testing.T) {
	var registered bool
	d, b := hiddenSettings(t, &registered)
	setChecked(d.alwaysConfirm, true)
	comboSelect(d.logLevel, 0)
	editor := conflictBeforeSave(t, d, 2, func(latest *config.Config) {
		latest.Backend.AlwaysConfirm = true
		latest.Logging.Level = "bad-level"
	})
	release := blockConflictRefresh(t, d, editor)
	submitSettings(t, d, idApply, mbIconError)
	release()
	setWindowText(d.confirmTimeout, "0s")
	draft, original := d.values(), d.loaded
	err := submitSettings(t, d, idOK, mbIconError)
	if !strings.Contains(err.Error(), "backend.confirm_timeout") || d.values() != draft || d.loaded != original || editor.attempts != 2 || b.updates != 0 {
		t.Fatalf("validation failure consumed the interrupted draft: %v", err)
	}
	setWindowText(d.confirmTimeout, original.ConfirmTimeout)
	submitSettings(t, d, idOK, mbIconWarning)
	if b.updates != 0 || d.tray.running.AlwaysConfirm || editor.attempts != 3 {
		t.Fatal("correcting the draft activated the editor's choice or repeated a save")
	}
}

// Acquire an exclusive handle only after the production comparison reports
// the second conflict. The next explicit attempt can read the file again.
func blockConflictRefresh(t *testing.T, d *settingsDialog, editor *settingsConflictEditor) func() {
	t.Helper()
	var reader *os.File
	save := d.saveWithRollback
	d.saveWithRollback = func(s config.Snapshot, cfg config.Config) (func() error, error) {
		rollback, err := save(s, cfg)
		if editor.attempts == 2 && errors.Is(err, config.ErrConfigChanged) {
			reader = holdSettingsReader(t, d.tray.configPath, 0)
		}
		return rollback, err
	}
	return func() {
		t.Helper()
		d.saveWithRollback = save
		if reader == nil {
			t.Fatal("expected a second conflict before blocking the refresh")
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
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
			var release func()
			if tc.locked {
				release = blockConflictRefresh(t, d, editor)
			}
			first := submitSettings(t, d, idOK, mbIconError)
			if !errors.Is(first, config.ErrConfigChanged) || editor.attempts != 2 || d.values() != draft || b.updates != 0 {
				t.Fatalf("unexpected result after conflict: %v", first)
			}
			if tc.locked {
				if !strings.Contains(first.Error(), "could not be verified") {
					t.Fatal("missing verification warning")
				}
				release()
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

// A valid snapshot can agree with the running agent while the user's
// draft is invalid. A later editor save can match the deferred draft.
func TestSettingsDeferredPolicyNotice(t *testing.T) {
	for _, tc := range []struct {
		name        string
		running     bool
		logEdit     bool
		priorCopy   bool
		outstanding bool
	}{
		{name: "enable"},
		{name: "disable", running: true},
		{name: "enable with log", logEdit: true},
		{name: "disable with log", running: true, logEdit: true},
		{name: "previous recovery", priorCopy: true},
		{name: "enable still outstanding", outstanding: true},
		{name: "disable still outstanding", running: true, outstanding: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			if tc.running {
				setChecked(d.alwaysConfirm, true)
				submitSettings(t, d, idApply, 0)
			}
			path := d.tray.configPath
			saved, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			var oldPath string
			if tc.priorCopy {
				setWindowText(d.confirmTimeout, "47s")
				oldPath = retainSettingsCopy(t, d)
				saveEditedSettings(t, path, saved)
			}
			before, updates := d.tray.running, b.updates
			setChecked(d.alwaysConfirm, !tc.running)
			if tc.logEdit {
				comboSelect(d.logLevel, 0)
			}
			draft := d.values()
			editor := conflictBeforeSave(t, d, 2, nil)
			release := blockConflictRefresh(t, d, editor)
			first := submitSettings(t, d, idApply, mbIconError)
			if !errors.Is(first, config.ErrConfigChanged) || editor.attempts != 2 || d.conflictDraft == nil || d.tray.policyRecovery != oldPath {
				t.Fatalf("missing deferred comparison: %v", first)
			}
			release()

			setWindowText(d.confirmTimeout, "0s")
			invalid := submitSettings(t, d, idApply, mbIconError)
			if !strings.Contains(invalid.Error(), "backend.confirm_timeout") || d.conflictDraft == nil ||
				d.tray.policyPending || d.tray.policyRecovery != "" || d.policyNotice != "" {
				t.Fatalf("agreement must clear the warning but keep the draft: %v", invalid)
			}
			setWindowText(d.confirmTimeout, draft.ConfirmTimeout)
			if tc.outstanding {
				submitSettings(t, d, idApply, 0)
				submitSettings(t, d, idApply, 0)
				if editor.attempts != 3 || b.updates != updates+1 || d.tray.running.AlwaysConfirm == tc.running || d.tray.policyPending {
					t.Fatal("outstanding edit was not applied exactly once")
				}
				checkKeyGuard(t, d, nil)
				return
			}

			saved.Backend.AlwaysConfirm = !tc.running
			data := saveEditedSettings(t, path, saved)
			want := "on in config.toml and off in the running agent"
			if tc.running {
				want = "off in config.toml and on in the running agent"
			}
			checkWarning := func(command uintptr) {
				t.Helper()
				warning := submitSettings(t, d, command, mbIconWarning)
				if !strings.Contains(warning.Error(), want) || strings.Contains(warning.Error(), "recovery copy") ||
					d.tray.policyRecovery != "" {
					t.Fatalf("missing difference or obsolete recovery path: %v", warning)
				}
			}
			checkWarning(idOK)
			countWrites := d.saveWithRollback
			d = reopenSettings(t, d)
			d.saveWithRollback = countWrites
			if !strings.Contains(windowText(d.backendNote), want) || isChecked(d.alwaysConfirm) == tc.running {
				t.Fatal("reopened dialog lost the inactive signing warning")
			}
			checkKeyGuard(t, d, errSavedTarget)
			checkWarning(idApply)
			writes := 2
			if tc.logEdit {
				writes++
				saved.Logging.Level = "debug"
			} else if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, data) {
				t.Fatal("unchanged retry rewrote editor bytes")
			}
			if got, err := config.Load(path); err != nil || got != saved || editor.attempts != writes ||
				b.updates != updates || d.tray.running != before {
				t.Fatal("retry changed the saved or running policy or repeated a write")
			}
		})
	}
}

func TestSettingsConflictLogRepair(t *testing.T) {
	for _, running := range []bool{false, true} {
		for _, tc := range []struct {
			name, level   string
			blocked       bool
			unmatched     bool
			editorRepairs bool
		}{
			{name: "valid", level: "info"},
			{name: "invalid", level: "bad-level"},
			{name: "valid blocked", level: "info", blocked: true},
			{name: "invalid blocked", level: "bad-level", blocked: true},
			{name: "editor repair", level: "bad-level", editorRepairs: true},
			{name: "outstanding", level: "bad-level", unmatched: true},
			{name: "outstanding blocked", level: "bad-level", unmatched: true, blocked: true},
		} {
			t.Run(fmt.Sprintf("running=%v/%s", running, tc.name), func(t *testing.T) {
				var registered bool
				d, b := hiddenSettings(t, &registered)
				if running {
					setChecked(d.alwaysConfirm, true)
					submitSettings(t, d, idApply, 0)
				}
				before, updates := d.tray.running, b.updates
				setChecked(d.alwaysConfirm, !running)
				comboSelect(d.logLevel, 0)
				draft := d.values()
				editor := conflictBeforeSave(t, d, 2, func(latest *config.Config) {
					if !tc.unmatched {
						latest.Backend.AlwaysConfirm = !running
					}
					latest.Backend.AuditLog = true
					latest.Logging.Level = tc.level
				})
				var release func()
				if tc.blocked {
					release = blockConflictRefresh(t, d, editor)
				}
				first := submitSettings(t, d, idApply, mbIconError)
				if !errors.Is(first, config.ErrConfigChanged) || editor.attempts != 2 ||
					d.values() != draft || d.tray.running != before || b.updates != updates {
					t.Fatalf("unexpected state after conflict: %v", first)
				}
				if tc.blocked {
					checkKeyGuard(t, d, errInvalidTarget)
					release()
				}
				if tc.editorRepairs {
					latest, err := config.Load(d.tray.configPath)
					if err != nil {
						t.Fatal(err)
					}
					latest.Logging.Level = "info"
					saveEditedSettings(t, d.tray.configPath, latest)
				}
				err := d.applyChanges()
				cfg, loadErr := config.Load(d.tray.configPath)
				if loadErr != nil || cfg.Logging.Level != "debug" || cfg.Backend.AlwaysConfirm == running ||
					!cfg.Backend.AuditLog || editor.attempts != 3 {
					t.Fatalf("explicit retry lost an edit or repeated the save: %v", err)
				}
				if tc.unmatched {
					before.AlwaysConfirm = !running
					if err != nil || b.updates != updates+1 || d.tray.running != before || d.tray.policyPending {
						t.Fatalf("outstanding confirmation edit was not applied once: %v", err)
					}
					checkKeyGuard(t, d, nil)
					return
				}
				if b.updates != updates || d.tray.running != before {
					t.Fatal("repairing the log level activated the editor's signing policy")
				}
				var pending *pendingPolicyWarning
				if !errors.As(err, &pending) || !strings.Contains(err.Error(), "in config.toml") ||
					!strings.Contains(windowText(d.backendNote), "in config.toml") {
					t.Fatalf("missing policy difference after repair: %v", err)
				}
				checkKeyGuard(t, d, errSavedTarget)
				submitSettings(t, d, idOK, mbIconWarning)
				if editor.attempts != 3 || b.updates != updates {
					t.Fatal("unchanged OK repeated a write or a policy update")
				}
			})
		}
	}
}

// An invalid duration needs repair, but must not hide a matching field.
// Equivalent durations such as "60m" and "1h" count as the same edit.
func TestSettingsConflictDurationRepair(t *testing.T) {
	for _, tc := range []struct {
		name, savedTimeout, savedLifetime string
		wantTimeout, wantLifetime         time.Duration
	}{
		{"timeout", "bad", "60m", 30 * time.Second, 0},
		{"lifetime", "0.5m", "bad", config.DefaultConfirmTimeout, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered bool
			d, b := hiddenSettings(t, &registered)
			setChecked(d.alwaysConfirm, true)
			setWindowText(d.confirmTimeout, "30s")
			setWindowText(d.defaultLifetime, "1h")
			editor := conflictBeforeSave(t, d, 2, func(latest *config.Config) {
				latest.Backend.AlwaysConfirm = true
				latest.Backend.ConfirmTimeout = tc.savedTimeout
				latest.Backend.DefaultLifetime = tc.savedLifetime
			})
			first := submitSettings(t, d, idApply, mbIconError)
			if !errors.Is(first, config.ErrConfigChanged) || b.updates != 0 {
				t.Fatalf("unexpected conflict result: %v", first)
			}
			checkKeyGuard(t, d, errInvalidTarget)
			submitSettings(t, d, idApply, mbIconWarning)
			live := d.tray.running
			if live.AlwaysConfirm || live.ConfirmTimeout != tc.wantTimeout || live.DefaultLifetime != tc.wantLifetime || b.updates != 1 || editor.attempts != 3 {
				t.Fatal("repair changed more than the invalid field in the running policy")
			}
			saved := testRunningConfig(t, d.tray.configPath)
			if !saved.AlwaysConfirm || saved.ConfirmTimeout != 30*time.Second || saved.DefaultLifetime != time.Hour {
				t.Fatal("incorrect saved policy after repair")
			}
			checkKeyGuard(t, d, errSavedTarget)
		})
	}
}
