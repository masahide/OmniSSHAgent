# OmniSSHAgent

> [!IMPORTANT]
> **Upgrading from an earlier version of OmniSSHAgent?**
>
> OmniSSHAgent has been redesigned around a separation between SSH agent
> backends and Windows client interfaces. Its role, configuration, and WSL
> integration have changed. Before upgrading, read
> [Why OmniSSHAgent Is Being Redesigned](docs/why-omnisshagent-is-being-redesigned.md)
> and follow the [legacy migration guide](docs/migration-from-legacy.md).

OmniSSHAgent reduces the fragmented SSH agent environment on Windows.

Windows applications use several incompatible SSH agent interfaces. Native
OpenSSH clients use a Windows Named Pipe, PuTTY-family applications use the
Pageant protocol, and Git for Windows, MSYS2, and Cygwin use a Cygwin-compatible
socket format.

OmniSSHAgent connects these Windows client interfaces to a selected SSH agent
backend. Windows OpenSSH remains the default backend. An optional embedded
backend can instead keep keys only in OmniSSHAgent process memory. OmniSSHAgent
runs as a Windows 11 notification-area application and never persists private
keys or decryption passphrases.

## Architecture

![Default OmniSSHAgent connection architecture](docs/images/omnisshagent-connection-diagram.svg)

With the default `windows-openssh` backend, the Windows OpenSSH Authentication
Agent remains responsible for private key storage and signing operations.

OmniSSHAgent opens `\\.\pipe\openssh-ssh-agent` for each request and exposes two
optional compatibility interfaces:

- Pageant for PuTTY, WinSCP, TortoiseGit, and other Pageant-compatible clients
- Cygwin/MSYS2 for Git for Windows, MSYS2, and Cygwin clients

With `backend.type = "embedded"`, OmniSSHAgent owns the standard OpenSSH Named
Pipe and connects OpenSSH, Pageant, and Cygwin/MSYS2 clients to one ephemeral
in-memory keyring. Keys are lost when OmniSSHAgent exits and are not reloaded
automatically.

