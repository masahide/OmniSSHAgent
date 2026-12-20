//go:build windows

// confirm_windows.go implements the native Win32 Allow/Deny confirmation
// dialog for SSH_AGENT_CONSTRAIN_CONFIRM and always_confirm signing requests
// on a dedicated locked OS thread with an auto-deny countdown timer.

package tray

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/sys/windows"
)

const (
	confirmClass      = "OmniSSHAgentConfirmWindow"
	confirmTimerID    = 1
	confirmArmTimerID = 2
	confirmArmDelayMs = 600
	idConfirmAllow    = 2301
	idConfirmDeny     = idCancel
	idConfirmTimerLbl = 2302
)

// Win32Confirmer displays a native Win32 Allow/Deny dialog on signing requests.
type Win32Confirmer struct{}

var _ backend.Confirmer = (*Win32Confirmer)(nil)

func NewConfirmer() *Win32Confirmer {
	return &Win32Confirmer{}
}

type confirmDialog struct {
	m         metrics
	hwnd      atomic.Uintptr
	allowBtn  uintptr
	denyBtn   uintptr
	timerLbl  uintptr
	req       backend.ConfirmRequest
	remaining int
	armed     bool
	allowed   bool
}

var (
	confirmDialogsMu sync.Mutex
	confirmDialogs   = make(map[uintptr]*confirmDialog)
)

func registerConfirmDialog(hwnd uintptr, d *confirmDialog) {
	confirmDialogsMu.Lock()
	confirmDialogs[hwnd] = d
	confirmDialogsMu.Unlock()
}

func lookupConfirmDialog(hwnd uintptr) *confirmDialog {
	confirmDialogsMu.Lock()
	d := confirmDialogs[hwnd]
	confirmDialogsMu.Unlock()
	return d
}

func unregisterConfirmDialog(hwnd uintptr) {
	confirmDialogsMu.Lock()
	delete(confirmDialogs, hwnd)
	confirmDialogsMu.Unlock()
}

func (c *Win32Confirmer) Confirm(ctx context.Context, req backend.ConfirmRequest) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	type result struct {
		allowed bool
		err     error
	}
	done := make(chan result, 1)

	go func() {
		// Lock OS thread without unlocking on return so Go terminates the
		// dedicated UI thread cleanly and never returns a dirty Win32 queue
		// to the runtime thread pool.
		runtime.LockOSThread()

		allowed, err := runConfirmDialog(ctx, req)
		done <- result{allowed: allowed, err: err}
	}()

	res := <-done
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return res.allowed, res.err
}

func runConfirmDialog(ctx context.Context, req backend.ConfirmRequest) (bool, error) {
	remaining := int(math.Ceil(req.Timeout.Seconds()))
	if remaining <= 0 {
		remaining = 60
	}
	d := &confirmDialog{
		m:         newMetrics(),
		req:       req,
		remaining: remaining,
	}

	if err := d.create(); err != nil {
		return false, err
	}
	hwnd := d.hwnd.Load()
	if timerID, _, callErr := setTimer.Call(hwnd, confirmTimerID, 1000, 0); timerID == 0 {
		d.destroy()
		return false, fmt.Errorf("create confirmation countdown timer: %w", winErr(callErr))
	}
	if armID, _, callErr := setTimer.Call(hwnd, confirmArmTimerID, confirmArmDelayMs, 0); armID == 0 {
		d.destroy()
		return false, fmt.Errorf("create confirmation arm timer: %w", winErr(callErr))
	}

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			if h := d.hwnd.Load(); h != 0 {
				_, _, _ = postMessage.Call(h, wmClose, 0, 0)
			}
		case <-stopWatch:
		}
	}()

	runModalWithFocus(0, hwnd, d.denyBtn)

	close(stopWatch)
	<-watchDone

	if err := ctx.Err(); err != nil {
		return false, err
	}
	return d.allowed, nil
}

