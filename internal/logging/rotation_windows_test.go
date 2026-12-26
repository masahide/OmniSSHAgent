//go:build windows

package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/sys/windows"
)

// One synthetic entry fits in a generation, two do not.
const oneRecordLimit = 192

func generationPath(base string, n int) string {
	if n == 0 {
		return base
	}
	return base + "." + strconv.Itoa(n)
}

func checkGenerations(t *testing.T, base string, newest int) {
	t.Helper()
	checkGenerationIDs(t, base, newest, newest-1, newest-2, newest-3)
}

func checkGenerationIDs(t *testing.T, base string, ids ...int) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		path := generationPath(base, i)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var event backend.AuditEvent
		if len(raw) > oneRecordLimit || json.Unmarshal(raw, &event) != nil || int(event.CallerPID) != id {
			t.Fatalf("generation %d contains the wrong record or exceeds its limit", i)
		}
		checkAuditAccess(t, path, user.User.Sid)
	}
}

func TestAuditRotationRecoversFromOneTimeFailure(t *testing.T) {
	for _, step := range []string{"before creation", "verify new file", "verify reopened file", "dispose oldest"} {
		t.Run(step, func(t *testing.T) {
			var warnings bytes.Buffer
			dir := t.TempDir()
			newLogger := func() *AuditLogger {
				return NewAuditLoggerWithLimits(dir, true, oneRecordLimit, 3, slog.New(slog.NewTextHandler(&warnings, nil)))
			}
			log := newLogger()
			defer log.Close()
			for id := 1; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			checkGenerations(t, log.Path(), 4)
			normal := log.rotation
			failed := false
			failOnce := func() error {
				failed = true
				log.rotation = normal
				return errors.New("temporary failure")
			}
			verifyThenFail := func(h windows.Handle, user *windows.SID) error {
				if err := verifyAuditProtection(h, user); err != nil {
					return err
				}
				return failOnce()
			}
			switch step {
			case "before creation":
				log.rotation.create = func(string) (*os.File, error) { return nil, failOnce() }
			case "verify new file":
				log.rotation.create = func(path string) (*os.File, error) {
					return openCheckedAuditFile(path, createAudit, verifyThenFail, nil)
				}
			case "verify reopened file":
				log.rotation.reopen = func(path string, created os.FileInfo) (*os.File, error) {
					return openCheckedAuditFile(path, appendAudit, verifyThenFail, created)
				}
			case "dispose oldest":
				log.rotation.dispose = func(*os.File) error { return failOnce() }
			}
			log.LogAudit(numberedEvent(5))
			if !failed || strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), "private-marker") {
				t.Fatal("expected a single warning without event metadata")
			}
			checkGenerations(t, log.Path(), 4)
			if _, err := os.Lstat(log.Path() + ".rotating"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging file remained after rollback: %v", err)
			}
			log.LogAudit(numberedEvent(6))
			checkGenerationIDs(t, log.Path(), 6, 4, 3, 2)
			log.LogAudit(numberedEvent(7))
			checkGenerationIDs(t, log.Path(), 7, 6, 4, 3)
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := newLogger()
			defer reopened.Close()
			reopened.LogAudit(numberedEvent(8))
			checkGenerationIDs(t, reopened.Path(), 8, 7, 6, 4)
			if files, err := os.ReadDir(dir); err != nil || len(files) != 4 {
				t.Fatalf("unexpected files after rotation: %v, %v", files, err)
			}
		})
	}
}

