//go:build windows

package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func snapshotForTest(t *testing.T, path string) Snapshot {
	t.Helper()
	s, err := LoadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInitialSavePreservesEditorChanges(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "before content check"
		if late {
			name = "after content check"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			if err := Save(path, Default()); err != nil {
				t.Fatal(err)
			}
			s := snapshotForTest(t, path)
			proposal := s.Config
			proposal.Logging.Level = "debug"
			editor := append([]byte("# editor changes\r\n"), s.data...)
			edit := func() {
				if err := os.WriteFile(path, editor, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var recovery string
			if !late {
				edit()
			}
			rollback, err := s.saveWithRollback(proposal, func(path, staged, backup string) error {
				if !late {
					t.Fatal("stale snapshot reached replacement")
				}
				edit()
				recovery = backup
				return replaceWithBackup(path, staged, backup)
			}, replaceWithBackup)
			if rollback != nil || err == nil || !strings.Contains(err.Error(), "configuration changed") {
				t.Fatalf("expected a conflict, got %v", err)
			}
			var installed *InstalledError
			if errors.As(err, &installed) != late {
				t.Fatalf("incorrect installation status: %v", err)
			}
			if late {
				if errors.Is(err, ErrConfigChanged) || recovery == "" || installed.RecoveryPath != recovery || !strings.Contains(err.Error(), recovery) {
					t.Fatalf("late conflict needs a recovery path, got %v", err)
				}
				if got, err := Load(path); err != nil || got != proposal {
					t.Fatalf("unexpected active file: %+v, %v", got, err)
				}
			} else {
				if !errors.Is(err, ErrConfigChanged) {
					t.Fatalf("expected a retryable conflict, got %v", err)
				}
				if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
					t.Fatalf("unexpected files: %v, %v", files, err)
				}
				recovery = path
			}
			if data, err := os.ReadFile(recovery); err != nil || !bytes.Equal(data, editor) {
				t.Fatalf("lost editor contents: %v", err)
			}
		})
	}
}

func TestRollbackPreservesLaterEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := Default()
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Logging.Level = "debug"
	rollback, err := snapshotForTest(t, path).SaveWithRollback(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Logging.Level = "warn"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err == nil {
		t.Fatal("rollback should report an intervening edit")
	}
	if got, err := Load(path); err != nil || got != cfg {
		t.Fatalf("lost the intervening edit: got=%+v err=%v", got, err)
	}
}

func TestRollbackRestoresExactFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	original := []byte("# keep this formatting\r\nversion = 1\r\n[logging]\r\nlevel = 'info'\r\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	rollback, err := snapshotForTest(t, path).SaveWithRollback(Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("restore changed original bytes: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "config.toml" {
		t.Fatalf("unexpected files left behind: %v (%v)", entries, err)
	}
}

func TestRollbackPreservesEditAtReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := Default()
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Logging.Level = "debug"
	var recovery string
	var concurrent []byte
	rollback, err := snapshotForTest(t, path).saveWithRollback(cfg, replaceWithBackup, func(path, staged, backup string) error {
		// Schedule the editor after the last content check and immediately
		// before the real Windows replacement. No sleeps or polling.
		cfg.Logging.Level = "warn"
		if err := Save(path, cfg); err != nil {
			t.Fatal(err)
		}
		var err error
		concurrent, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		recovery = backup
		return replaceWithBackup(path, staged, backup)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = rollback()
	if err == nil || recovery == "" || !strings.Contains(err.Error(), "configuration changed") || !strings.Contains(err.Error(), recovery) {
		t.Fatalf("expected conflict with recovery path, got %v", err)
	}
	got, err := os.ReadFile(recovery)
	if err != nil || !bytes.Equal(got, concurrent) {
		t.Fatalf("concurrent save lost: %v", err)
	}
	if active, err := Load(path); err != nil || active.Logging.Level != "info" {
		t.Fatalf("unexpected active file after recovery: %v", err)
	}
}

func TestRollbackPartialReplacement(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rollback   bool
		concurrent bool
	}{
		{"save restored", false, false},
		{"save displaced", false, true},
		{"rollback restored", true, false},
		{"rollback displaced", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			cfg := Default()
			if err := Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			expected := cfg
			cfg.Logging.Level = "debug"
			failure := windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2
			var recovery string
			partial := func(path, staged, backup string) error {
				recovery = backup
				if err := os.Rename(path, backup); err != nil {
					t.Fatal(err)
				}
				if tc.concurrent {
					expected.Logging.Level = "warn"
					if err := Save(path, expected); err != nil {
						t.Fatal(err)
					}
				}
				return failure
			}
			install, restore := partial, replaceWithBackup
			if tc.rollback {
				install, restore = replaceWithBackup, partial
				expected = cfg
			}
			displaced := expected
			rollback, err := snapshotForTest(t, path).saveWithRollback(cfg, install, restore)
			if tc.rollback {
				if err != nil {
					t.Fatal(err)
				}
				err = rollback()
			} else if rollback != nil {
				t.Fatal("failed save returned a rollback function")
			}
			var installed *InstalledError
			var retained *PartialReplacementError
			if !errors.Is(err, failure) || errors.Is(err, ErrConfigChanged) || errors.As(err, &installed) ||
				errors.As(err, &retained) != tc.concurrent {
				t.Fatalf("incorrect partial replacement result: %v", err)
			}
			if tc.concurrent {
				if recovery == "" || retained.RecoveryPath != recovery || !strings.Contains(err.Error(), recovery) {
					t.Fatalf("missing recovery path: %v", err)
				}
				if saved, err := Load(recovery); err != nil || saved != displaced {
					t.Fatalf("lost displaced file: %v", err)
				}
			} else if _, err := os.Stat(recovery); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("restoration did not consume the recovery file")
			}
			if active, err := Load(path); err != nil || active != expected {
				t.Fatalf("unexpected active file: level=%q err=%v", active.Logging.Level, err)
			}
		})
	}
}
