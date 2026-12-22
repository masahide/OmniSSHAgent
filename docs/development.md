# Development

OmniSSHAgent targets Windows. The module minimum is Go 1.25.6. Windows CI and
release builds use Go 1.27.5 from [`.go-version`](../.go-version).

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

### Test signing with SignPath

The [test workflow](../.github/workflows/signpath-test.yml) is separate
from the tag-triggered release workflow. See the
[code signing policy](../CODE_SIGNING.md) for roles and scope.

1. Link the [GitHub connector](https://docs.signpath.io/trusted-build-systems/github)
   to `masahide/OmniSSHAgent` in the SignPath project `OmniSSHAgent`.
   Use the [artifact configuration](../.signpath/artifact-configuration.xml)
   with the slug `windows`. Limit the `GitHub Actions test` CI user to
   submitting requests under the `test-signing` policy with the self-signed
   test certificate. Require manual approval and verify the repository
   and build definition `.github/workflows/signpath-test.yml`.
2. Restrict both the SignPath origin policy and the GitHub environment
   `signpath-test` to `codex/signpath-test-signing`. When the workflow
   is reviewed and merged, switch both restrictions to `main`.
   Store the CI user's token as the environment secret
   `SIGNPATH_API_TOKEN`. Set the environment variables
   `SIGNPATH_ORGANIZATION_ID` and `SIGNPATH_TEST_CERT_SHA256`. The latter
   must be the 64 hex digits of the SHA-256 hash of the DER certificate
   obtained independently from SignPath.
   To rotate the token, regenerate it for `GitHub Actions test` and update
   the same environment secret. Keep production credentials separate.
3. For initial setup only, the owner can push a commit whose subject starts
   with `Run SignPath test` to `codex/signpath-test-signing`. Once the
   workflow is on the default branch, run it manually from Actions.
   The local test tag exists only in the runner. The unsigned ZIP contains
   the two checked EXEs at its root. Its version parameter omits the `v`.
4. In SignPath, verify the repository, workflow, source ref, commit,
   test policy, version and two file names before approving. The job waits
   up to 55 minutes. A successful run checks both Authenticode signatures
   with `osslsigncode`, pins the test signer, and compares each signed file
   to the original build. The signed test files stay off GitHub Releases.

If the v3 connector reports `Failed to retrieve GitHub App token`, check
SignPath's request history before retrying. The workflow's read-only
`GITHUB_TOKEN` and the SignPath GitHub App installation token are separate.
The [GitHub App](https://github.com/apps/signpath) requests write access to
repository administration. Review that grant with the repository owner.
Keep origin verification and manual approval enabled. The
[one-time v2 test](https://github.com/masahide/OmniSSHAgent/actions/runs/50985517015)
verified both executables with the older connector. The [v3 run](https://github.com/masahide/OmniSSHAgent/actions/runs/50982331382)
stopped before submission. The workflow has no automatic fallback.

### Production signing (pending)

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
