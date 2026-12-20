//go:build windows

package tray

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/masahide/OmniSSHAgent/internal/backend/openssh"
	"github.com/masahide/OmniSSHAgent/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func receiveKeyEvent[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for key task")
	}
	var zero T
	return zero
}

func TestManageKeysStalledPipe(t *testing.T) {
	// The first and third connections consume List but withhold the reply
	// until the client disconnects. The second connection is healthy.
	cfg := config.Default()
	cfg.Backend.Pipe = fmt.Sprintf(`\\.\pipe\OmniSSHAgent-Test-%d-key-tasks`, os.Getpid())
	listener, err := winio.ListenPipe(cfg.Backend.Pipe, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted, disconnected := make(chan bool, 2), make(chan bool, 2)
	go func() {
		for i := 0; i < 3; i++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if i == 1 {
				_ = agent.ServeAgent(agent.NewKeyring(), conn)
			} else {
				_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
				_, err = io.CopyN(io.Discard, conn, 5)
				accepted <- err == nil
				_, err = io.Copy(io.Discard, conn)
				disconnected <- err == nil
			}
			conn.Close()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := testTray(t, cfg, openssh.New(cfg.Backend.Pipe, time.Second))
	tr.ctx, tr.onQuit = ctx, cancel
	// Use the real tray callback without registering a notification icon.
	window, err := createPopup("OmniSSHAgentTestTray", "Test", 100, 100, 0, callback)
	if err != nil {
		t.Fatal(err)
	}
	tr.window = window
	activeMu.Lock()
	active = tr
	activeMu.Unlock()
	t.Cleanup(func() {
		activeMu.Lock()
		active = nil
		activeMu.Unlock()
		tr.close()
	})
	stalled := func() *keysDialog {
		t.Helper()
		d := hiddenKeys(t, tr, window)
		if !receiveKeyEvent(t, accepted) {
			t.Fatal("pipe never received List")
		}
		first := d.pending
		sendMessage.Call(d.hwnd, wmCommand, idRefreshKeys, 0)
		if first == nil || d.pending != first || enabled(d.addButton) || enabled(d.removeButton) || enabled(d.refreshButton) || windowText(d.status) == "" {
			t.Fatal("duplicate dispatch or missing pending state")
		}
		return d
	}
	checkCanceled := func(task *keyTask) {
		t.Helper()
		if !errors.Is(receiveKeyEvent(t, task.result).err, context.Canceled) || !receiveKeyEvent(t, disconnected) {
			t.Fatal("client did not cancel and disconnect")
		}
	}
	d := stalled()
	first := d.pending
	sendMessage.Call(d.hwnd, wmClose, 0, 0)
	if d.hwnd != 0 || keysDlg != nil || ctx.Err() != nil {
		t.Fatal("close was not scoped to this dialog")
	}
	reopened := hiddenKeys(t, tr, window)
	finishKeys(t, reopened)
	checkCanceled(first)
	if !enabled(reopened.addButton) || windowText(reopened.status) != "" || len(reopened.keys) != 0 {
		t.Fatal("new dialog failed to recover")
	}
	reopened.close()

	d = stalled()
	last := d.pending
	// Dispatch a queued Quit through the hidden tray while List is stuck.
	dispatch := func(msgID uint32, wp uintptr) {
		t.Helper()
		if ok, _, _ := postMessage.Call(window, uintptr(msgID), wp, 0); ok == 0 {
			t.Fatal("post failed")
		}
		var msg message
		if ok, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), window, uintptr(msgID), uintptr(msgID)); int32(ok) <= 0 {
			t.Fatal("get message failed")
		}
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
	dispatch(wmCommand, menuQuit)
	receiveKeyEvent(t, ctx.Done())
	checkCanceled(last)
	dispatch(wmClose, 0)
	if tr.window != 0 || d.hwnd != 0 {
		t.Fatal("quit did not close owned windows")
	}
	// Consume the tray's WM_QUIT before returning this OS thread to Go.
	var msg message
	const wmQuit = 0x0012
	if ok, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, wmQuit, wmQuit, 1); ok == 0 || msg.Message != wmQuit {
		t.Fatal("expected WM_QUIT")
	}
}

