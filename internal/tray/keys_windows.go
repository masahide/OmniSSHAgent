//go:build windows

package tray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const (
	keysClass     = "OmniSSHAgentKeysWindow"
	passwordClass = "OmniSSHAgentPasswordWindow"
	idKeyList     = 2201
	idAddKey      = 2202
	idRemoveKey   = 2203
	idPassEdit    = 2204
	idRefreshKeys = 2205
	idKeyTarget   = 2206
	idKeyStatus   = 2207
)

var errPassphraseRequired = errors.New("passphrase required")

type keysDialog struct {
	tray                                   *Tray
	owner                                  uintptr
	m                                      metrics
	hwnd, list, status                     uintptr
	addButton, removeButton, refreshButton uintptr
	session                                keySession
	cancel                                 context.CancelFunc
	pending                                *keyTask
	choosing                               bool
	keys                                   []*agent.Key
}

type passwordDialog struct {
	hwnd   uintptr
	edit   uintptr
	ok     bool
	secret []byte
}

var (
	keysDlg     *keysDialog
	passwordDlg *passwordDialog
)

func parsePrivateKey(data, passphrase []byte) (any, error) {
	if len(passphrase) == 0 {
		key, err := ssh.ParseRawPrivateKey(data)
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			return nil, errPassphraseRequired
		}
		return key, err
	}
	return ssh.ParseRawPrivateKeyWithPassphrase(data, passphrase)
}

func formatListedKey(k *agent.Key) string {
	return formatListedKeyWithMeta(k, nil, time.Now())
}

func formatListedKeyWithMeta(k *agent.Key, meta *backend.KeyMetadata, now time.Time) string {
	if k == nil {
		return ""
	}
	keyType := backend.SanitizeDisplayString(k.Type(), 64)
	fp := backend.SanitizeDisplayString(ssh.FingerprintSHA256(k), 128)
	text := keyType + " " + fp
	if comment := backend.SanitizeDisplayString(k.Comment, 128); comment != "" {
		text += " " + comment
	}
	if meta != nil {
		var badges []string
		if meta.ConfirmBeforeUse {
			badges = append(badges, "confirm")
		}
		if !meta.ExpiresAt.IsZero() {
			rem := meta.ExpiresAt.Sub(now)
			if rem <= 0 {
				badges = append(badges, "expired")
			} else {
				badges = append(badges, "expires in "+formatDurationShort(rem))
			}
		}
		if len(badges) > 0 {
			text += " [" + strings.Join(badges, ", ") + "]"
		}
	}
	return text
}

func formatDurationShort(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	roundedSec := d.Round(time.Second)
	if roundedSec < time.Second {
		roundedSec = time.Second
	}
	if roundedSec < time.Minute {
		return fmt.Sprintf("%ds", int(roundedSec/time.Second))
	}
	roundedMin := d.Round(time.Minute)
	if roundedMin < time.Hour {
		return fmt.Sprintf("%dm", int(roundedMin/time.Minute))
	}
	hours := int(roundedMin / time.Hour)
	mins := int((roundedMin % time.Hour) / time.Minute)
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, mins)
}

// The worker owns both buffers. Release them before contacting the agent,
// including when parsing fails or the user cancels a password prompt.
func parseImport(data []byte, askPass func() ([]byte, bool)) (any, error) {
	defer clear(data)
	key, err := parsePrivateKey(data, nil)
	if !errors.Is(err, errPassphraseRequired) || askPass == nil {
		return key, err
	}
	pass, ok := askPass()
	defer clear(pass)
	if !ok {
		return nil, errDialogCanceled
	}
	return parsePrivateKey(data, pass)
}

func addKeyFromFile(add func(agent.AddedKey) error, path string, askPass func() ([]byte, bool)) error {
	if add == nil {
		return errors.New("the SSH agent backend is unavailable")
	}
	if strings.EqualFold(filepath.Ext(path), ".ppk") {
		return errors.New("PuTTY .ppk keys are not supported")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		clear(data)
		return err
	}
	key, err := parseImport(data, askPass)
	if err != nil {
		return err
	}
	return add(agent.AddedKey{PrivateKey: key, Comment: filepath.Base(path)})
}

