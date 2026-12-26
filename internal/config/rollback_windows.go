//go:build windows

package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Snapshot binds the configuration used for a Settings merge to the exact
// bytes that may be displaced by that save.
type Snapshot struct {
	Config Config
	path   string
	data   []byte
}

func LoadSnapshot(path string) (Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read configuration: %w", err)
	}
	cfg, err := Decode(bytes.NewReader(data))
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Config: cfg, path: path, data: data}, nil
}

// ErrConfigChanged is safe to retry with a fresh snapshot. Nothing has been
// replaced. Conflicts discovered after replacement require manual recovery.
var ErrConfigChanged = errors.New("configuration changed before saving. The newer file was left in place. Review it and try again")

// InstalledError means Windows installed the staged bytes, but we could
// not safely discard the displaced file. Retrying the write is unsafe.
type InstalledError struct {
	RecoveryPath string
	Err          error
}

func (e *InstalledError) Error() string {
	return fmt.Sprintf("config.toml was replaced, but %v. The displaced configuration was kept at %s", e.Err, e.RecoveryPath)
}

func (e *InstalledError) Unwrap() error { return e.Err }

// PartialReplacementError means the replacement failed and the displaced
// file could not be returned to its old name. The staged file was not installed.
type PartialReplacementError struct {
	RecoveryPath string
	Err          error
}

func (e *PartialReplacementError) Error() string {
	return fmt.Sprintf("replacement failed (%v). Check the recovery file at %s", e.Err, e.RecoveryPath)
}

func (e *PartialReplacementError) Unwrap() error { return e.Err }

type replaceFunc func(path, staged, backup string) error

// SaveWithRollback guards both the initial replacement and any later restore.
func (s Snapshot) SaveWithRollback(cfg Config) (func() error, error) {
	return s.saveWithRollback(cfg, replaceWithBackup, replaceWithBackup)
}

func (s Snapshot) saveWithRollback(cfg Config, install, restore replaceFunc) (func() error, error) {
	saved, err := encodeConfig(cfg)
	if err != nil {
		return nil, err
	}
	if err := writeWith(s.path, saved, func(staged, path string) error {
		return replaceChecked(path, staged, s.data, install, ErrConfigChanged)
	}); err != nil {
		return nil, err
	}
	return func() error {
		return writeWith(s.path, s.data, func(staged, path string) error {
			return replaceChecked(path, staged, saved, restore, errors.New("configuration changed since it was saved. The newer file was left in place"))
		})
	}, nil
}

func replaceChecked(path, staged string, expected []byte, replace replaceFunc, conflict error) error {
	// Give the backup its own name on the same volume. Remove the directory
	// only when empty so a conflict always leaves the recovery file intact.
	dir, err := os.MkdirTemp(filepath.Dir(path), ".config-recovery-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	backup := filepath.Join(dir, "config.toml")

	// Check after the temporary file has been written and flushed.
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, expected) {
		return conflict
	}

	// An editor can still save between the comparison and replacement.
	// Keep the file actually displaced by Windows until we verify it.
	if err := replace(path, staged, backup); err != nil {
		if _, statErr := os.Lstat(backup); errors.Is(statErr, os.ErrNotExist) {
			return err
		}
		// A partial ReplaceFileW failure can leave only the backup. MoveFile
		// will restore that name only if another writer hasn't claimed it.
		src, srcErr := windows.UTF16PtrFromString(backup)
		dst, dstErr := windows.UTF16PtrFromString(path)
		if srcErr == nil && dstErr == nil && windows.MoveFile(src, dst) == nil {
			return fmt.Errorf("replacement failed. The displaced configuration is back at %s: %w", path, err)
		}
		return &PartialReplacementError{RecoveryPath: backup, Err: err}
	}
	if err := discardUnchangedBackup(backup, expected); err != nil {
		return &InstalledError{RecoveryPath: backup, Err: err}
	}
	return nil
}

var replaceFileW = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReplaceFileW")

func replaceWithBackup(path, staged, backup string) error {
	dst, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	src, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return err
	}
	bak, err := windows.UTF16PtrFromString(backup)
	if err != nil {
		return err
	}
	ok, _, callErr := replaceFileW.Call(uintptr(unsafe.Pointer(dst)), uintptr(unsafe.Pointer(src)), uintptr(unsafe.Pointer(bak)), 0, 0, 0)
	if ok == 0 {
		return callErr
	}
	return nil
}

// Hold the same handle for comparison and deletion. An outstanding writer,
// unexpected contents or an unreadable backup must leave the file recoverable.
func discardUnchangedBackup(path string, saved []byte) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.DELETE, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(len(saved))+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(data, saved) {
		return errors.New("configuration changed during replacement")
	}
	remove := byte(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1)
}
