//go:build windows

package logging

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Open a real viewer between exclusive creation and the append open. Read-only
// sharing prevents both writing and rolling back until the viewer closes.
func blockAuditReopen(t *testing.T, log *AuditLogger) *os.File {
	t.Helper()
	var viewer *os.File
	log.rotation.reopen = func(path string, created os.FileInfo) (*os.File, error) {
		log.rotation.reopen = reopenAuditFile
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		viewer = os.NewFile(uintptr(h), path)
		t.Cleanup(func() { _ = viewer.Close() })
		return reopenAuditFile(path, created)
	}
	log.LogAudit(numberedEvent(5))
	if viewer == nil || log.pending == nil || log.file != nil {
		t.Fatal("expected a pending rotation after the viewer blocked the append")
	}
	return viewer
}

func TestAuditShutdownAfterViewerCloses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first int
	}{
		{"all generations", 1},
		{"no oldest generation", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			newLogger := func() *AuditLogger {
				return NewAuditLoggerWithLimits(dir, true, oneRecordLimit, 3, nil)
			}
			log := newLogger()
			defer log.Close()
			for id := tc.first; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			reader := blockAuditReopen(t, log)
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			path := log.Path()
			if tc.first == 1 {
				if _, err := os.Lstat(path + ".rotating"); err != nil {
					t.Fatal("oldest generation missing before shutdown")
				}
			}
			verified := false
			log.rotation.reopen = func(path string, created os.FileInfo) (*os.File, error) {
				f, err := reopenAuditFile(path, created)
				verified = err == nil
				return f, err
			}
			log.rotation.dispose = func(f *os.File) error {
				if !verified || tc.first != 1 {
					t.Fatal("retiring an unverified or missing generation")
				}
				return removeAuditFile(f)
			}
			if err := log.Close(); err != nil || !verified {
				t.Fatalf("shutdown did not verify the active log: %v", err)
			}
			log.LogAudit(numberedEvent(5))
			if _, err := os.Lstat(path + ".rotating"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("staging name still occupied after clean shutdown")
			}
			if data, err := os.ReadFile(path); err != nil || len(data) != 0 {
				t.Fatal("shutdown replayed a skipped event or lost the active file")
			}
			reopened := newLogger()
			defer reopened.Close()
			reopened.LogAudit(numberedEvent(6))
			checkGenerationIDs(t, path, 6, 4, 3, 2)
			reopened.LogAudit(numberedEvent(7))
			checkGenerationIDs(t, path, 7, 6, 4, 3)
			reopened.LogAudit(numberedEvent(8))
			checkGenerationIDs(t, path, 8, 7, 6, 4)
		})
	}
}

func TestAuditShutdownPreservesUnresolvedRotation(t *testing.T) {
	for _, blocker := range []string{"viewer", "replaced", "written", "dispose"} {
		t.Run(blocker, func(t *testing.T) {
			var warnings bytes.Buffer
			log := NewAuditLoggerWithLimits(t.TempDir(), true, oneRecordLimit, 3, slog.New(slog.NewTextHandler(&warnings, nil)))
			defer log.Close()
			for id := 1; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			path := log.Path()
			reader := blockAuditReopen(t, log)
			if blocker != "viewer" {
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			}
			var want []byte
			switch blocker {
			case "replaced":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "written":
				want = []byte("unrelated contents")
				if err := os.WriteFile(path, want, 0600); err != nil {
					t.Fatal(err)
				}
			case "dispose":
				log.rotation.dispose = func(*os.File) error { return errors.New("private-marker") }
			}
			access := func() string {
				t.Helper()
				sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
				if err != nil {
					t.Fatal(err)
				}
				return sd.String()
			}
			before := access()
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			original, err := f.Stat()
			if closeErr := f.Close(); err != nil || closeErr != nil {
				t.Fatalf("stat or close failed: %v, %v", err, closeErr)
			}
			warnings.Reset()
			err = log.Close()
			if !errors.Is(err, errIncompleteAuditRotation) || !strings.Contains(err.Error(), "audit.jsonl.rotating") {
				t.Fatalf("missing recovery guidance: %v", err)
			}
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			if strings.Count(warnings.String(), "audit.jsonl.rotating") != 1 || strings.Contains(warnings.String(), "private-marker") {
				t.Fatal("expected one actionable shutdown message without event or error details")
			}
			if blocker == "viewer" {
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if current, err := os.Stat(path); err != nil || !os.SameFile(original, current) {
				t.Fatal("shutdown replaced the destination")
			}
			if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) || access() != before {
				t.Fatal("shutdown changed the destination or permissions")
			}
			for i := 1; i <= 3; i++ {
				checkGenerationIDs(t, generationPath(path, i), 5-i)
			}
			checkGenerationIDs(t, path+".rotating", 1)
			if err := os.Rename(path+".rotating", path+".saved"); err != nil {
				t.Fatal("staged file is still locked")
			}
		})
	}
}
