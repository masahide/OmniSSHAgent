# Testing and troubleshooting

## Automated checks

```powershell
go test ./...
go vet ./...
gofmt -w cmd internal
go mod tidy
./scripts/test-installer.ps1
go build -trimpath -o OmniSSHAgent-console.exe ./cmd/omnisshagent
go build -trimpath -ldflags="-H=windowsgui" -o OmniSSHAgent.exe ./cmd/omnisshagent
$env:GOOS = 'windows'
$env:GOARCH = 'arm64'
go build -trimpath -ldflags="-H=windowsgui" -o OmniSSHAgent-windows-arm64.exe ./cmd/omnisshagent
```

The tray tests use hidden Win32 windows, temporary settings and an isolated
named pipe. They check the running key target before and after a restart,
cancel a connected request with no reply, reopen the dialog, and dispatch
Quit while another request is pending. The Cygwin tests replace or modify
each file in a disposable socket pair and check contents and attributes.

## Windows on Arm

The Windows workflow runs Go tests, vet, console and GUI builds and installer
integration on both `windows-latest` (x64) and `windows-11-arm` (Arm64).
Each job checks the Go host and target, then offers the installer only the
expected release asset and its checksum. The x64 job also cross-compiles
the Arm64 executable.

Run the production architecture selector without installing anything with
`./scripts/test-installer-architecture.ps1 -ExpectedArchitecture arm64`
on Windows on Arm. Use `amd64` on x64 Windows. The test checks the current
host and simulates native Arm64, x86 and x64 shells on Arm64, native x64
and x86 on x64, plus failed and unsupported detection. CI also runs this
test from 32-bit Windows PowerShell on each host.

Manual checks on an interactive Windows 11 Arm PC still include launching
the installer from an emulated x64 shell, inspecting the tray and signature
prompts, and using real Windows OpenSSH, PuTTY or WinSCP, and Git Bash clients
with disposable keys. Use the Windows E2E steps below and record the client
architecture and version.

## Windows E2E

1. Start `ssh-agent`, add a disposable test key, and run OmniSSHAgent.
2. Confirm `ssh-add -l` through PuTTY or WinSCP's Pageant-compatible mode.
3. In Git Bash/MSYS2, set `SSH_AUTH_SOCK` to
   `$USERPROFILE/.ssh/omnisshagent-cygwin.sock` through `cygpath`, then run
   `ssh-add -l` and an SSH connection.
4. Stop `ssh-agent`; confirm only the request fails. Restart it and retry
   without restarting OmniSSHAgent.
5. Start another Pageant implementation and confirm the tray says Degraded
   while the Cygwin interface remains available.
6. Introduce invalid TOML, restart, confirm Configuration error, repair it from
   the tray menu, and restart.
7. Attempt a second OmniSSHAgent process; it must exit with code 4.
8. Quit from the tray and confirm the process, TCP listener, `.sock`, and
   `.owner` file are gone.

Run an 8-hour soak with repeated list and signing requests before release.
This soak is a manual release-owner check and remains pending until its result
is recorded.

