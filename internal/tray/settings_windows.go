//go:build windows

package tray

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"github.com/masahide/OmniSSHAgent/internal/config"
)

const (
	settingsClass        = "OmniSSHAgentSettingsWindow"
	idGroupCompat        = 2101
	idPageant            = 2102
	idCygwin             = 2103
	idSocketLabel        = 2104
	idSocket             = 2105
	idBrowse             = 2106
	idGroupBackend       = 2107
	idPipeLabel          = 2108
	idPipe               = 2109
	idTimeoutLabel       = 2110
	idTimeout            = 2111
	idGroupApp           = 2112
	idAutoStart          = 2113
	idLogLabel           = 2114
	idLogLevel           = 2115
	idRestartNote        = 2116
	idManageKeys         = 2117
	idApply              = 2118
	idBackendType        = 2119
	idBackendNote        = 2120
	idAlwaysConfirm      = 2121
	idConfirmTimeoutLbl  = 2122
	idConfirmTimeout     = 2123
	idDefaultLifetimeLbl = 2124
	idDefaultLifetime    = 2125
	idAuditLog           = 2126
)

var logLevels = []string{"debug", "info", "warn", "error"}

type backendOption struct {
	value string
	label string
}

var backendOptions = []backendOption{
	{value: config.BackendWindowsOpenSSH, label: "Windows OpenSSH"},
	{value: config.BackendEmbedded, label: "Embedded ephemeral agent"},
}

const embeddedBackendNote = "Keys are held only in memory and are lost when OmniSSHAgent exits.\r\n" +
	`Embedded mode exposes \\.\pipe\openssh-ssh-agent; another agent must not own this pipe.`

type settingsValues struct {
	PageantEnabled  bool
	CygwinEnabled   bool
	SocketPath      string
	BackendType     string
	Pipe            string
	ConnectTimeout  string
	AlwaysConfirm   bool
	ConfirmTimeout  string
	DefaultLifetime string
	AuditLog        bool
	LogLevel        string
	AutoStart       bool
}

type settingsDialog struct {
	tray               *Tray
	saveWithRollback   func(config.Snapshot, config.Config) (func() error, error)
	m                  metrics
	hwnd               uintptr
	pageant            uintptr
	cygwin             uintptr
	socket             uintptr
	backendType        uintptr
	pipeLabel          uintptr
	pipe               uintptr
	timeoutLabel       uintptr
	timeout            uintptr
	alwaysConfirm      uintptr
	confirmTimeoutLbl  uintptr
	confirmTimeout     uintptr
	defaultLifetimeLbl uintptr
	defaultLifetime    uintptr
	auditLog           uintptr
	backendNote        uintptr
	policyNotice       string
	conflictDraft      *policyDraft
	autoStart          uintptr
	loaded             settingsValues
	logLevel           uintptr
}

// Preserve both the submitted controls and their validated policy while
// waiting to learn which edits a concurrent writer already saved.
type policyDraft struct {
	values settingsValues
	target config.RuntimeConfig
}

// Policy edits are relative to what the dialog showed. The saved file and
// the running backend can each have different values for an untouched field.
type policyEdits struct {
	alwaysConfirm, confirmTimeout, defaultLifetime bool
}

// mergeSettings projects all controls for a preview, including pending edits.
func mergeSettings(cfg config.Config, v settingsValues) config.Config {
	merged, _ := v.mergeInto(cfg, nil)
	return merged
}

func (v settingsValues) checkBackendChange(cfg config.Config, loaded settingsValues) error {
	if cfg.Backend.Type == loaded.BackendType || v.BackendType == cfg.Backend.Type {
		return nil
	}
	// Project both sets of controls onto the same file to compare just
	// the editable fields of the previously selected backend.
	if mergeSettings(cfg, v).Backend == mergeSettings(cfg, loaded).Backend {
		return nil
	}
	fields := "Windows OpenSSH pipe and connection timeout"
	if v.BackendType == config.BackendEmbedded {
		fields = "embedded confirmation, key lifetime and audit settings"
	}
	return fmt.Errorf("The backend changed in config.toml. Nothing was saved. Review the %s before continuing. "+
		"Cancel and reopen Settings to load the new backend.", fields)
}