func TestImportClearsBuffers(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("test key generation failed")
	}
	defer clear(key)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte("test"))
	if err != nil {
		t.Fatal("test key encoding failed")
	}
	defer clear(block.Bytes)
	for _, tc := range []struct {
		name              string
		accepted, success bool
	}{
		{"success", true, true}, {"wrong", true, false}, {"cancel", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := pem.EncodeToMemory(block)
			pass := []byte("test")
			if tc.name == "wrong" {
				pass[0]++
			}
			_, err := parseImport(data, func() ([]byte, bool) { return pass, tc.accepted })
			if (err == nil) != tc.success {
				t.Fatal("unexpected import status")
			}
			if !bytes.Equal(data, make([]byte, len(data))) || !bytes.Equal(pass, make([]byte, len(pass))) {
				t.Fatal("import data was retained")
			}
		})
	}
	bad := []byte("malformed")
	if _, err := parseImport(bad, nil); err == nil || !bytes.Equal(bad, make([]byte, len(bad))) {
		t.Fatal("missing cleanup after parse error")
	}
}

func TestKeyTaskCancelDuringPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	task := startKeyTask(keySession{ctx: ctx}, func(s keySession, task *keyTask) error {
		if _, ok := task.ask(s.ctx, "test"); ok {
			return errors.New("canceled prompt accepted")
		}
		return errDialogCanceled
	})
	req := receiveKeyEvent(t, task.password)
	cancel()
	if !errors.Is(receiveKeyEvent(t, task.result).err, errDialogCanceled) {
		t.Fatal("prompt kept a worker alive")
	}
	late := []byte("late")
	req.respond(ctx, late, true)
	if !bytes.Equal(late, make([]byte, len(late))) {
		t.Fatal("late response was retained")
	}
}

func TestImportWorkerRechecksAfterPrompt(t *testing.T) {
	cfg := config.Default()
	b := &keyRecorder{}
	tr := testTray(t, cfg, b)
	d := hiddenKeys(t, tr, 0)
	finishKeys(t, d)
	path := filepath.Join(t.TempDir(), "generated")
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("test key generation failed")
	}
	defer clear(key)
	if err := writePrivateKey(path, key, []byte("test")); err != nil {
		t.Fatal("test key encoding failed")
	}
	for _, change := range []bool{false, true} {
		task := startKeyTask(d.session, addFile(path))
		req := receiveKeyEvent(t, task.password)
		if change {
			cfg.Backend.Type = config.BackendEmbedded
			if err := config.Save(tr.configPath, cfg); err != nil {
				t.Fatal(err)
			}
		}
		pass := []byte("test")
		req.respond(d.session.ctx, pass, true)
		result := receiveKeyEvent(t, task.result)
		if !bytes.Equal(pass, make([]byte, len(pass))) || b.adds != 1 {
			t.Fatal("unexpected import or retained response")
		}
		if (!change && result.err != nil) || (change && !errors.Is(result.err, errSavedTarget)) {
			t.Fatal("wrong import outcome")
		}
	}
}

func TestPasswordEditUnicode(t *testing.T) {
	tr := testTray(t, config.Default(), &keyRecorder{})
	d := hiddenKeys(t, tr, 0)
	finishKeys(t, d)
	const sample = "Tést 日本語 ﹠ 🔑"
	edit, err := createChild("Edit", sample, esPassword|esAutoHScroll, 0, 0, 0, 100, 20, d.hwnd, idPassEdit)
	if err != nil {
		t.Fatal(err)
	}
	got := passwordBytes(edit)
	defer clear(got)
	if !bytes.Equal(got, []byte(sample)) {
		t.Fatal("UTF-16 edit text was not converted faithfully")
	}
}
