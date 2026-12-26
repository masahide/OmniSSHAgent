//go:build windows

// caller_windows.go resolves Windows client process names, executable paths,
// and timestamp-verified parent process lineage without querying command lines.

package backend

import (
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// LookupProcess resolves the base executable name and full path for pid.
// If the process has already exited or cannot be queried, empty strings are returned.
func LookupProcess(pid uint32) (name string, exePath string) {
	name, exePath, _ = lookupProcessInfo(pid)
	return name, exePath
}

// ResolveCallerDetails lazily populates ProcessName, ExecutablePath, and
// timestamp-verified parent lineage from c.PID when they have not already been
// supplied (for example, by unit tests).
func ResolveCallerDetails(c CallerInfo) CallerInfo {
	if c.PID != 0 && c.ProcessName == "" && c.ExecutablePath == "" {
		c.ProcessName, c.ExecutablePath, c.Parents, c.AncestryVerified = LookupProcessLineage(c.PID, 4)
	}
	return c
}

// LookupProcessLineage resolves the process name, executable path, and up to
// maxDepth ancestor processes using a Win32 process snapshot. Ancestor walking
// stops whenever either process creation timestamp cannot be verified or a
// candidate parent was created after its child, preventing recycled-PID
// misattribution. Command lines are intentionally never queried.
func LookupProcessLineage(pid uint32, maxDepth int) (name string, exePath string, parents []ProcessInfo, ancestryVerified bool) {
	if pid == 0 {
		return "", "", nil, false
	}
	var childCreated int64
	name, exePath, childCreated = lookupProcessInfo(pid)
	if maxDepth <= 0 || childCreated == 0 {
		return name, exePath, nil, false
	}

	parentMap := snapshotParentPIDs()
	if len(parentMap) == 0 {
		return name, exePath, nil, false
	}

	seen := map[uint32]struct{}{pid: {}}
	cur := pid
	curCreated := childCreated
	for depth := 0; depth < maxDepth; depth++ {
		ppid, ok := parentMap[cur]
		if !ok || ppid == 0 {
			break
		}
		if _, dup := seen[ppid]; dup {
			break
		}
		seen[ppid] = struct{}{}

		pName, pPath, pCreated := lookupProcessInfo(ppid)
		// Require verified creation timestamps on both child and parent so
		// recycled PIDs or inaccessible processes are not misattributed.
		if pCreated == 0 || pCreated > curCreated {
			break
		}
		if pName == "" && pPath == "" {
			break
		}
		parents = append(parents, ProcessInfo{
			PID:            ppid,
			Name:           pName,
			ExecutablePath: pPath,
		})
		ancestryVerified = true
		cur = ppid
		curCreated = pCreated
	}
	return name, exePath, parents, ancestryVerified
}

func lookupProcessInfo(pid uint32) (name string, exePath string, created int64) {
	if pid == 0 {
		return "", "", 0
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", "", 0
	}
	defer windows.CloseHandle(handle)

	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err == nil {
		created = creation.Nanoseconds()
	}

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return "", "", created
	}
	exePath = windows.UTF16ToString(buf[:size])
	return filepath.Base(exePath), exePath, created
}

func snapshotParentPIDs() map[uint32]uint32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil
	}
	parents := make(map[uint32]uint32, 128)
	for {
		parents[entry.ProcessID] = entry.ParentProcessID
		if err := windows.Process32Next(snap, &entry); err != nil {
			break
		}
	}
	return parents
}