func (t *Tray) openKeys(owner uintptr) {
	if keysDlg != nil && keysDlg.hwnd != 0 {
		setForegroundWindow.Call(keysDlg.hwnd)
		return
	}
	// A tray command can also arrive inside the Settings message loop.
	// Keep its selection fixed for the duration of the key dialog.
	if settingsDlg != nil && settingsDlg.tray == t && settingsDlg.hwnd != 0 {
		owner = settingsDlg.hwnd
	}
	d, err := t.newKeysDialog(owner)
	if err != nil {
		showError(owner, "Manage keys", err)
		return
	}
	defer d.cancel()
	keysDlg = d
	defer func() {
		if keysDlg == d {
			keysDlg = nil
		}
	}()
	if err := d.create(); err != nil {
		showError(owner, "Manage keys", err)
		return
	}
	runModal(owner, d.hwnd)
}

func (d *keysDialog) create() (err error) {
	m := d.m
	label := "Active: " + d.session.label()
	hwnd, err := createPopup(keysClass, "Manage keys — "+d.session.label(), m.s(492), m.s(360), d.owner, keysCallback)
	if err != nil {
		return err
	}
	d.hwnd = hwnd
	defer func() {
		if err != nil {
			d.close()
		}
	}()
	pad := m.s(12)
	if _, err = d.child("Edit", label, esAutoHScroll|esReadOnly|wsTabStop, 0, pad, pad, m.s(468), m.s(23), idKeyTarget); err != nil {
		return err
	}
	if d.list, err = d.child("ListBox", "", lbsNotify|lbsNoIntegralHeight|wsVScroll|wsHScroll|wsTabStop, wsExClientEdge, pad, m.s(44), m.s(468), m.s(210), idKeyList); err != nil {
		return err
	}
	if d.status, err = d.child("Static", "", 0, 0, pad, m.s(262), m.s(468), m.s(50), idKeyStatus); err != nil {
		return err
	}
	button := func(text string, x int32, style uint32, id uintptr) (uintptr, error) {
		return d.child("Button", text, style|wsTabStop, 0, m.s(x), m.s(320), m.s(88), m.s(24), id)
	}
	if d.addButton, err = button("Add...", 12, bsPushButton, idAddKey); err != nil {
		return err
	}
	if d.removeButton, err = button("Remove", 108, bsPushButton, idRemoveKey); err != nil {
		return err
	}
	if d.refreshButton, err = button("Refresh", 204, bsPushButton, idRefreshKeys); err != nil {
		return err
	}
	if _, err = button("Close", 392, bsDefPushButton, idCancel); err != nil {
		return err
	}
	d.begin("Loading keys…", nil)
	return nil
}

func (d *keysDialog) child(class, title string, style, ex uint32, x, y, w, h int32, id uintptr) (uintptr, error) {
	hwnd, err := createChild(class, title, style, ex, x, y, w, h, d.hwnd, id)
	if err != nil {
		return 0, err
	}
	setChildFont(hwnd, d.m.font)
	return hwnd, nil
}

func (d *keysDialog) add() {
	if !d.canChange() {
		return
	}
	d.choosing = true
	initialDir := os.Getenv("USERPROFILE")
	if initialDir != "" {
		initialDir = filepath.Join(initialDir, ".ssh")
	}
	path, ok := pickOpenFile(
		d.hwnd,
		"Add private key",
		initialDir,
		"",
		[]string{"Private key files", "*.*", "All files", "*.*"},
		true,
	)
	d.choosing = false
	if ok && d.hwnd != 0 {
		d.begin("Adding key…", addFile(path))
	}
}

func (d *keysDialog) remove() {
	if !d.canChange() {
		return
	}
	index := listIndex(d.list)
	if index < 0 || index >= len(d.keys) {
		showError(d.hwnd, "Remove key", errors.New("select a key to remove"))
		return
	}
	key := d.keys[index]
	d.begin("Removing key…", func(s keySession, _ *keyTask) error { return s.remove(key) })
}

func (d *keysDialog) close() {
	if d.hwnd != 0 {
		destroyWindow.Call(d.hwnd)
	}
}