// When saving, overlay only edits made since load onto the latest file. This
// also preserves a direct edit made while the dialog was open.
func (v settingsValues) mergeInto(cfg config.Config, loaded *settingsValues) (config.Config, policyEdits) {
	if loaded == nil || v.PageantEnabled != loaded.PageantEnabled {
		cfg.Interfaces.Pageant.Enabled = v.PageantEnabled
	}
	if loaded == nil || v.CygwinEnabled != loaded.CygwinEnabled {
		cfg.Interfaces.Cygwin.Enabled = v.CygwinEnabled
	}
	if loaded == nil || v.SocketPath != loaded.SocketPath {
		cfg.Interfaces.Cygwin.SocketPath = strings.TrimSpace(v.SocketPath)
	}
	if loaded == nil || v.LogLevel != loaded.LogLevel {
		cfg.Logging.Level = strings.ToLower(strings.TrimSpace(v.LogLevel))
	}
	if loaded == nil || v.BackendType != loaded.BackendType {
		cfg.Backend.Type = strings.TrimSpace(v.BackendType)
	}
	var edits policyEdits
	if cfg.Backend.Type == config.BackendEmbedded && v.BackendType == config.BackendEmbedded {
		edits = policyEdits{
			alwaysConfirm:   loaded == nil || v.AlwaysConfirm != loaded.AlwaysConfirm,
			confirmTimeout:  loaded == nil || strings.TrimSpace(v.ConfirmTimeout) != strings.TrimSpace(loaded.ConfirmTimeout),
			defaultLifetime: loaded == nil || strings.TrimSpace(v.DefaultLifetime) != strings.TrimSpace(loaded.DefaultLifetime),
		}
		if edits.alwaysConfirm {
			cfg.Backend.AlwaysConfirm = v.AlwaysConfirm
		}
		if edits.confirmTimeout {
			cfg.Backend.ConfirmTimeout = strings.TrimSpace(v.ConfirmTimeout)
		}
		if edits.defaultLifetime {
			cfg.Backend.DefaultLifetime = strings.TrimSpace(v.DefaultLifetime)
		}
		if loaded == nil || v.AuditLog != loaded.AuditLog {
			cfg.Backend.AuditLog = v.AuditLog
		}
	} else if cfg.Backend.Type == config.BackendWindowsOpenSSH && v.BackendType == config.BackendWindowsOpenSSH {
		if loaded == nil || v.Pipe != loaded.Pipe {
			cfg.Backend.Pipe = strings.TrimSpace(v.Pipe)
		}
		if loaded == nil || v.ConnectTimeout != loaded.ConnectTimeout {
			cfg.Backend.ConnectTimeout = strings.TrimSpace(v.ConnectTimeout)
		}
	}
	return cfg, edits
}

func (t *Tray) openSettings() {
	if keysDlg != nil && keysDlg.hwnd != 0 {
		setForegroundWindow.Call(keysDlg.hwnd)
		return
	}
	if settingsDlg != nil && settingsDlg.hwnd != 0 {
		setForegroundWindow.Call(settingsDlg.hwnd)
		return
	}
	if _, err := createDefaultConfig(t.configPath); err != nil {
		ShowFatal("Settings", err)
		return
	}
	d := &settingsDialog{tray: t, m: newMetrics()}
	settingsDlg = d
	defer func() {
		if settingsDlg == d {
			settingsDlg = nil
		}
	}()
	if err := d.create(t.window); err != nil {
		ShowFatal("Settings", err)
		return
	}
	runModal(t.window, d.hwnd)
}

var settingsDlg *settingsDialog

func (d *settingsDialog) create(owner uintptr) error {
	d.saveWithRollback = config.Snapshot.SaveWithRollback
	m := d.m
	width := m.s(492)
	height := m.s(540)
	hwnd, err := createPopup(settingsClass, "OmniSSHAgent Settings", width, height, owner, settingsCallback)
	if err != nil {
		return err
	}
	d.hwnd = hwnd
	if err := d.createControls(); err != nil {
		destroyWindow.Call(hwnd)
		d.hwnd = 0
		return err
	}
	if err := d.load(); err != nil {
		destroyWindow.Call(hwnd)
		d.hwnd = 0
		return err
	}
	return nil
}

