//go:build windows

package cygwin

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestShutdownPreservesReplacedOrChangedPair(t *testing.T) {
	for _, tc := range []struct {
		name, suffix, change string
	}{
		{"unrelated file", "", "replace"},
		{"copy with identical contents", "", "copy"},
		{"different nonce", "", "nonce"},
		{"changed marker", ".owner", "edit"},
		{"missing marker", ".owner", "missing"},
		{"marker copy", ".owner", "copy"},
		{"descriptor directory", "", "directory"},
		{"marker directory", ".owner", "directory"},
		{"hard linked socket", "", "link"},
		{"busy marker", ".owner", "busy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.sock")
			c := New(nil, path, time.Second, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- c.Start(ctx) }()
			select {
			case err := <-c.Ready():
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("listener startup timed out")
			}
			target := path + tc.suffix
			data, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.change {
			case "busy":
				f, err := os.Open(target)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
			case "link":
				if err := os.Link(target, target+".second"); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.Chmod(target, 0600); err != nil {
					t.Fatal(err)
				}
				if tc.change != "edit" && tc.change != "nonce" {
					if err := os.Rename(target, target+".saved"); err != nil {
						t.Fatal(err)
					}
				}
				switch tc.change {
				case "replace":
					data = []byte("unrelated contents")
				case "nonce":
					last := len(data) - 1
					if data[last] == '0' {
						data[last] = '1'
					} else {
						data[last] = '0'
					}
				case "edit":
					data = bytes.Replace(data, []byte(`"version":1`), []byte(`"version":2`), 1)
				case "directory":
					if err := os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if tc.change != "directory" && tc.change != "missing" {
					if err := os.WriteFile(target, data, 0600); err != nil {
						t.Fatal(err)
					}
					p, _ := windows.UTF16PtrFromString(target)
					if err := windows.SetFileAttributes(p, windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_READONLY); err != nil {
						t.Fatal(err)
					}
				}
			}
			snapshot := func(p string) (uint32, []byte) {
				t.Helper()
				name, _ := windows.UTF16PtrFromString(p)
				attrs, err := windows.GetFileAttributes(name)
				if err != nil {
					if tc.change == "missing" && p == target && os.IsNotExist(err) {
						return 0, nil
					}
					t.Fatal(err)
				}
				if attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
					return attrs, nil
				}
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				return attrs, b
			}
			sa, sd := snapshot(path)
			ma, md := snapshot(path + ".owner")
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("listener did not stop")
			}
			if a, b := snapshot(path); a != sa || !bytes.Equal(b, sd) {
				t.Error("socket contents or attributes changed")
			}
			if a, b := snapshot(path + ".owner"); a != ma || !bytes.Equal(b, md) {
				t.Error("marker contents or attributes changed")
			}
		})
	}
}

func TestPublicationRefusesLateConflict(t *testing.T) {
	for _, suffix := range []string{"", ".owner"} {
		path := filepath.Join(t.TempDir(), "test.sock")
		c := New(nil, path, time.Second, nil)
		if err := c.prepareExisting(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+suffix, []byte("late arrival"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.writeFiles(1234, make([]byte, 16)); err == nil {
			t.Fatal("expected conflict")
		}
		if b, err := os.ReadFile(path + suffix); err != nil || string(b) != "late arrival" {
			t.Fatal("conflicting file changed")
		}
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil || len(entries) != 1 {
			t.Fatal("left an incomplete file pair")
		}
	}
}
