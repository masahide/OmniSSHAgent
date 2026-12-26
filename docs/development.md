# Development

OmniSSHAgent targets Windows. Both modules require Go 1.26.0 or newer.
Windows CI and release builds use Go 1.27.5 from [`.go-version`](../.go-version).

`internal/backend` defines the
SSH Agent contract and contains the external OpenSSH client and embedded
ephemeral keyring; `internal/interfaces` contains OpenSSH Named Pipe, Pageant,
and Cygwin adapters; `internal/app` owns state and lifecycle; and
`internal/tray` owns its Win32 message thread.

The tray implementation uses a hidden normal top-level owner window, legacy
notification callbacks, `SetForegroundWindow` before `TrackPopupMenu`, and
menu selection through `WM_COMMAND`. Settings and Manage keys are modal Win32
dialogs created on that same locked OS thread. Settings writes `config.toml`.
Manage keys snapshots the running backend, checks for pending changes and
submits one job at a time. File reads, private-key parsing and backend calls
run on a worker. A dialog-local timer handles prompts and results on the UI
thread. Closing the dialog cancels its context and drops late results.

The external client opens one connection per operation. Once connected,
a separate two-minute request limit allows interactive approval. Cancellation
closes the pipe to interrupt I/O. The worker clears mutable file and passphrase
buffers before Add. The UI clears its edit and conversion buffers. This is
best-effort cleanup since Go, Windows and parsers may keep internal copies.
OmniSSHAgent does not persist private-key paths, private keys or passphrases.
The embedded backend retains loaded keys only in process memory.

Interactive signing confirmation dialogs (`internal/tray/confirm_windows.go`)
run on a short-lived dedicated locked OS thread per prompt (serialized by the
embedded backend's confirmation semaphore). Running prompts off the tray thread
ensures SSH confirmation prompts still appear even when Settings or Manage keys
is open on the tray thread and avoids re-entrancy with the tray message loop;
the goroutine exits without calling `runtime.UnlockOSThread()` so Go terminates
that thread cleanly without returning a Win32 message queue to the runtime pool.

The tray and executable use the original OmniSSHAgent icon salvaged from the
archived Wails build's `build/windows/icon.ico`. The exact ICO is embedded by
`internal/tray`, while the checked-in Windows COFF resource is regenerated with:

```powershell
go generate ./cmd/omnisshagent
```

Pageant startup conflicts are represented by the Degraded tooltip/menu state
and the log. The MVP does not also show a one-time balloon notification.

Build metadata can be injected with:

```powershell
go build -ldflags="-X github.com/masahide/OmniSSHAgent/internal/cli.Version=v0.1.0 -X github.com/masahide/OmniSSHAgent/internal/cli.Commit=$env:GITHUB_SHA -X github.com/masahide/OmniSSHAgent/internal/cli.BuildTime=2026-07-20T00:00:00Z" ./cmd/omnisshagent
```

`install.ps1` installs the matching release asset
(`OmniSSHAgent-windows-amd64.exe` or `OmniSSHAgent-windows-arm64.exe`) after
verifying its adjacent `.sha256` file.
`uninstall.ps1` removes the installed executable and shortcut while retaining
configuration and logs by default. Both scripts signal the application's
named shutdown event and wait for clean resource release before replacing or
removing a running executable. They use a path-restricted forced stop only for
an older binary that does not expose the event. Run their Windows PowerShell
integration test with:

```powershell
./scripts/test-installer.ps1
```

## Updating Go dependencies

Run these commands from the repository root for the application and the
Windows version resource tool. Include test dependencies and review the
changes to both pairs of `go.mod` and `go.sum` files. The archived module
under `old/` is outside the build and release process. Install
[`govulncheck`](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) on your
`PATH` before running the checks.

```powershell
foreach ($dir in '.', 'scripts/releaseversion') {
    go -C $dir get -u -t ./...
    go -C $dir mod tidy
    go -C $dir mod verify
    go -C $dir list -m -u all
    govulncheck -C $dir ./...
}
```

If a newer version appears only in the module graph, use
`go mod why -m <module>` from the relevant directory to check whether the
application, release tool or their tests import any of its packages.

## Release checks

Use PowerShell 7.3 or newer and the pinned Go toolchain. Run from a clean
checkout at a version tag. The following commands run locally without
publishing. Use a new output directory outside the checkout for each run.

```powershell
$env:GOTOOLCHAIN = 'go' + (Get-Content -Raw .go-version).Trim()
./scripts/check-go.ps1
./scripts/test-release-checks.ps1
./scripts/test-installer.ps1
$tag = git describe --tags --exact-match HEAD
if ($LASTEXITCODE -ne 0) { throw 'Check out a release tag first' }
$out = Join-Path ([IO.Path]::GetTempPath()) ("OmniSSHAgent-" + [guid]::NewGuid())
./scripts/build-release.ps1 -Version $tag -Commit (git rev-parse HEAD) -OutputDirectory $out
```

Pushing a version tag such as `v1.1.1` runs `.github/workflows/release.yml`.
The job checks formatting, vet, tests and installer integration before building.
Both builds embed the tag, commit and UTC build time. The job verifies each
executable's Go version, module version, target, Git revision, clean worktree
stamp, Windows version resource and SHA-256 file before publishing the four
assets on GitHub Releases.
To check downloaded assets, run `./scripts/verify-release.ps1 -Version $tag
-Commit (git rev-parse HEAD) -Directory $out` at the corresponding tag.

### Windows version information

The release script runs [releaseversion](../scripts/releaseversion) on the
Windows build host after both cross-builds. This separate Go module adds
`VERSIONINFO` to the unsigned EXEs in the output directory and preserves
the icon. Ordinary `go build` commands do not run the tool or require its
dependencies. `check-go.ps1` checks both Go modules.

For a tag such as `v1.2.3-rc.1`, the product is `OmniSSHAgent`, the product
and file version strings are `1.2.3-rc.1`, and both numeric versions are
`1.2.3.0`. Each numeric component must fit in 16 bits. Prereleases also
set the Windows prerelease flag. The CLI retains the leading `v`.

### Code signing preparation

[Code signing policy](../CODE_SIGNING.md) describes the proposed approval
process. Signing is not enabled. The [artifact configuration](../.signpath/artifact-configuration.xml)
is a template for SignPath. Committing it does not connect GitHub or grant
anyone access to sign a release.

After approval, configure the [GitHub connector](https://docs.signpath.io/trusted-build-systems/github)
for this repository and use GitHub-hosted builds. Upload only the two
versioned EXEs at the root of a single workflow artifact. Set the required
`version` parameter from the release tag without its leading `v`.
The [metadata restrictions](https://docs.signpath.io/artifact-configuration/reference#file-metadata-restrictions)
apply to both files. Test the configuration with a non-production signing
policy before enabling release signing.

Keep manual approval mandatory. Verify the origin, the expected signer,
the signatures and the version of each returned EXE. Generate new checksums
from the signed bytes and repeat the release checks before publishing.
Never fall back to an unsigned release on a signing failure.

Never log protocol payloads, private keys, passphrases, or signing data.
Windows E2E steps are in [testing.md](testing.md).

## Legacy baseline

The archived implementation under `old/` was checked on 2026-07-20. Its
package tests passed except for the root package, and both `go test ./...` and
`go build ./...` stopped at `main.go:28:12` because the archived
`build/appicon.png` embed input is absent. This is the recorded migration
baseline. The old ICO was recovered from repository history for visual
continuity, but the new MVP has no Wails runtime or build dependency.