func (d *settingsDialog) createControls() error {
	m := d.m
	pad := m.s(12)
	groupW := m.s(468)
	labelW := m.s(100)
	labelH := m.s(18)
	checkH := m.s(20)
	editH := m.s(23)
	btnW := m.s(88)
	btnH := m.s(24)
	innerX := pad + m.s(12)
	innerW := groupW - m.s(24)
	editX := innerX + labelW
	browseW := m.s(84)
	editW := innerW - labelW - browseW - m.s(8)

	compatTop := pad
	compatH := m.s(112)
	if _, err := d.child("Button", "Compatibility", bsGroupBox, 0, pad, compatTop, groupW, compatH, idGroupCompat); err != nil {
		return err
	}
	var err error
	if d.pageant, err = d.child("Button", "Enable Pageant interface", bsAutoCheckBox|wsTabStop, 0, innerX, compatTop+m.s(22), innerW, checkH, idPageant); err != nil {
		return err
	}
	if d.cygwin, err = d.child("Button", "Enable Cygwin/MSYS2 interface", bsAutoCheckBox|wsTabStop, 0, innerX, compatTop+m.s(46), innerW, checkH, idCygwin); err != nil {
		return err
	}
	if _, err = d.child("Static", "Socket path:", 0, 0, innerX, compatTop+m.s(76), labelW, labelH, idSocketLabel); err != nil {
		return err
	}
	if d.socket, err = d.child("Edit", "", esAutoHScroll|wsTabStop, wsExClientEdge, editX, compatTop+m.s(73), editW, editH, idSocket); err != nil {
		return err
	}
	if _, err = d.child("Button", "Browse...", bsPushButton|wsTabStop, 0, editX+editW+m.s(8), compatTop+m.s(72), browseW, btnH, idBrowse); err != nil {
		return err
	}

	backendTop := compatTop + compatH + m.s(10)
	backendH := m.s(246)
	if _, err = d.child("Button", "Backend", bsGroupBox, 0, pad, backendTop, groupW, backendH, idGroupBackend); err != nil {
		return err
	}
	if _, err = d.child("Static", "Type:", 0, 0, innerX, backendTop+m.s(23), labelW, labelH, 0); err != nil {
		return err
	}
	if d.backendType, err = d.child("ComboBox", "", cbsDropDownList|wsVScroll|wsTabStop, 0, editX, backendTop+m.s(20), m.s(220), m.s(100), idBackendType); err != nil {
		return err
	}
	for _, option := range backendOptions {
		comboAdd(d.backendType, option.label)
	}
	if d.pipeLabel, err = d.child("Static", "Named pipe:", 0, 0, innerX, backendTop+m.s(51), labelW, labelH, idPipeLabel); err != nil {
		return err
	}
	if d.pipe, err = d.child("Edit", "", esAutoHScroll|wsTabStop, wsExClientEdge, editX, backendTop+m.s(48), innerW-labelW, editH, idPipe); err != nil {
		return err
	}
	if d.timeoutLabel, err = d.child("Static", "Timeout:", 0, 0, innerX, backendTop+m.s(79), labelW, labelH, idTimeoutLabel); err != nil {
		return err
	}
	if d.timeout, err = d.child("Edit", "", esAutoHScroll|wsTabStop, wsExClientEdge, editX, backendTop+m.s(76), m.s(80), editH, idTimeout); err != nil {
		return err
	}
	if d.alwaysConfirm, err = d.child("Button", "Always confirm every signing request", bsAutoCheckBox|wsTabStop, 0, innerX, backendTop+m.s(106), innerW, checkH, idAlwaysConfirm); err != nil {
		return err
	}
	if d.confirmTimeoutLbl, err = d.child("Static", "Confirm timeout:", 0, 0, innerX, backendTop+m.s(133), labelW, labelH, idConfirmTimeoutLbl); err != nil {
		return err
	}
	if d.confirmTimeout, err = d.child("Edit", "", esAutoHScroll|wsTabStop, wsExClientEdge, editX, backendTop+m.s(130), m.s(80), editH, idConfirmTimeout); err != nil {
		return err
	}
	if d.defaultLifetimeLbl, err = d.child("Static", "Default TTL:", 0, 0, editX+m.s(94), backendTop+m.s(133), m.s(70), labelH, idDefaultLifetimeLbl); err != nil {
		return err
	}
	if d.defaultLifetime, err = d.child("Edit", "", esAutoHScroll|wsTabStop, wsExClientEdge, editX+m.s(168), backendTop+m.s(130), m.s(80), editH, idDefaultLifetime); err != nil {
		return err
	}
	if d.auditLog, err = d.child("Button", "Log signing metadata to audit.jsonl (requires restart)", bsAutoCheckBox|wsTabStop, 0, innerX, backendTop+m.s(160), innerW, checkH, idAuditLog); err != nil {
		return err
	}
	if d.backendNote, err = d.child("Static", "", 0, 0, innerX, backendTop+m.s(186), innerW, m.s(48), idBackendNote); err != nil {
		return err
	}

	appTop := backendTop + backendH + m.s(10)
	appH := m.s(102)
	if _, err = d.child("Button", "Application", bsGroupBox, 0, pad, appTop, groupW, appH, idGroupApp); err != nil {
		return err
	}
	if d.autoStart, err = d.child("Button", "Start with Windows", bsAutoCheckBox|wsTabStop, 0, innerX, appTop+m.s(22), innerW, checkH, idAutoStart); err != nil {
		return err
	}
	if _, err = d.child("Static", "Log level:", 0, 0, innerX, appTop+m.s(50), labelW, labelH, idLogLabel); err != nil {
		return err
	}
	if d.logLevel, err = d.child("ComboBox", "", cbsDropDownList|wsVScroll|wsTabStop, 0, editX, appTop+m.s(46), m.s(120), m.s(140), idLogLevel); err != nil {
		return err
	}
	for _, level := range logLevels {
		comboAdd(d.logLevel, level)
	}
	if _, err = d.child("Static", "Interface, backend type, and log changes apply after restart.", 0, 0, innerX, appTop+m.s(76), innerW, labelH, idRestartNote); err != nil {
		return err
	}

	buttonY := appTop + appH + m.s(12)
	rightEdge := pad + groupW
	if _, err = d.child("Button", "Manage keys...", bsPushButton|wsTabStop, 0, pad, buttonY, m.s(120), btnH, idManageKeys); err != nil {
		return err
	}
	if _, err = d.child("Button", "OK", bsDefPushButton|wsTabStop, 0, rightEdge-3*btnW-m.s(16), buttonY, btnW, btnH, idOK); err != nil {
		return err
	}
	if _, err = d.child("Button", "Cancel", bsPushButton|wsTabStop, 0, rightEdge-2*btnW-m.s(8), buttonY, btnW, btnH, idCancel); err != nil {
		return err
	}
	if _, err = d.child("Button", "Apply", bsPushButton|wsTabStop, 0, rightEdge-btnW, buttonY, btnW, btnH, idApply); err != nil {
		return err
	}
	return nil
}