func TestAuditRotationRejectsChangedActiveOnReopen(t *testing.T) {
	for _, change := range []string{"replaced", "written"} {
		t.Run(change, func(t *testing.T) {
			var warnings bytes.Buffer
			dir := t.TempDir()
			log := NewAuditLoggerWithLimits(dir, true, oneRecordLimit, 3, slog.New(slog.NewTextHandler(&warnings, nil)))
			defer log.Close()
			for id := 1; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			checkGenerations(t, log.Path(), 4)
			path := log.Path()
			data := []byte("unrelated contents")
			access := func() string {
				t.Helper()
				sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
				if err != nil {
					t.Fatal(err)
				}
				return sd.String()
			}
			var before string
			var rejected os.FileInfo
			log.rotation.reopen = func(path string, created os.FileInfo) (*os.File, error) {
				log.rotation.reopen = reopenAuditFile
				if change == "replaced" {
					if err := os.Rename(path, path+".saved"); err != nil {
						t.Fatal(err)
					}
					data = nil
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				before = access()
				// File.Stat captures the ID now. A path-based Stat can
				// defer looking it up until SameFile runs after the retry.
				f, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				rejected, err = f.Stat()
				if closeErr := f.Close(); err != nil || closeErr != nil {
					t.Fatalf("stat or close failed: %v, %v", err, closeErr)
				}
				return reopenAuditFile(path, created)
			}
			for id := 5; id <= 7; id++ {
				log.LogAudit(numberedEvent(id))
				info, err := os.Stat(path)
				if err != nil || rejected == nil || !os.SameFile(rejected, info) {
					t.Fatalf("event %d removed or replaced the unexpected file", id)
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) || access() != before {
					t.Fatalf("event %d changed the contents or permissions of the unexpected file", id)
				}
			}
			if strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), "private-marker") {
				t.Fatal("expected a single warning without event metadata")
			}
			// Only the original, empty file can resume the interrupted rotation.
			if change == "replaced" {
				if err := os.Rename(path, path+".unrelated"); err != nil {
					t.Fatal(err)
				}
				log.LogAudit(numberedEvent(8))
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("created a different file while waiting for the original")
				}
				if err := os.Rename(path+".saved", path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
			reader, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			log.LogAudit(numberedEvent(9))
			checkGenerationIDs(t, path, 9, 4, 3, 2)
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			log.LogAudit(numberedEvent(10))
			checkGenerationIDs(t, path, 10, 9, 4, 3)
			if _, err := os.Lstat(path + ".rotating"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("staging file remained after recovery")
			}
		})
	}
}

func TestAuditRotationOccupiedBeforeCreation(t *testing.T) {
	for _, resume := range []bool{true, false} {
		t.Run("resume="+strconv.FormatBool(resume), func(t *testing.T) {
			log := NewAuditLoggerWithLimits(t.TempDir(), true, oneRecordLimit, 3, nil)
			defer log.Close()
			for id := 1; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			path := log.Path()
			const marker = "unrelated contents"
			log.rotation.create = func(path string) (*os.File, error) {
				log.rotation.create = createAuditFile
				if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
					t.Fatal(err)
				}
				return createAuditFile(path)
			}
			for id := 5; id <= 7; id++ {
				log.LogAudit(numberedEvent(id))
				if got, err := os.ReadFile(path); err != nil || string(got) != marker {
					t.Fatalf("event %d changed a file that blocked creation", id)
				}
			}
			if resume {
				if err := os.Rename(path, path+".unrelated"); err != nil {
					t.Fatal(err)
				}
				log.LogAudit(numberedEvent(8))
				checkGenerationIDs(t, path, 8, 4, 3, 2)
				return
			}

			// Closing a paused logger must report the occupied name and
			// release the staged file intact.
			if err := log.Close(); !errors.Is(err, errIncompleteAuditRotation) {
				t.Fatalf("expected incomplete rotation, got %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != marker {
				t.Fatal("shutdown changed a file that blocked creation")
			}
			checkGenerationIDs(t, path+".rotating", 1)
			if err := os.Rename(path+".rotating", path+".saved"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAuditRotationBlockedReader(t *testing.T) {
	for i := range 4 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			var warnings bytes.Buffer
			log := NewAuditLoggerWithLimits(t.TempDir(), true, oneRecordLimit, 3, slog.New(slog.NewTextHandler(&warnings, nil)))
			defer log.Close()
			for id := 1; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			checkGenerations(t, log.Path(), 4)
			reader, err := os.Open(generationPath(log.Path(), i))
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			for range 3 {
				log.LogAudit(numberedEvent(5))
				checkGenerations(t, log.Path(), 4)
			}
			if strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), "private-marker") {
				t.Fatal("expected one generic warning")
			}
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			log.LogAudit(numberedEvent(5))
			checkGenerations(t, log.Path(), 5)
		})
	}
}

