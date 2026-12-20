# Release notes

See the [Code signing policy](../CODE_SIGNING.md) for the current signing
status of Windows downloads.

## v1.1.1

- OmniSSHAgent checks both the Cygwin socket and its owner marker at exit.
  Replaced or changed files are left in place. [#84](https://github.com/masahide/OmniSSHAgent/issues/84)
- **Manage keys** shows the running agent and its external pipe when applicable.
  After changing the backend or its policy, save, quit and relaunch before
  adding or removing keys. [#85](https://github.com/masahide/OmniSSHAgent/issues/85)
- Key imports and agent requests run in the background. Closing the dialog
  cancels pending pipe requests. Reopen or refresh the list before retrying
  a change that may already have reached the agent.
  [#78](https://github.com/masahide/OmniSSHAgent/issues/78)
- Windows amd64 and arm64 builds use Go 1.27.5. Release checks verify the tag,
  revision, architecture, clean Git state and SHA-256 files for both downloads.
  [#88](https://github.com/masahide/OmniSSHAgent/issues/88)

## Windows MVP

This release is a breaking rebuild around the Windows OpenSSH agent. Wails,
WebView2, the Svelte frontend, local private-key storage, Credential Manager
integration, `wsl2-ssh-agent-proxy`, `omni-socat`, and the former public WSL
proxy packages are removed. Existing JSON settings are not migrated; review the
new TOML [configuration](configuration.md).

WSL users should migrate to
[Pipeferry](https://github.com/masahide/pipeferry/blob/main/docs/openssh-agent.md).

The Windows x86-64 application can now be installed or updated for the current
user with the PowerShell one-liner in the README. The installer verifies the
GitHub Release executable against its published SHA-256 checksum. It does not
enable Windows logon autostart by default; users can opt in from the checked
notification-area menu. It does not provide background automatic updates.
The matching uninstall one-liner removes the executable and Start menu
shortcut, including any autostart registration, while preserving configuration
and logs. Install, update, and uninstall stop a running installed instance
before changing its files, preferring the application's graceful shutdown
event.
