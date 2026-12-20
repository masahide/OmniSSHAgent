//go:build windows

// Command releaseversion adds VERSIONINFO to freshly built, unsigned release
// executables. It runs on the build host for both Windows architectures.
package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 3 {
		log.Fatal("usage: releaseversion <tag> <exe> [<exe> ...]")
	}
	info, err := versionInfo(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	for _, path := range os.Args[2:] {
		if err := stamp(path, info); err != nil {
			log.Fatalf("%s: %v", path, err)
		}
	}
}

func versionInfo(tag string) (version.Info, error) {
	var info version.Info
	match := releaseTag.FindStringSubmatch(tag)
	if match == nil {
		return info, fmt.Errorf("invalid release tag %q", tag)
	}
	// VS_FIXEDFILEINFO has four unsigned 16-bit fields. Preserve the full
	// prerelease suffix in the string tables and leave the revision at zero.
	for i, part := range match[1:4] {
		n, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return info, fmt.Errorf("version component out of range in %q: %w", tag, err)
		}
		info.ProductVersion[i] = uint16(n)
	}
	info.FileVersion = info.ProductVersion
	info.Flags.Prerelease = match[4] != ""
	text := strings.TrimPrefix(tag, "v")
	for key, value := range map[string]string{
		version.ProductName:      "OmniSSHAgent",
		version.ProductVersion:   text,
		version.FileVersion:      text,
		version.FileDescription:  "OmniSSHAgent for Windows",
		version.OriginalFilename: "OmniSSHAgent.exe",
		version.InternalName:     "OmniSSHAgent",
		version.CompanyName:      "OmniSSHAgent contributors",
		version.LegalCopyright:   "Copyright (c) OmniSSHAgent contributors",
	} {
		if err := info.Set(version.LangDefault, key, value); err != nil {
			return info, err
		}
	}
	return info, nil
}

func stamp(path string, info version.Info) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	src := bytes.NewReader(data)
	// Retain the existing icon resources. WriteToEXE refuses signed files.
	resources, err := winres.LoadFromEXE(src)
	if err != nil {
		return err
	}
	resources.SetVersionInfo(info)
	var dst bytes.Buffer
	if err := resources.WriteToEXE(&dst, src); err != nil {
		return err
	}
	return os.WriteFile(path, dst.Bytes(), 0o755)
}