For the [release checks](development.md#release-checks), a temporary Go module
exercises syntax and formatting errors, a vet diagnostic, a failing test and
a successful run. Only the valid fixture may reach the build step. This
check runs in Windows CI without publishing credentials.

The live Cygwin path has a build-tagged test. Start OmniSSHAgent with an
isolated configuration, point the environment variable at its socket
description, and run:

```powershell
$env:OMNISSHAGENT_CYGWIN_SOCKET = 'C:\path\to\omnisshagent-cygwin.sock'
go test -tags=e2e -v ./internal/e2e
```

## Embedded backend E2E

Run these Windows commands from Windows PowerShell or PowerShell 7, not Command
Prompt or Git Bash. Confirm the shell first:

```powershell
(Get-Process -Id $PID).ProcessName
$PSVersionTable.PSVersion
```

Select `backend.type = "embedded"`, then open PowerShell as Administrator and
release the standard pipe explicitly:

```powershell
Stop-Service ssh-agent
```

OmniSSHAgent does not stop or disable that service itself. After restarting
OmniSSHAgent, verify:

```powershell
ssh-add -l
ssh-add C:\path\to\disposable-test-key
ssh-add -l
ssh example-test-host
```

Also verify all applicable behaviors:

1. KeePassXC database unlock adds its configured key and database lock removes
   it.
2. PuTTY or WinSCP can use the same key through Pageant.
3. Git for Windows/MSYS2/Cygwin can use the same key through the Cygwin socket.
4. Quitting and restarting OmniSSHAgent leaves the embedded key list empty.
5. Start another agent that owns `\\.\pipe\openssh-ssh-agent` first, then start
   OmniSSHAgent and confirm its OpenSSH component is **Degraded** without
   stopping Pageant or Cygwin/MSYS2.
6. Confirm-before-use and expiring keys:
   - Run `ssh-add -c -t 60 C:\path\to\disposable-test-key` and verify Manage
     keys displays `[confirm, expires in 1m]`.
   - Trigger signing (`"hello" | ssh-keygen -Y sign -f C:\path\to\disposable-test-key.pub -n git`)
     and verify **Deny** (and `Enter`/`Esc`) rejects signing, bare `a` does not
     accidentally approve, **Allow** (enabled after the brief arm delay) signs,
     and letting the countdown expire denies automatically.
   - Verify locking the agent (`ssh-add -x`) immediately dismisses an open
     confirmation prompt and invalidates the pending request.
   - In KeePassXC, enable **Require user confirmation when this key is used**
     and a lifetime on an SSH key entry, unlock the database, and verify
     authentication prompts as expected.
   - Note: While a confirmation prompt triggered over Pageant is open, the
     Pageant message thread and calling Pageant client block for up to
     `confirm_timeout` (capped at `10m`).

Record these as manual E2E results; automated Go tests do not prove KeePassXC,
GUI, real client authentication, or Windows sign-in behavior.

## Troubleshooting

Logs are in `%LOCALAPPDATA%\OmniSSHAgent\logs`. A configuration error prevents
both interfaces from starting. A Pageant class conflict affects only Pageant.
External backend connection errors usually mean the configured agent is stopped
or its pipe is unavailable. In embedded mode, an OpenSSH component startup
error usually means another agent already owns the standard pipe.

## Live test record: 2026-07-20

The Windows 11 x86-64 live test used Windows OpenSSH Agent, PuTTY `plink.exe`
0.84, and an Alpine 3.22 OpenSSH server in Docker.

- The default TOML was generated in an isolated profile.
- The build-tagged Cygwin test listed the live Agent key and produced a
  signature.
- `plink -agent` authenticated to the Docker SSH server through Pageant and
  executed a remote command.
- Git for Windows 2.55.0 (`OpenSSH_10.3p1`) used the generated Cygwin socket
  description for `ssh-add -l` and authenticated to the Docker SSH server.
  This live test caught a missing `SYSTEM | READONLY` attribute on the socket
  description; the implementation and regression test now require both
  attributes.
- A separate Pageant-compatible window owner forced OmniSSHAgent into
  `Degraded` while its Cygwin socket remained available. This test caught that
  window-class registration alone cannot detect a Pageant window owned by
  another process; startup now checks the existing `Pageant` window first.
- With Windows OpenSSH Agent stopped, OmniSSHAgent stayed alive and retained
  its Cygwin socket. Git Bash returned `agent refused operation`, and `plink`
  could no longer authenticate through Pageant.
- After the service restarted, the same OmniSSHAgent process recovered without
  a restart: Git Bash listed the key again and `plink` authenticated to Docker
  through Pageant.
- A second OmniSSHAgent process exited with code 4.
- Invalid TOML started the tray without compatibility interfaces; replacing it
  with valid TOML restored normal startup.
- Tray Quit removed the process, TCP listener, socket description, owner marker,
  and mutex; a subsequent process started successfully.
- The real `%USERPROFILE%\.ssh` directory is owned by the current user and
  inherits full-control entries only for the current user, SYSTEM, and
  Administrators. The generated socket description and owner marker therefore
  stay within the expected per-user profile boundary.

Named Pipe stop/restart recovery is also covered by the automated Windows
integration test.

The release metadata build was also verified with explicit `Version`, `Commit`,
and UTC `BuildTime` ldflags; the `version` command returned all injected values
plus `windows/amd64`.

The PowerShell installer integration test used the real GUI release build and
verified first install, Start menu shortcut creation, SHA-256 rejection,
graceful replacement of a running event-aware process, forced replacement of
an event-incompatible legacy process, and uninstall. A separate live GUI test
confirmed that `uninstall.ps1` stopped the real OmniSSHAgent with exit code 0
and removed its executable, shortcut, Cygwin socket description, and owner
marker.

Together, the live checks above and the final Windows test, vet, format,
module-tidiness, console-build, and GUI-build checks satisfy AC-01 through
AC-07. The manual soak and hosted CI result remain separate release gates.