OmniSSHAgent does not manage WSL2 transport. WSL integration is provided
separately by [Pipeferry](https://github.com/masahide/pipeferry/blob/main/docs/openssh-agent.md),
which connects a Unix Domain Socket in WSL2 to the same Windows OpenSSH Named
Pipe. The pipe may be owned by an external backend or by OmniSSHAgent in
embedded mode.

## Design goals

OmniSSHAgent is intentionally focused on compatibility rather than key
management.

- Use the Windows OpenSSH Authentication Agent as the default backend
- Avoid replacing or disabling the Windows standard SSH agent by default
- Make existing Pageant and Cygwin/MSYS2 clients use the same backend keys
- Keep Pageant and Cygwin/MSYS2 failures isolated from each other
- Recover automatically after the backend agent is restarted
- Never persist private keys or decryption passphrases
- Never log SSH agent payloads or signing data
- Keep WSL2 transport independent through Pipeferry
- Remain a small Windows-native notification-area application

For the background and rationale behind this redesign, see
[Why OmniSSHAgent Is Being Redesigned](docs/why-omnisshagent-is-being-redesigned.md).

## Requirements

- Windows 11
- x86-64 or ARM64
- Windows OpenSSH Authentication Agent when using the default backend

Windows 10, macOS, Linux, and WSL1 are not supported by the current MVP.

## Default backend: prepare the Windows OpenSSH agent

Start the Windows OpenSSH Authentication Agent and add your keys before using
OmniSSHAgent.

Open PowerShell as Administrator and configure the service:

```powershell
Set-Service ssh-agent -StartupType Automatic
Start-Service ssh-agent
```

Check the service and add a key:

```powershell
Get-Service ssh-agent
ssh-add
ssh-add -l
```

OmniSSHAgent connects to `\\.\pipe\openssh-ssh-agent` for each individual
request. If the OpenSSH agent is stopped and later restarted, OmniSSHAgent can
recover without being restarted.

## Optional embedded backend

Use the embedded backend when keys should exist only for the lifetime of the
OmniSSHAgent process. Select **Embedded ephemeral agent** in Settings or edit
the existing `[backend]` section of `config.toml`. This excerpt changes one
field. Keep the other sections of the [complete file](docs/configuration.md#embedded-backend).

```toml
[backend]
type = "embedded"
```

Embedded mode exposes `\\.\pipe\openssh-ssh-agent`. If the Windows OpenSSH
Authentication Agent or another agent already owns that pipe, the OpenSSH
interface fails and OmniSSHAgent reports **Degraded**; Pageant and Cygwin/MSYS2
can continue running. OmniSSHAgent never stops or disables the Windows service
automatically.

To release the standard pipe, open PowerShell as Administrator and explicitly
stop the Windows service before starting OmniSSHAgent in embedded mode:

```powershell
Stop-Service ssh-agent
```

Keys can then be added through `ssh-add`,
[KeePassXC's SSH Agent integration](https://keepassxc.org/docs/KeePassXC_UserGuide),
or **Manage keys**. Lifetime constraints (with an optional fallback
`backend.default_lifetime`) and confirm-before-use prompts
(`SSH_AGENT_CONSTRAIN_CONFIRM`, plus optional `backend.always_confirm`) are
supported with a native Win32 Allow/Deny confirmation dialog showing inferred
action details, caller attribution (OS-reported PID for OpenSSH Named Pipe;
unverified window-associated PID for Pageant; transport only for Cygwin/MSYS2),
and an auto-deny timeout. Unsupported key constraint extensions are rejected.

> Note: The native Win32 confirmation dialog protects against unintended or
> unattended background key use (such as background tools or coding agents),
> but it does not establish physical user presence against a hostile process
> running at the same Windows integrity level on the same desktop.

## Install

The [Windows downloads](https://github.com/masahide/OmniSSHAgent/releases/latest)
are currently **unsigned**. We are preparing an application to the
[SignPath Foundation](https://signpath.org/). See our
[Code signing policy](CODE_SIGNING.md) for release checks and privacy information.

Open Windows PowerShell or PowerShell 7. Do not use Command Prompt or Git Bash
for the installer command.

Confirm the current shell:

```powershell
(Get-Process -Id $PID).ProcessName
```

The command must return `powershell` or `pwsh`.

Administrator privileges are not required. The installer:

- Downloads the latest Windows x86-64 or ARM64 release for this machine
- Verifies its SHA-256 checksum
- Installs it under `%LOCALAPPDATA%\Programs\OmniSSHAgent`
- Creates a Start menu shortcut
- Starts the notification-area application

On Windows 11 on Arm, the installer selects the ARM64 release even when
PowerShell runs under x86 or x64 emulation. If Windows cannot report the
native architecture, the installer stops before downloading anything.

Updates stop the installed agent, replace the executable and start the new
version. In embedded mode, you will need to add your keys again after the
restart.

Run this command to install or update OmniSSHAgent:

```powershell
irm https://raw.githubusercontent.com/masahide/OmniSSHAgent/main/install.ps1 | iex
```

## First run and notification-area menu

The first run creates:

```text
%APPDATA%\OmniSSHAgent\config.toml
```

The notification-area menu provides:

- Current application state
- Manage keys
- Settings
- Pageant interface enable or disable setting
- Cygwin/MSYS2 interface enable or disable setting
- Start with Windows setting
- Open configuration
- Open configuration directory
- Open log directory
- Quit

Open **Manage keys** from the tray or **Settings**. Check the active external
pipe or embedded agent shown above the list. **Refresh** always lists the
running agent's keys. **Add** and **Remove** stay disabled while backend edits
are pending. Apply or undo the edits first. Changing the backend type, external
pipe or connection timeout also requires a restart.

When the embedded agent is running, use **Apply** or **OK** in **Settings**
to change signature confirmation, the confirmation timeout or the default key
lifetime without losing loaded keys. Existing keys keep their expiration
times and any per-key confirmation requirements.

**Add** asks for a passphrase for encrypted key files. OmniSSHAgent does not
save the passphrase or file path. The embedded agent holds keys in process
memory. An external agent controls retention and may refuse **Add** or
**Remove**. Use that agent's own key manager in that case.

You can close the dialog while a request is pending. A change already sent
to an external agent may still take effect. Reopen the dialog and check the
list before retrying.

The **Start with Windows** setting registers OmniSSHAgent for the current user
and does not require administrator privileges. Changing only this setting
leaves `config.toml` untouched. If registration fails after a configuration
change, OmniSSHAgent attempts to restore the previous file. If a save or
restore conflicts with an editor, check the message for the location of the
other version. It may remain at `config.toml` or in a `.config-recovery-*`
folder beside it.

Changes made directly to `config.toml` take effect after OmniSSHAgent is
restarted. Pageant and Cygwin/MSYS2 enable settings can also be changed from the
notification-area menu or the Settings dialog.

## Client setup

### Pageant-compatible applications

Start OmniSSHAgent before launching applications that expect Pageant.

Supported examples include:

- PuTTY
- WinSCP
- TortoiseGit

These applications can use keys loaded in the selected backend through
OmniSSHAgent's Pageant compatibility interface.

Only one application can own the Pageant window class. Stop another Pageant
implementation if it conflicts with OmniSSHAgent.

### Git for Windows, MSYS2, and Cygwin

OmniSSHAgent creates a Cygwin-compatible socket descriptor. The default Windows
path is:

```text
%USERPROFILE%\.ssh\omnisshagent-cygwin.sock
```

In Git Bash or MSYS2, set `SSH_AUTH_SOCK` to its Unix-style path:

```bash
export SSH_AUTH_SOCK="$(cygpath -u "$USERPROFILE/.ssh/omnisshagent-cygwin.sock")"
ssh-add -l
```

Add the `export` command to the appropriate shell startup file when you want it
to apply to new shells automatically.

## WSL2 through Pipeferry

OmniSSHAgent no longer includes WSL proxy commands, WSL Unix Domain Socket
management, or PowerShell Named Pipe proxy scripts.

Use Pipeferry for WSL2:

```bash
curl -fsSL https://raw.githubusercontent.com/masahide/pipeferry/main/install-ssh-agent.sh | sh
```

Pipeferry installs a systemd user service in WSL2 and provides shell environment
files for `SSH_AUTH_SOCK`.

See the complete setup and diagnostics guide:

- [Use the Windows OpenSSH Agent from WSL with Pipeferry](https://github.com/masahide/pipeferry/blob/main/docs/openssh-agent.md)

## Configuration

The default configuration file is:

```text
%APPDATA%\OmniSSHAgent\config.toml
```

Default configuration:

```toml
version = 1

[backend]
type = "windows-openssh"
pipe = "openssh-ssh-agent"
connect_timeout = "5s"

[interfaces.pageant]
enabled = true

[interfaces.cygwin]
enabled = true
socket_path = ""

[tray]
show_sign_notifications = false

[logging]
level = "info"
```

Unknown fields and unsupported configuration versions are rejected instead of
being silently ignored.

For embedded mode, only `type` needs to change. Existing `pipe` and
`connect_timeout` values may remain in the file; they are ignored while the
embedded backend is selected.

See [configuration](docs/configuration.md) for all available settings.

## Diagnostics

The console executable provides diagnostic commands:

```powershell
OmniSSHAgent-console.exe version
OmniSSHAgent-console.exe config-path
OmniSSHAgent-console.exe check-config
OmniSSHAgent-console.exe check-config --config C:\path\to\config.toml
```

Logs are written under:

```text
%LOCALAPPDATA%\OmniSSHAgent\logs
```

The embedded agent can record signing decisions in `audit.jsonl` in the same
directory. This is off by default. To turn it on, select **Log signing
metadata to audit.jsonl** in **Settings** and restart OmniSSHAgent. The log
includes key fingerprints and process names when available. It rotates at
5 MiB and keeps up to three backups. See [audit logging](docs/configuration.md#signing-audit-log)
for the fields recorded and what caller information means.

See [testing and troubleshooting](docs/testing.md) for service checks, socket
checks, Pageant conflicts, and log interpretation.

## Application states

OmniSSHAgent reports one of the following states in the notification area.

### Running

The configuration is valid and all enabled compatibility interfaces started
successfully.

### Degraded

The configuration is valid, but one compatibility interface could not start
or stopped unexpectedly. The log names the interface that stopped.
For example, another Pageant implementation may already own the Pageant window
class, or another agent may own the standard OpenSSH Named Pipe in embedded
mode, while unrelated interfaces remain usable.

The tray also reports **Degraded** if the Pageant window disappears. If the
embedded OpenSSH pipe stops accepting connections, the tray updates before
pending confirmations finish. A rejected signing request alone does not
change the listener state.

### Configuration error

The configuration file is invalid. Compatibility interfaces are not started,
but the notification-area menu remains available so the configuration and logs
can be opened.

## Security model

OmniSSHAgent does not provide a persistent key store.

- With an external backend, keys and signing remain in that backend
- With the embedded backend, loaded keys exist only in OmniSSHAgent process
  memory and are discarded on exit
- Private-key paths and decryption passphrases are not persisted
- SSH agent request and signing payloads are not written to logs
- The optional audit log excludes signatures, SSH usernames, raw namespaces,
  key comments, executable paths and command lines
- The embedded OpenSSH Named Pipe, optional `audit.jsonl`, Cygwin socket
  descriptor and its `.owner` marker grant access only to `SYSTEM` and the
  current Windows user
- The Cygwin-compatible TCP listener binds only to `127.0.0.1`
- Cygwin connections require the socket descriptor nonce handshake
- On exit, OmniSSHAgent leaves the descriptor and its `.owner` file in place
  if either has changed or ownership cannot be verified
- Pageant shared-memory sizes and SSH agent message lengths are validated
- Interfaces are isolated so one listener failure does not stop unrelated ones

## Build from source

The module requires Go 1.26.0 or newer. Windows CI and release builds use
Go 1.27.5, pinned in [`.go-version`](.go-version).

```powershell
go build -trimpath -o OmniSSHAgent-console.exe ./cmd/omnisshagent
go build -trimpath -ldflags="-H=windowsgui" -o OmniSSHAgent.exe ./cmd/omnisshagent
.\OmniSSHAgent.exe
```

See [development](docs/development.md) for repository structure, tests, and
Windows-specific implementation notes.

## Uninstall

Open Windows PowerShell or PowerShell 7 and confirm the current shell:

```powershell
(Get-Process -Id $PID).ProcessName
```

Then run:

```powershell
irm https://raw.githubusercontent.com/masahide/OmniSSHAgent/main/uninstall.ps1 | iex
```

The uninstaller:

- Stops an installed OmniSSHAgent process
- Removes its Start with Windows registration
- Removes the installed application

Configuration and logs are retained. Remove these directories manually when
they are no longer needed:

```text
%APPDATA%\OmniSSHAgent
%LOCALAPPDATA%\OmniSSHAgent
```

## Migration from earlier versions

Earlier OmniSSHAgent versions could load private key files directly, store
passphrases in Windows Credential Manager, replace the Windows OpenSSH Named
Pipe, and provide WSL proxy functionality.

The redesigned version separates selectable backends from Windows client
interfaces and delegates WSL2 integration to Pipeferry. The optional embedded
backend is ephemeral and does not restore legacy settings, passphrase storage,
or automatic key reload.

Before upgrading, read:

- [Why OmniSSHAgent Is Being Redesigned](docs/why-omnisshagent-is-being-redesigned.md)
- [Legacy migration guide](docs/migration-from-legacy.md)

## Known limitations

The current application does not provide:

- Persistent private-key or passphrase storage
- Automatic key reload after restarting the embedded backend
- Full configuration hot reload (interface, backend type, and log changes require a restart)
- Automatic updates inside the application
- Authenticode signing
- Log retention or size-based cleanup for application logs (only the optional
  `audit.jsonl` rotates at 5 MiB / 3 backups)
- Windows 10 support

## Related documentation

- [Configuration](docs/configuration.md)
- [Testing and troubleshooting](docs/testing.md)
- [Development](docs/development.md)
- [Why OmniSSHAgent Is Being Redesigned](docs/why-omnisshagent-is-being-redesigned.md)
- [Legacy migration guide](docs/migration-from-legacy.md)
- [Pipeferry OpenSSH Agent integration](https://github.com/masahide/pipeferry/blob/main/docs/openssh-agent.md)
