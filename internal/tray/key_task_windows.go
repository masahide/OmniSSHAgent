//go:build windows

package tray

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh/agent"
)

type keyList struct {
	keys   []*agent.Key
	labels []string
}

type keyResult struct {
	list keyList
	err  error
}

type passwordRequest struct {
	name  string
	reply chan []byte
}

// One job at a time per dialog. No HWND or Go pointer crosses the Win32
// message queue. A short-lived WM_TIMER drains only this dialog's channels.
type keyTask struct {
	password chan passwordRequest
	result   chan keyResult
}

type keyAction func(keySession, *keyTask) error

func startKeyTask(s keySession, action keyAction) *keyTask {
	task := &keyTask{password: make(chan passwordRequest), result: make(chan keyResult, 1)}
	go func() {
		var result keyResult
		if result.err = s.ctx.Err(); result.err == nil && action != nil {
			result.err = action(s, task)
		}
		if result.err == nil {
			result.err = s.ctx.Err()
		}
		if result.err == nil {
			result.list, result.err = listKeys(s.agent)
			if result.err != nil && action != nil {
				result.err = fmt.Errorf("The agent accepted the change but the list could not be updated. Use Refresh before retrying.\n\n%w", result.err)
			}
		}
		// The dialog may already be gone. Never wait for it to read.
		task.result <- result
	}()
	return task
}

func addFile(path string) keyAction {
	return func(s keySession, task *keyTask) error {
		return addKeyFromFile(s.add, path, func() ([]byte, bool) {
			return task.ask(s.ctx, filepath.Base(path))
		})
	}
}

func (t *keyTask) ask(ctx context.Context, name string) ([]byte, bool) {
	req := passwordRequest{name: name, reply: make(chan []byte)}
	select {
	case t.password <- req:
	case <-ctx.Done():
		return nil, false
	}
	select {
	case pass := <-req.reply:
		if ctx.Err() != nil {
			clear(pass)
			return nil, false
		}
		return pass, pass != nil
	case <-ctx.Done():
		return nil, false
	}
}

func (r passwordRequest) respond(ctx context.Context, pass []byte, ok bool) {
	if !ok {
		clear(pass)
		pass = nil
	}
	// An unbuffered handoff gives exactly one side ownership of the buffer.
	select {
	case r.reply <- pass:
	case <-ctx.Done():
		clear(pass)
	}
}

func listKeys(b backend.Backend) (keyList, error) {
	var out keyList
	now := time.Now()
	appendKey := func(key *agent.Key, meta *backend.KeyMetadata) {
		if key == nil {
			return
		}
		out.keys = append(out.keys, key)
		out.labels = append(out.labels, formatListedKeyWithMeta(key, meta, now))
	}
	if lister, ok := b.(backend.MetadataLister); ok {
		metas, err := lister.ListMetadata()
		if err != nil {
			return out, err
		}
		for i := range metas {
			appendKey(metas[i].Key, &metas[i])
		}
	} else {
		keys, err := b.List()
		if err != nil {
			return out, err
		}
		for _, key := range keys {
			appendKey(key, nil)
		}
	}
	return out, nil
}

const keyTimerID = 1

func (d *keysDialog) begin(progress string, action keyAction) {
	if d.busy() || d.session.ctx.Err() != nil {
		return
	}
	if action != nil && !d.canChange() {
		return
	}
	if timer, _, err := setTimer.Call(d.hwnd, keyTimerID, 40, 0); timer == 0 {
		showError(d.hwnd, "Manage keys", winErr(err))
		return
	}
	d.pending = startKeyTask(d.session, action)
	d.setControls(progress)
}

func (d *keysDialog) poll() {
	if d.pending == nil || d.session.ctx.Err() != nil {
		return
	}
	select {
	case req := <-d.pending.password:
		pass, ok := promptPassphrase(d.hwnd, req.name)
		req.respond(d.session.ctx, pass, ok)
	case result := <-d.pending.result:
		killTimer.Call(d.hwnd, keyTimerID)
		d.pending = nil
		if result.err == nil {
			d.keys = result.list.keys
			listReset(d.list)
			for _, label := range result.list.labels {
				listAdd(d.list, label)
			}
			listUpdateHorizontalExtent(d.list, d.m.font, result.list.labels)
		}
		d.setControls("")
		if result.err != nil && !errors.Is(result.err, errDialogCanceled) && !errors.Is(result.err, context.Canceled) {
			showError(d.hwnd, "Manage keys", result.err)
		}
	default:
	}
}

func (d *keysDialog) busy() bool { return d.pending != nil || d.choosing }

func (d *keysDialog) canChange() bool {
	if d.busy() || d.session.ctx.Err() != nil {
		return false
	}
	if err := d.mutationError(); err != nil {
		d.setControls("")
		return false
	}
	return true
}

func (d *keysDialog) setControls(progress string) {
	allowChanges, allowRefresh := uintptr(1), uintptr(1)
	if err := d.mutationError(); err != nil {
		if progress != "" {
			progress += " "
		}
		progress += err.Error()
		allowChanges = 0
	}
	if d.busy() {
		allowChanges, allowRefresh = 0, 0
	}
	enableWindow.Call(d.addButton, allowChanges)
	enableWindow.Call(d.removeButton, allowChanges)
	enableWindow.Call(d.refreshButton, allowRefresh)
	setWindowText(d.status, progress)
}