func TestAuditRotationProtectsRestoredFiles(t *testing.T) {
	log := NewAuditLoggerWithLimits(t.TempDir(), true, oneRecordLimit, 3, nil)
	defer log.Close()
	// A contents-only restore creates fresh files with inherited access lists.
	for i := range 3 {
		raw, err := json.Marshal(numberedEvent(3 - i))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(generationPath(log.Path(), i), append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	log.LogAudit(numberedEvent(4))
	checkGenerations(t, log.Path(), 4)
}

func TestAuditRotationRejectsLinkedBackup(t *testing.T) {
	dir := t.TempDir()
	var warnings bytes.Buffer
	log := NewAuditLoggerWithLimits(dir, true, oneRecordLimit, 3, slog.New(slog.NewTextHandler(&warnings, nil)))
	defer log.Close()
	log.LogAudit(numberedEvent(1))
	unrelated := filepath.Join(dir, "unrelated")
	const sentinel = "unrelated file contents"
	if err := os.WriteFile(unrelated, []byte(sentinel), 0600); err != nil {
		t.Fatal(err)
	}
	linked := generationPath(log.Path(), 1)
	if err := os.Link(unrelated, linked); err != nil {
		t.Fatal(err)
	}
	access := func() string {
		sd, err := windows.GetNamedSecurityInfo(unrelated, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	before := access()
	for range 2 {
		log.LogAudit(numberedEvent(2))
	}
	raw, err := os.ReadFile(linked)
	if err != nil || string(raw) != sentinel || access() != before {
		t.Fatal("linked backup was moved, modified, or had its permissions changed")
	}
	if strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), sentinel) {
		t.Fatal("expected one generic warning for linked backup")
	}
}

func TestAuditRotationPreservesUnexpectedFiles(t *testing.T) {
	for _, problem := range []string{"read-only backup", "occupied staging path"} {
		t.Run(problem, func(t *testing.T) {
			var warnings bytes.Buffer
			log := NewAuditLoggerWithLimits(t.TempDir(), true, oneRecordLimit, 3, slog.New(slog.NewTextHandler(&warnings, nil)))
			defer log.Close()
			for id := 1; id <= 4; id++ {
				log.LogAudit(numberedEvent(id))
			}
			path := generationPath(log.Path(), 2)
			const marker = "unrelated contents"
			if problem == "read-only backup" {
				if err := os.Chmod(path, 0400); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(path, 0600)
			} else {
				path = log.Path() + ".rotating"
				if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				log.LogAudit(numberedEvent(5))
				checkGenerations(t, log.Path(), 4)
			}
			if strings.Count(warnings.String(), "audit logging unavailable") != 1 || strings.Contains(warnings.String(), marker) {
				t.Fatal("expected one generic rotation warning")
			}
			if problem == "read-only backup" {
				if err := os.Chmod(path, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != marker {
					t.Fatal("existing file was replaced")
				}
				if err := os.Rename(path, path+".saved"); err != nil {
					t.Fatal(err)
				}
			}
			log.LogAudit(numberedEvent(5))
			checkGenerations(t, log.Path(), 5)
		})
	}
}

func TestAuditRotationWithoutBackups(t *testing.T) {
	dir := t.TempDir()
	log := NewAuditLoggerWithLimits(dir, true, oneRecordLimit, 0, nil)
	defer log.Close()
	log.LogAudit(numberedEvent(1))
	log.LogAudit(numberedEvent(2))
	raw, err := os.ReadFile(log.Path())
	var entry backend.AuditEvent
	if err != nil || json.Unmarshal(raw, &entry) != nil || entry.CallerPID != 2 {
		t.Fatalf("expected only the new record: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("unexpected backup or staging file")
	}
}