func (d *settingsDialog) child(class, title string, style, ex uint32, x, y, w, h int32, id uintptr) (uintptr, error) {
	hwnd, err := createChild(class, title, style, ex, x, y, w, h, d.hwnd, id)
	if err != nil {
		return 0, err
	}
	setChildFont(hwnd, d.m.font)
	return hwnd, nil
}

func (d *settingsDialog) load() error {
	cfg, err := config.Load(d.tray.configPath)
	if err != nil {
		return err
	}
	enabled, err := autoStartEnabled()
	if err != nil {
		return fmt.Errorf("read Start with Windows: %w", err)
	}
	d.displaySettings(cfg, enabled, nil)
	return nil
}

// Refresh both surfaces from a single observation. If a read fails, keep
// the most recent confirmed value for that source.
func (d *settingsDialog) refresh(cfg config.Config, enabled bool) error {
	latest, fileErr := config.Load(d.tray.configPath)
	if fileErr == nil {
		cfg = latest
	}
	current, regErr := autoStartEnabled()
	if regErr == nil {
		enabled = current
	} else {
		regErr = fmt.Errorf("read Start with Windows: %w", regErr)
	}
	d.displaySettings(cfg, enabled, fileErr)
	return errors.Join(fileErr, regErr)
}

func (d *settingsDialog) displaySettings(cfg config.Config, enabled bool, fileErr error) {
	d.policyNotice = d.tray.policyNotice(cfg, fileErr == nil)
	d.tray.setMenuCheck(menuPageant, cfg.Interfaces.Pageant.Enabled)
	d.tray.setMenuCheck(menuCygwin, cfg.Interfaces.Cygwin.Enabled)
	d.tray.setMenuCheck(menuAutoStart, enabled)
	setChecked(d.pageant, cfg.Interfaces.Pageant.Enabled)
	setChecked(d.cygwin, cfg.Interfaces.Cygwin.Enabled)
	socket := cfg.Interfaces.Cygwin.SocketPath
	if socket == "" {
		if profile := os.Getenv("USERPROFILE"); profile != "" {
			socket = filepath.Join(profile, ".ssh", "omnisshagent-cygwin.sock")
		}
	}
	setWindowText(d.socket, socket)
	backendSelected := 0
	for i, option := range backendOptions {
		if option.value == cfg.Backend.Type {
			backendSelected = i
			break
		}
	}
	comboSelect(d.backendType, backendSelected)
	setWindowText(d.pipe, cfg.Backend.Pipe)
	setWindowText(d.timeout, cfg.Backend.ConnectTimeout)
	setChecked(d.alwaysConfirm, cfg.Backend.AlwaysConfirm)
	confirmTimeout := cfg.Backend.ConfirmTimeout
	if strings.TrimSpace(confirmTimeout) == "" {
		confirmTimeout = config.DefaultConfirmTimeout.String()
	}
	setWindowText(d.confirmTimeout, confirmTimeout)
	setWindowText(d.defaultLifetime, cfg.Backend.DefaultLifetime)
	setChecked(d.auditLog, cfg.Backend.AuditLog)
	d.updateBackendControls()
	level := strings.ToLower(cfg.Logging.Level)
	selected := 1
	for i, name := range logLevels {
		if name == level {
			selected = i
			break
		}
	}
	comboSelect(d.logLevel, selected)
	setChecked(d.autoStart, enabled)
	d.loaded = d.values()
	d.conflictDraft = nil
}

