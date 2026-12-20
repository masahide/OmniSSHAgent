//go:build windows

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func TestVersionInfo(t *testing.T) {
	for _, tag := range []string{"v0.0.0", "v1.2.3", "v1.2.3-rc.4", "v65535.0.1"} {
		t.Run(tag, func(t *testing.T) {
			info, err := versionInfo(tag)
			if err != nil {
				t.Fatal(err)
			}
			fields := *info.Table()[version.LangDefault]
			want := strings.TrimPrefix(tag, "v")
			if fields[version.ProductName] != "OmniSSHAgent" || fields[version.OriginalFilename] != "OmniSSHAgent.exe" ||
				fields[version.ProductVersion] != want || fields[version.FileVersion] != want ||
				info.Flags.Prerelease != strings.Contains(tag, "-") {
				t.Fatalf("unexpected metadata for %s: %v, flags %+v", tag, fields, info.Flags)
			}
		})
	}
}

func TestRejectInvalidVersions(t *testing.T) {
	for _, tag := range []string{"dev", "1.2.3", "v1.2", "v01.2.3", "v1.2.3-", "v1.2.3-rc..1", "v65536.1.2", "v1.99999.2", "v1.2.65536"} {
		if _, err := versionInfo(tag); err == nil {
			t.Errorf("accepted %q", tag)
		}
	}
}

func TestStampPreservesResources(t *testing.T) {
	info, err := versionInfo("v1.2.3-rc.4")
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "OmniSSHAgent.exe")
			cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-H=windowsgui", "-o", path, "./cmd/omnisshagent")
			cmd.Dir = "../.."
			cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH="+arch, "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("building %s: %v\n%s", arch, err, out)
			}
			before := readResources(t, path)
			if err := stamp(path, info); err != nil {
				t.Fatal(err)
			}
			after := readResources(t, path)
			var foundIcon bool
			before.Walk(func(kind, id winres.Identifier, lang uint16, data []byte) bool {
				if kind == winres.RT_GROUP_ICON {
					foundIcon = true
				}
				if !bytes.Equal(data, after.Get(kind, id, lang)) {
					t.Errorf("resource changed: %v/%v/%d", kind, id, lang)
				}
				return true
			})
			if !foundIcon {
				t.Fatal("no executable icon")
			}
			got, err := version.FromBytes(after.Get(winres.RT_VERSION, winres.ID(1), version.LangDefault))
			if err != nil {
				t.Fatal(err)
			}
			want := [4]uint16{1, 2, 3, 0}
			if got.FileVersion != want || got.ProductVersion != want || !got.Flags.Prerelease {
				t.Errorf("unexpected version resource: %+v", got)
			}
		})
	}
}

func readResources(t *testing.T, path string) *winres.ResourceSet {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rs, err := winres.LoadFromEXE(f)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}