func keysWindowProc(window uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	d := keysDlg
	if d == nil || (d.hwnd != 0 && d.hwnd != window) {
		result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
		return result
	}
	switch msg {
	case wmTimer:
		if wParam == keyTimerID {
			d.poll()
			return 0
		}
	case wmCommand:
		switch commandID(wParam) {
		case idRefreshKeys:
			d.begin("Loading keys…", nil)
			return 0
		case idAddKey:
			d.add()
			return 0
		case idRemoveKey:
			d.remove()
			return 0
		case idCancel, idOK:
			d.close()
			return 0
		}
	case wmClose:
		d.close()
		return 0
	case wmDestroy:
		d.cancel()
		killTimer.Call(window, keyTimerID)
		d.pending = nil
		d.hwnd = 0
		if keysDlg == d {
			keysDlg = nil
		}
		return 0
	}
	result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
	return result
}

func promptPassphrase(owner uintptr, name string) ([]byte, bool) {
	m := newMetrics()
	d := &passwordDialog{}
	passwordDlg = d
	defer func() {
		if passwordDlg == d {
			passwordDlg = nil
		}
	}()
	hwnd, err := createPopup(passwordClass, "Passphrase", m.s(380), m.s(168), owner, passwordCallback)
	if err != nil {
		showError(owner, "Passphrase", err)
		return nil, false
	}
	d.hwnd = hwnd
	pad := m.s(12)
	label := "Enter the passphrase for " + name + "."
	if _, err := createChild("Static", label, 0, 0, pad, pad, m.s(348), m.s(36), hwnd, 0); err != nil {
		destroyWindow.Call(hwnd)
		return nil, false
	}
	edit, err := createChild("Edit", "", esAutoHScroll|esPassword|wsTabStop, wsExClientEdge, pad, m.s(52), m.s(348), m.s(23), hwnd, idPassEdit)
	if err != nil {
		destroyWindow.Call(hwnd)
		return nil, false
	}
	d.edit = edit
	btnY := m.s(92)
	if _, err := createChild("Button", "OK", bsDefPushButton|wsTabStop, 0, m.s(176), btnY, m.s(88), m.s(24), hwnd, idOK); err != nil {
		destroyWindow.Call(hwnd)
		return nil, false
	}
	if _, err := createChild("Button", "Cancel", bsPushButton|wsTabStop, 0, m.s(272), btnY, m.s(88), m.s(24), hwnd, idCancel); err != nil {
		destroyWindow.Call(hwnd)
		return nil, false
	}
	setChildFont(hwnd, m.font)
	for _, child := range []uintptr{edit} {
		setChildFont(child, m.font)
	}
	runModalWithFocus(owner, hwnd, edit)
	if !d.ok {
		clear(d.secret)
		return nil, false
	}
	return d.secret, true
}

// Avoid passing a passphrase through windowText and immutable Go strings.
func passwordBytes(edit uintptr) []byte {
	n, _, _ := sendMessage.Call(edit, wmGetTextLength, 0, 0)
	buf := make([]uint16, n+1)
	defer clear(buf)
	count, _, _ := sendMessage.Call(edit, wmGetText, n+1, uintptr(unsafe.Pointer(&buf[0])))
	runes := utf16.Decode(buf[:count])
	defer clear(runes)
	// Each UTF-16 code unit encodes to at most three UTF-8 bytes.
	secret := make([]byte, 0, 3*count)
	for _, r := range runes {
		secret = utf8.AppendRune(secret, r)
	}
	return secret
}

func (d *passwordDialog) accept() {
	d.secret = passwordBytes(d.edit)
	d.ok = true
	destroyWindow.Call(d.hwnd)
}

func (d *passwordDialog) cancel() {
	d.ok = false
	destroyWindow.Call(d.hwnd)
}

func passwordWindowProc(window uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	d := passwordDlg
	if d == nil || (d.hwnd != 0 && d.hwnd != window) {
		result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
		return result
	}
	switch msg {
	case wmCommand:
		switch commandID(wParam) {
		case idOK:
			d.accept()
			return 0
		case idCancel:
			d.cancel()
			return 0
		}
	case wmClose:
		d.cancel()
		return 0
	case wmDestroy:
		if d.edit != 0 {
			const emEmptyUndoBuffer = 0x00CD
			setWindowText(d.edit, "")
			sendMessage.Call(d.edit, emEmptyUndoBuffer, 0, 0)
			d.edit = 0
		}
		d.hwnd = 0
		if passwordDlg == d {
			passwordDlg = nil
		}
		return 0
	}
	result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
	return result
}