// A failed save or registration can leave an editor's matching policy on
// disk without ever applying it. Remember explicit edits before the refresh
// adopts the latest file as the new baseline.
func (d *settingsDialog) refreshAfterFailure(cfg config.Config, enabled bool, edits policyEdits, failure error) error {
	if edits != (policyEdits{}) {
		d.tray.policyPending = true
	}
	refreshErr := d.refresh(cfg, enabled)
	if d.policyNotice != "" {
		// Even a later, unrelated edit can displace a newer recovery copy.
		// A successful automatic restoration leaves the previous path intact.
		var installed *config.InstalledError
		var partial *config.PartialReplacementError
		switch {
		case errors.As(failure, &installed):
			d.tray.policyRecovery = installed.RecoveryPath
		case errors.As(failure, &partial):
			d.tray.policyRecovery = partial.RecoveryPath
		}
		failure = fmt.Errorf("%w\n\n%s", failure, d.policyNotice)
	}
	return errors.Join(failure, refreshErr)
}

// Compare the actual saved and running targets again on every refresh.
// Changing unrelated controls must never activate a file-only edit.
func (t *Tray) policyNotice(cfg config.Config, verified bool) string {
	if !t.policyPending {
		return ""
	}
	t.mu.Lock()
	running := t.running
	t.mu.Unlock()
	saved, err := config.Validate(cfg, t.configPath, "", os.Getenv("USERPROFILE"))
	// A fallback can predate a concurrent edit. Only a fresh, valid file
	// can establish a difference or clear a pending recovery path.
	if !verified || err != nil {
		const unverified = "config.toml could not be verified."
		switch running.BackendType {
		case config.BackendEmbedded:
			state := "off"
			if running.AlwaysConfirm {
				state = "on"
			}
			return unverified + " Always confirm is " + state + " in the running agent."
		case config.BackendWindowsOpenSSH:
			return unverified + " The running agent uses Windows OpenSSH."
		}
		return unverified
	}
	switch {
	case sameKeyTarget(running, saved):
		t.policyPending = false
		t.policyRecovery = ""
		return ""
	case running.BackendType != saved.BackendType:
		return "The saved backend differs from the running backend."
	case running.AlwaysConfirm != saved.AlwaysConfirm:
		if saved.AlwaysConfirm {
			return "Always confirm is on in config.toml and off in the running agent."
		}
		return "Always confirm is off in config.toml and on in the running agent."
	default:
		return "Saved signing settings differ from the running agent's settings."
	}
}

