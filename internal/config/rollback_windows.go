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

// SaveWithRollback replaces an existing configuration and returns a function
// that can restore its exact contents if a related settings change fails.
func SaveWithRollback(path string, cfg Config) (func() error, error) {
	return saveWithRollback(path, cfg, replaceWithBackup)
}

func saveWithRollback(path string, cfg Config, replace func(path, staged, backup string) error) (func() error, error) {
	previous, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read previous configuration: %w", err)
	}
	saved, err := save(path, cfg)
	if err != nil {
		return nil, err
	}
	return func() error {
		return writeWith(path, previous, func(staged, path string) error {
			return restoreConfig(path, staged, saved, replace)
		})
	}, nil
}

func restoreConfig(path, staged string, saved []byte, replace func(path, staged, backup string) error) error {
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
	if !bytes.Equal(current, saved) {
		return errors.New("configuration changed since it was saved. The newer file was left in place")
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
			return fmt.Errorf("rollback failed. The displaced configuration is back at %s: %w", path, err)
		}
		return fmt.Errorf("restore failed (%w). Check the recovery file at %s", err, backup)
	}
	if err := discardUnchangedBackup(backup, saved); err != nil {
		return fmt.Errorf("%w. The displaced configuration was kept at %s", err, backup)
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
		return errors.New("configuration changed during rollback")
	}
	remove := byte(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1)
}
