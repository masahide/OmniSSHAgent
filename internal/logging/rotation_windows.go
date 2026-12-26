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
	dispose func(*os.File) error
}

func createAuditFile(path string) (*os.File, error) {
	return openProtectedAuditFile(path, createAudit)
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

// Hold delete access to all generations before the first rename. An existing
// reader that disallows renames then blocks rotation without aging any file.
func (r auditRotation) rotate(base string, backups int) (*os.File, error) {
	files := make([]*os.File, backups+1)
	for i := range files {
		f, err := openProtectedAuditFile(auditPath(base, i), rotateAudit)
		if i > 0 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		files[i] = f
	}

	// Move the oldest aside until the new active file exists. Each rename
	// uses the verified handle and refuses to replace an unexpected file.
	var moved []*os.File
	undo := func(cause error) error {
		for i := len(moved) - 1; i >= 0; i-- {
			if err := renameAuditFile(moved[i], moved[i].Name()); err != nil {
				cause = errors.Join(cause, fmt.Errorf("restore audit generation: %w", err))
			}
		}
		return cause
	}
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
			return nil, undo(err)
		}
		moved = append(moved, f)
	}
	active, err := r.create(base)
	if err != nil {
		return nil, undo(err)
	}
	created, err := active.Stat()
	if err != nil {
		return nil, undo(errors.Join(err, discardNewAuditFile(active)))
	}
	if oldest := files[backups]; oldest != nil {
		if err := r.dispose(oldest); err != nil {
			return nil, undo(errors.Join(fmt.Errorf("remove oldest audit generation: %w", err), discardNewAuditFile(active)))
		}
	}
	// A handle holding DELETE access would exclude ordinary readers. After
	// commit, restore normal sharing and verify the new file's identity.
	if err := active.Close(); err != nil {
		return nil, err
	}
	return openCheckedAuditFile(base, appendAudit, verifyAuditProtection, created)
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