func (d *settingsDialog) values() settingsValues {
	backendType := config.BackendWindowsOpenSSH
	if i := comboIndex(d.backendType); i >= 0 && i < len(backendOptions) {
		backendType = backendOptions[i].value
	}
	level := "info"
	if i := comboIndex(d.logLevel); i >= 0 && i < len(logLevels) {
		level = logLevels[i]
	}
	return settingsValues{
		PageantEnabled:  isChecked(d.pageant),
		CygwinEnabled:   isChecked(d.cygwin),
		SocketPath:      windowText(d.socket),
		BackendType:     backendType,
		Pipe:            windowText(d.pipe),
		ConnectTimeout:  windowText(d.timeout),
		AlwaysConfirm:   isChecked(d.alwaysConfirm),
		ConfirmTimeout:  windowText(d.confirmTimeout),
		DefaultLifetime: windowText(d.defaultLifetime),
		AuditLog:        isChecked(d.auditLog),
		LogLevel:        level,
		AutoStart:       isChecked(d.autoStart),
	}
}

func (d *settingsDialog) updateBackendControls() {
	embedded := false
	if i := comboIndex(d.backendType); i >= 0 && i < len(backendOptions) {
		embedded = backendOptions[i].value == config.BackendEmbedded
	}
	enabled := uintptr(1)
	embeddedEnabled := uintptr(0)
	if embedded {
		enabled = 0
		embeddedEnabled = 1
	}
	for _, control := range []uintptr{d.pipeLabel, d.pipe, d.timeoutLabel, d.timeout} {
		enableWindow.Call(control, enabled)
	}
	for _, control := range []uintptr{d.alwaysConfirm, d.confirmTimeoutLbl, d.confirmTimeout, d.defaultLifetimeLbl, d.defaultLifetime, d.auditLog} {
		enableWindow.Call(control, embeddedEnabled)
	}
	note := ""
	if embedded {
		note = embeddedBackendNote
	}
	if d.policyNotice != "" {
		note = d.policyNotice + "\r\nReview config.toml. Restarting clears loaded keys."
	}
	setWindowText(d.backendNote, note)
}

// A warning means the commit succeeded. OK can close after reporting it.
type settingsRefreshWarning struct {
	cause   error
	message string
}

func (w *settingsRefreshWarning) Unwrap() error { return w.cause }
func (w *settingsRefreshWarning) Error() string { return w.message + "\n\n" + w.cause.Error() }

func (v settingsValues) refreshWarning(cause error, registrationChanged bool, applied policyEdits) error {
	message := "Changes were saved."
	if registrationChanged {
		if v.AutoStart {
			message += " Start with Windows was enabled."
		} else {
			message += " Start with Windows was disabled."
		}
	}
	switch {
	case applied.alwaysConfirm && v.AlwaysConfirm:
		message += " The running agent now requires confirmation for every signature."
	case applied.alwaysConfirm:
		message += " The running agent now requires confirmation only for keys that request it."
	case applied.confirmTimeout || applied.defaultLifetime:
		message += " The running agent is using the updated signing policy."
	}
	message += "\n\nSettings could not be fully refreshed. Reopen Settings to verify the current values."
	return &settingsRefreshWarning{cause: cause, message: message}
}

func (d *settingsDialog) apply() bool {
	if err := d.applyChanges(); err != nil {
		var pending *pendingPolicyWarning
		if errors.As(err, &pending) {
			showSettingsMessage(d.hwnd, "Saved settings differ from the running agent", pending, mbIconWarning)
			return true
		}
		var warning *settingsRefreshWarning
		if errors.As(err, &warning) {
			showSettingsMessage(d.hwnd, "Settings saved", warning, mbIconWarning)
			return true
		}
		showSettingsMessage(d.hwnd, "Settings", err, mbIconError)
		return false
	}
	return true
}

type pendingPolicyWarning struct{ message string }

func (w *pendingPolicyWarning) Error() string { return w.message }

func (t *Tray) policyGuidance() string {
	review := "Review config.toml."
	if path := t.policyRecovery; path != "" {
		if file, err := os.Lstat(path); err == nil && file.Mode().IsRegular() {
			review = "Compare config.toml with the latest recovery copy at " + path
		}
	}
	return review + "\n\nTo use the reviewed file, restart OmniSSHAgent. Restarting clears loaded keys."
}

func (d *settingsDialog) applyChanges() error {
	err := d.applyEdits(true)
	if d.policyNotice != "" {
		var refreshed *settingsRefreshWarning
		if errors.As(err, &refreshed) {
			refreshed.message += "\n\n" + d.policyNotice + "\n\n" + d.tray.policyGuidance()
		}
		if err != nil {
			return err
		}
		registration := "off"
		if d.loaded.AutoStart {
			registration = "on"
		}
		return &pendingPolicyWarning{fmt.Sprintf("%s Start with Windows is %s.\n\n%s", d.policyNotice, registration, d.tray.policyGuidance())}
	}
	return err
}