func (d *confirmDialog) create() error {
	m := d.m
	width := m.s(460)
	height := m.s(250)
	if err := registerDialogClass(confirmClass, confirmCallback); err != nil {
		return err
	}
	instance, _, callErr := getModuleHandle.Call(0)
	if instance == 0 {
		return winErr(callErr)
	}
	classPtr, err := windows.UTF16PtrFromString(confirmClass)
	if err != nil {
		return err
	}
	titlePtr, err := windows.UTF16PtrFromString("OmniSSHAgent - Confirm Key Usage")
	if err != nil {
		return err
	}
	style := uint32(wsPopup | wsCaption | wsSysMenu | wsClipSiblings)
	ex := uint32(wsExDlgModalFrame | wsExControlParent | wsExWindowEdge | wsExTopmost)
	area := rect{Right: width, Bottom: height}
	adjustWindowRectEx.Call(uintptr(unsafe.Pointer(&area)), uintptr(style), 0, uintptr(ex))
	hwnd, _, callErr := createWindow.Call(
		uintptr(ex),
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		uintptr(style),
		cwUseDefault, cwUseDefault,
		uintptr(area.Right-area.Left), uintptr(area.Bottom-area.Top),
		0, 0, instance, 0,
	)
	if hwnd == 0 {
		return winErr(callErr)
	}
	d.hwnd.Store(hwnd)
	registerConfirmDialog(hwnd, d)

	pad := m.s(14)
	labelW := m.s(86)
	valX := pad + labelW + m.s(6)
	valW := width - valX - pad
	rowH := m.s(22)
	btnW := m.s(92)
	btnH := m.s(26)

	details := formatConfirmDetails(d.req)

	y := pad
	if _, err := d.child("Static", "An application is requesting to sign with your SSH key:", 0, 0, pad, y, width-2*pad, rowH, 0); err != nil {
		d.destroy()
		return err
	}
	y += m.s(28)

	rows := []struct{ label, value string }{
		{"Action:", details.action},
		{"Application:", details.caller},
		{"Key:", details.keyLabel},
		{"Fingerprint:", details.fingerprint},
	}
	for _, r := range rows {
		if _, err := d.child("Static", r.label, 0, 0, pad, y+m.s(2), labelW, rowH, 0); err != nil {
			d.destroy()
			return err
		}
		if _, err := d.child("Edit", r.value, esAutoHScroll|esReadOnly|wsTabStop, 0, valX, y, valW, rowH, 0); err != nil {
			d.destroy()
			return err
		}
		y += m.s(26)
	}

	y += m.s(8)
	if d.timerLbl, err = d.child("Static", formatCountdown(d.remaining), 0, 0, pad, y, width-2*pad, rowH, idConfirmTimerLbl); err != nil {
		d.destroy()
		return err
	}

	buttonY := height - pad - btnH
	// Omit the & mnemonic on Allow and keep it briefly disabled on open so a
	// stray keystroke while the user is typing cannot accidentally approve.
	if d.allowBtn, err = d.child("Button", "Allow", bsPushButton|wsTabStop, 0, width-pad-2*btnW-m.s(8), buttonY, btnW, btnH, idConfirmAllow); err != nil {
		d.destroy()
		return err
	}
	enableWindow.Call(d.allowBtn, 0)
	if d.denyBtn, err = d.child("Button", "&Deny", bsDefPushButton|wsTabStop, 0, width-pad-btnW, buttonY, btnW, btnH, idConfirmDeny); err != nil {
		d.destroy()
		return err
	}
	return nil
}

func (d *confirmDialog) child(class, title string, style, ex uint32, x, y, w, h int32, id uintptr) (uintptr, error) {
	hwnd, err := createChild(class, title, style, ex, x, y, w, h, d.hwnd.Load(), id)
	if err != nil {
		return 0, err
	}
	setChildFont(hwnd, d.m.font)
	return hwnd, nil
}

func (d *confirmDialog) destroy() {
	if h := d.hwnd.Swap(0); h != 0 {
		unregisterConfirmDialog(h)
		destroyWindow.Call(h)
	}
}

type confirmDetails struct {
	action      string
	caller      string
	keyLabel    string
	fingerprint string
}

func formatConfirmDetails(req backend.ConfirmRequest) confirmDetails {
	keyLabel := "(unnamed key)"
	if req.Key != nil {
		comment := backend.SanitizeDisplayString(req.Key.Comment, 128)
		keyType := backend.SanitizeDisplayString(req.Key.Type(), 64)
		switch {
		case comment != "" && keyType != "":
			keyLabel = fmt.Sprintf("%s (%s)", comment, keyType)
		case comment != "":
			keyLabel = comment
		case keyType != "":
			keyLabel = keyType
		}
	}
	fp := backend.SanitizeDisplayString(req.Fingerprint, 128)
	if fp == "" {
		fp = "(unavailable)"
	}
	return confirmDetails{
		action:      req.Action.Summary(),
		caller:      req.Caller.Summary(),
		keyLabel:    keyLabel,
		fingerprint: fp,
	}
}

func formatCountdown(seconds int) string {
	if seconds <= 0 {
		return "Request timed out - denying."
	}
	return fmt.Sprintf("Auto-denying in %ds if no response.", seconds)
}

func isValidAllowCommand(wParam, lParam, allowBtn uintptr) bool {
	return allowBtn != 0 &&
		commandID(wParam) == idConfirmAllow &&
		commandNotify(wParam) == bnClicked &&
		lParam == allowBtn
}

func confirmWindowProc(window uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	d := lookupConfirmDialog(window)
	if d == nil {
		result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
		return result
	}
	switch msg {
	case dmGetDefID:
		return (dcHasDefID << 16) | idConfirmDeny
	case wmTimer:
		switch wParam {
		case confirmArmTimerID:
			killTimer.Call(window, confirmArmTimerID)
			d.armed = true
			if d.allowBtn != 0 {
				enableWindow.Call(d.allowBtn, 1)
			}
			return 0
		case confirmTimerID:
			if d.remaining > 0 {
				d.remaining--
			}
			setWindowText(d.timerLbl, formatCountdown(d.remaining))
			return 0
		}
	case wmCommand:
		switch commandID(wParam) {
		case idConfirmAllow:
			if d.armed && isValidAllowCommand(wParam, lParam, d.allowBtn) {
				d.allowed = true
				destroyWindow.Call(window)
			}
			return 0
		case idConfirmDeny, idOK:
			// idOK can be synthesized by IsDialogMessage if no button has focus; fail closed.
			d.allowed = false
			destroyWindow.Call(window)
			return 0
		}
	case wmClose:
		d.allowed = false
		destroyWindow.Call(window)
		return 0
	case wmDestroy:
		killTimer.Call(window, confirmTimerID)
		killTimer.Call(window, confirmArmTimerID)
		d.hwnd.Store(0)
		unregisterConfirmDialog(window)
		postQuitMessage.Call(0)
		return 0
	}
	result, _, _ := defWindowProc.Call(window, uintptr(msg), wParam, lParam)
	return result
}
