//go:build windows

package cygwin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const application = "OmniSSHAgent"

type ownerMarker struct {
	Version     int    `json:"version"`
	Application string `json:"application"`
	PID         int    `json:"pid"`
	Nonce       string `json:"nonce"`
}

// Keep both identities and exact contents. An identical copy at a reused path
// is no longer the file this instance published.
type installedFile struct {
	info os.FileInfo
	data []byte
}

type socketPair struct {
	socket, owner installedFile
}

func (c *Component) writeFiles(port int, nonce []byte) (*socketPair, error) {
	security, err := newSocketSecurity()
	if err != nil {
		return nil, err
	}
	socket := []byte(fmt.Sprintf("!<socket >%d s %s", port, nonceText(nonce)))
	marker, err := json.Marshal(ownerMarker{1, application, os.Getpid(), hex.EncodeToString(nonce)})
	if err != nil {
		return nil, err
	}
	// Publish the ready-to-use descriptor last. Neither move may replace
	// something that appeared after prepareExisting.
	owner, err := security.installFile(c.path+".owner", marker, windows.FILE_ATTRIBUTE_NORMAL)
	if err != nil {
		return nil, fmt.Errorf("write owner marker: %w", err)
	}
	desc, err := security.installFile(c.path, socket, windows.FILE_ATTRIBUTE_SYSTEM|windows.FILE_ATTRIBUTE_READONLY)
	if err != nil {
		if f, openErr := openForCleanup(c.path + ".owner"); openErr == nil {
			defer f.Close()
			if owner.matches(f) {
				_ = deleteFile(f)
			}
		}
		return nil, fmt.Errorf("write socket description: %w", err)
	}
	return &socketPair{socket: desc, owner: owner}, nil
}

func (s socketSecurity) installFile(path string, data []byte, attributes uint32) (_ installedFile, err error) {
	tmp, err := s.createTemp(path, attributes)
	if err != nil {
		return installedFile{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, deleteFile(tmp))
		}
		err = errors.Join(err, tmp.Close())
	}()
	if _, err := tmp.Write(data); err != nil {
		return installedFile{}, err
	}
	info, err := tmp.Stat()
	if err != nil {
		return installedFile{}, err
	}
	if err := publishFile(tmp, path); err != nil {
		return installedFile{}, err
	}
	if err := s.verify(windows.Handle(tmp.Fd())); err != nil {
		return installedFile{}, err
	}
	return installedFile{info: info, data: data}, nil
}

// Rename the checked file itself, without replacing an existing destination.
func publishFile(f *os.File, path string) error {
	abs, err := filepath.Abs(path)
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

func (c *Component) prepareExisting() error {
	// Alternate data streams share their host's security descriptor and
	// cannot be protected or cleaned up as independent socket files.
	if strings.Contains(c.path[len(filepath.VolumeName(c.path)):], ":") {
		return errors.New("Cygwin socket must not be an alternate data stream")
	}
	_, socketErr := os.Lstat(c.path)
	_, ownerErr := os.Lstat(c.path + ".owner")
	if errors.Is(socketErr, os.ErrNotExist) && errors.Is(ownerErr, os.ErrNotExist) {
		return nil
	}
	if socketErr != nil || ownerErr != nil {
		return errors.New("Cygwin socket conflict: socket and owner marker must both exist")
	}
	return removePair(c.path, nil)
}

// Deny writes and renames while inspecting the pair. Delete through the same
// handles so no path lookup can redirect cleanup after validation.
func openForCleanup(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.DELETE, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	if err := checkSocketFile(h); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func checkSocketFile(h windows.Handle) error {
	var info windows.ByHandleFileInformation
	kind, err := windows.GetFileType(h)
	if err != nil || kind != windows.FILE_TYPE_DISK || windows.GetFileInformationByHandle(h, &info) != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 ||
		info.NumberOfLinks != 1 || info.FileSizeHigh != 0 || info.FileSizeLow > 4096 {
		return errors.New("unrecognized socket or owner file")
	}
	return nil
}

func (original installedFile) matches(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || !os.SameFile(original.info, info) {
		return false
	}
	data, err := io.ReadAll(f)
	return err == nil && bytes.Equal(data, original.data)
}

func removePair(path string, original *socketPair) error {
	socket, err := openForCleanup(path)
	if err != nil {
		return fmt.Errorf("open Cygwin socket for cleanup: %w", err)
	}
	defer socket.Close()
	owner, err := openForCleanup(path + ".owner")
	if err != nil {
		return fmt.Errorf("open Cygwin owner for cleanup: %w", err)
	}
	defer owner.Close()
	if original != nil {
		if !original.owner.matches(owner) || !original.socket.matches(socket) {
			return errors.New("Cygwin socket or owner changed since startup")
		}
	} else if err := verifyStale(socket, owner); err != nil {
		return err
	}
	if err := deleteFile(socket); err != nil {
		return fmt.Errorf("remove Cygwin socket: %w", err)
	}
	return deleteFile(owner)
}

func verifyStale(socket, owner *os.File) error {
	data, err := io.ReadAll(owner)
	if err != nil {
		return err
	}
	var marker ownerMarker
	if json.Unmarshal(data, &marker) != nil || marker.Version != 1 || marker.Application != application ||
		marker.PID < 0 || uint64(marker.PID) > 1<<32-1 {
		return errors.New("Cygwin socket conflict: untrusted owner marker")
	}
	desc, err := io.ReadAll(socket)
	if err != nil {
		return err
	}
	nonce, ok := parseSocketNonce(string(desc))
	if !ok || marker.Nonce != hex.EncodeToString(nonce) {
		return errors.New("Cygwin socket conflict: nonce mismatch")
	}
	if processAlive(marker.PID) {
		return fmt.Errorf("Cygwin socket conflict: owner process %d is running", marker.PID)
	}
	return nil
}

func deleteFile(f *os.File) error {
	// FILE_DISPOSITION_INFO_EX on Windows 11 can delete the read-only
	// descriptor without changing any attributes on the path.
	const (
		dispositionDelete         = 0x01
		dispositionIgnoreReadOnly = 0x10
	)
	flags := [4]byte{dispositionDelete | dispositionIgnoreReadOnly}
	return windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfoEx, &flags[0], uint32(len(flags)))
}