// A failed Apply must preserve the draft and its baseline. Refresh only an
// existing notice, checking the file independently of any invalid input.
func (d *settingsDialog) snapshotFailure(saved config.Config, read bool, err error) error {
	if !d.tray.policyPending {
		return err
	}
	d.policyNotice = d.tray.policyNotice(saved, read)
	d.updateBackendControls()
	if d.policyNotice == "" {
		return err
	}
	return fmt.Errorf("%w\n\n%s", err, d.policyNotice)
}

func (d *settingsDialog) applyEdits(canRetry bool) error {
	v := d.values()
	current, err := autoStartEnabled()
	if err != nil {
		return fmt.Errorf("read Start with Windows: %w", err)
	}
	path := d.tray.configPath
	snapshot, err := config.LoadSnapshot(path)
	if err != nil {
		return d.snapshotFailure(snapshot.Config, false, err)
	}
	if err := v.checkBackendChange(snapshot.Config, d.loaded); err != nil {
		return d.snapshotFailure(snapshot.Config, true, err)
	}
	baseline := d.reconciledBaseline(snapshot.Config.Backend)
	if baseline != d.loaded {
		// An earlier invalid attempt can clear the warning while leaving the
		// draft unresolved. The editor has now saved a requested policy field.
		// Compare it with the running agent again, even on an unchanged OK.
		d.tray.policyPending = true
	}
	cfg, edits := v.mergeInto(snapshot.Config, &baseline)
	rt, err := config.Validate(cfg, path, "", os.Getenv("USERPROFILE"))
	if err != nil {
		return d.snapshotFailure(snapshot.Config, true, err)
	}
	// An invalid draft must not consume a deferred conflict comparison.
	d.loaded, d.conflictDraft = baseline, nil
	if v == d.loaded {
		d.displaySettings(cfg, current, nil)
		return nil
	}

	var rollback func() error
	if cfg != snapshot.Config {
		rollback, err = d.saveWithRollback(snapshot, cfg)
		if errors.Is(err, config.ErrConfigChanged) {
			if canRetry {
				return d.applyEdits(false)
			}
			return d.reviewConflict(err, v, rt, edits)
		}
		if err != nil {
			fallback := snapshot.Config
			var installed *config.InstalledError
			if errors.As(err, &installed) {
				// Windows installed the staged file before the conflict.
				fallback = cfg
				err = fmt.Errorf("%w\n\nThe running agent's signing policy is unchanged. Start with Windows was not changed. "+
					"Compare config.toml with the recovery copy before continuing.", err)
			}
			return d.refreshAfterFailure(fallback, current, edits, err)
		}
	}
	// Preserve external registration changes on unrelated edits.
	changeRegistration := v.AutoStart != d.loaded.AutoStart && v.AutoStart != current
	if changeRegistration {
		if err := setAutoStartEnabled(v.AutoStart); err != nil {
			restored, failure := registrationFailure(err, rollback)
			if restored {
				cfg = snapshot.Config
			}
			return d.refreshAfterFailure(cfg, current, edits, failure)
		}
		current = v.AutoStart
	}
	var applied policyEdits
	if d.tray.applyPolicyUpdate(rt, edits) {
		applied = edits
	}
	if err := d.refresh(cfg, current); err != nil {
		return v.refreshWarning(err, changeRegistration, applied)
	}
	return nil
}

// Nothing was installed. Keep the controls and their edit baseline for an
// explicit retry, including the original backend for the user's review.
func (d *settingsDialog) reviewConflict(conflict error, v settingsValues, requested config.RuntimeConfig, edits policyEdits) error {
	if edits == (policyEdits{}) && !d.tray.policyPending {
		return conflict
	}
	latest, readErr := config.Load(d.tray.configPath)
	if readErr == nil {
		if err := v.checkBackendChange(latest, d.loaded); err != nil {
			return d.snapshotFailure(latest, true, errors.Join(conflict, err))
		}
	}
	if edits != (policyEdits{}) {
		d.tray.policyPending = true
		d.conflictDraft = &policyDraft{values: v, target: requested}
	}
	if readErr == nil && latest.Version == config.SchemaVersion {
		d.loaded, d.conflictDraft = d.reconciledBaseline(latest.Backend), nil
	}
	d.policyNotice = d.tray.policyNotice(latest, readErr == nil)
	d.updateBackendControls()
	if d.policyNotice != "" {
		conflict = fmt.Errorf("%w\n\n%s", conflict, d.policyNotice)
	}
	return errors.Join(conflict, readErr)
}

