//go:build windows

package logging

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

func auditPath(base string, index int) string {
	if index == 0 {
		return base
	}
	return base + "." + strconv.Itoa(index)
}

type auditRotation struct {
	create  func(string) (*os.File, error)
	reopen  func(string, os.FileInfo) (*os.File, error)
	dispose func(*os.File) error
}

func createAuditFile(path string) (*os.File, error) {
	return openProtectedAuditFile(path, createAudit)
}

func reopenAuditFile(path string, created os.FileInfo) (*os.File, error) {
	return openCheckedAuditFile(path, appendAudit, verifyAuditProtection, created)
}

func removeAuditFile(f *os.File) error {
	remove := byte(1)
	return windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfo, &remove, 1)
}

// Release only the empty file created by this rotation. It must be closed
// before renaming the previous active file back to its original name.
func discardNewAuditFile(f *os.File) error {
	err := removeAuditFile(f)
	return errors.Join(err, f.Close())
}

// Keep the oldest generation until we have a verified append handle.
// Before creation, retries must use CREATE_NEW. After creation, they can
// only reopen that exact empty file. Neither state accepts a startup open.
type auditHandoff struct {
	created os.FileInfo
	oldest  *os.File
}

func (a *AuditLogger) closeHandoffLocked() error {
	h := a.pending
	a.pending = nil
	if h != nil && h.oldest != nil {
		return h.oldest.Close()
	}
	return nil
}

func (a *AuditLogger) finishRotationLocked() error {
	h := a.pending
	if h.created == nil {
		active, err := a.rotation.create(a.Path())
		if err != nil {
			return err
		}
		created, err := active.Stat()
		if err != nil {
			return errors.Join(err, discardNewAuditFile(active))
		}
		h.created = created
		// Release DELETE access so ordinary readers can open the active log.
		if err := active.Close(); err != nil {
			return err
		}
	}

	f, err := a.rotation.reopen(a.Path(), h.created)
	if err != nil {
		return err
	}
	if h.oldest != nil {
		if err := a.rotation.dispose(h.oldest); err != nil {
			return errors.Join(fmt.Errorf("remove oldest audit generation: %w", err), f.Close())
		}
	}
	_ = a.closeHandoffLocked()
	a.file = f
	return nil
}

func (a *AuditLogger) undoRotationLocked(moved []*os.File, cause error) error {
	// Remove only our original empty file, verified on the delete handle.
	// If another file or a reader prevents this, retry the handoff later.
	if h := a.pending; h != nil && h.created != nil {
		empty, err := openCheckedAuditFile(a.Path(), rotateAudit, verifyAuditProtection, h.created)
		if err != nil {
			return errors.Join(cause, err)
		}
		if err := discardNewAuditFile(empty); err != nil {
			return errors.Join(cause, err)
		}
		h.created = nil
	}
	for i := len(moved) - 1; i >= 0; i-- {
		f := moved[i]
		if err := renameAuditFile(f, f.Name()); err != nil {
			cause = errors.Join(cause, fmt.Errorf("restore audit generation: %w", err))
			// The previous active file is restored first. If its name is
			// occupied, keep all generations shifted and retry CREATE_NEW.
			if f.Name() == a.Path() {
				return cause
			}
		}
	}
	return errors.Join(cause, a.closeHandoffLocked())
}

// Hold delete access to all generations before the first rename. An existing
// reader that disallows renames then blocks rotation without aging any file.
func (a *AuditLogger) rotateLocked() error {
	if err := a.closeFileLocked(); err != nil {
		return err
	}
	base, backups := a.Path(), a.maxBackups
	files := make([]*os.File, backups+1)
	defer func() {
		for _, f := range files {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	for i := range files {
		f, err := openProtectedAuditFile(auditPath(base, i), rotateAudit)
		if i > 0 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		files[i] = f
	}

	// Each rename uses the verified handle and refuses to replace a file.
	var moved []*os.File
	for i := backups; i >= 0; i-- {
		f := files[i]
		if f == nil {
			continue
		}
		dst := auditPath(base, i+1)
		if i == backups {
			dst = base + ".rotating"
		}
		if err := renameAuditFile(f, dst); err != nil {
			return a.undoRotationLocked(moved, err)
		}
		moved = append(moved, f)
	}

	// Transfer the staged handle to the logger until commit, undo or Close.
	a.pending = &auditHandoff{oldest: files[backups]}
	files[backups] = nil
	if err := a.finishRotationLocked(); err != nil {
		return a.undoRotationLocked(moved, err)
	}
	return nil
}

// FILE_RENAME_INFO has a variable-length UTF-16 name. Leaving the flags and
// root handle zero selects a full path with replacement disabled.
func renameAuditFile(f *os.File, dst string) error {
	abs, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	name, err := windows.UTF16FromString(abs)
	if err != nil {
		return err
	}
	type renameInfo struct {
		flags  uint32
		root   windows.Handle
		length uint32
		name   [1]uint16
	}
	offset := int(unsafe.Offsetof(renameInfo{}.name))
	buf := make([]byte, offset+2*len(name))
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	info.length = uint32(2 * (len(name) - 1))
	copy(unsafe.Slice(&info.name[0], len(name)), name)
	return windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileRenameInfo, &buf[0], uint32(len(buf)))
}