// A draft can repair an invalid field such as the log level. Compare each
// saved policy value independently so the repair cannot activate another
// editor's choice. The full validation still runs before saving.
func (d *settingsDialog) reconciledBaseline(saved config.BackendConfig) settingsValues {
	baseline := d.loaded
	draft := d.conflictDraft
	if draft == nil || saved.Type != config.BackendEmbedded {
		return baseline
	}
	if saved.AlwaysConfirm == draft.target.AlwaysConfirm {
		baseline.AlwaysConfirm = draft.values.AlwaysConfirm
	}
	if timeout, err := saved.EffectiveConfirmTimeout(); err == nil && timeout == draft.target.ConfirmTimeout {
		baseline.ConfirmTimeout = draft.values.ConfirmTimeout
	}
	if lifetime, err := saved.EffectiveDefaultLifetime(); err == nil && lifetime == draft.target.DefaultLifetime {
		baseline.DefaultLifetime = draft.values.DefaultLifetime
	}
	return baseline
}

// Keep the last confirmed file as the fallback if refresh also fails.
func registrationFailure(err error, rollback func() error) (restored bool, failure error) {
	if rollback == nil {
		return false, fmt.Errorf("Start with Windows could not be changed: %w", err)
	}
	if restoreErr := rollback(); restoreErr != nil {
		var installed *config.InstalledError
		restored = errors.As(restoreErr, &installed)
		return restored, fmt.Errorf("Start with Windows could not be changed (%w).\n\n"+
			"The new config.toml was saved, but rollback reported a problem (%w).\n\n"+
			"The running agent still uses its previous settings. Check the file before retrying.", err, restoreErr)
	}
	return true, fmt.Errorf("Start with Windows could not be changed (%w). The previous configuration was restored.", err)
}

func applyPolicyUpdate(b backend.Backend, rt config.RuntimeConfig) bool {
	if rt.BackendType != config.BackendEmbedded {
		return false
	}
	if updater, ok := b.(backend.PolicyUpdater); ok {
		updater.UpdatePolicy(backend.PolicyConfig{
			AlwaysConfirm:   rt.AlwaysConfirm,
			ConfirmTimeout:  rt.ConfirmTimeout,
			DefaultLifetime: rt.DefaultLifetime,
		})
		return true
	}
	return false
}

func (d *settingsDialog) browseSocket() {
	initialDir := os.Getenv("USERPROFILE")
	current := strings.TrimSpace(windowText(d.socket))
	initialFile := "omnisshagent-cygwin.sock"
	if current != "" {
		initialDir = filepath.Dir(current)
		initialFile = filepath.Base(current)
	} else if initialDir != "" {
		initialDir = filepath.Join(initialDir, ".ssh")
	}
	path, ok := pickOpenFile(
		d.hwnd,
		"Cygwin socket path",
		initialDir,
		initialFile,
		[]string{"Socket files", "*.sock", "All files", "*.*"},
		false,
	)
	if ok {
		setWindowText(d.socket, path)
	}
}

func (d *settingsDialog) close() {
	if d.hwnd != 0 {
		destroyWindow.Call(d.hwnd)
	}
}

func settingsWindowProc(window uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	d := settingsDlg
	if d == nil || (d.hwnd != 0 && d.hwnd != window) {
		result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
		return result
	}
	switch msg {
	case wmCommand:
		switch commandID(wParam) {
		case idOK:
			if d.apply() {
				d.close()
			}
			return 0
		case idCancel:
			d.close()
			return 0
		case idApply:
			d.apply()
			return 0
		case idBrowse:
			d.browseSocket()
			return 0
		case idBackendType:
			d.updateBackendControls()
			return 0
		case idManageKeys:
			d.tray.openKeys(d.hwnd)
			return 0
		}
	case wmClose:
		d.close()
		return 0
	case wmDestroy:
		d.hwnd = 0
		if settingsDlg == d {
			settingsDlg = nil
		}
		return 0
	}
	result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
	return result
}
