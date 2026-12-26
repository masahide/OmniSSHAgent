# Configuration

The default file is `%APPDATA%\OmniSSHAgent\config.toml`. Unknown fields are
rejected. Restart OmniSSHAgent to pick up direct file edits, changes to
interfaces, the backend type, external pipe settings or log level.

When the embedded agent is running, **Apply** and **OK** in **Settings** take
effect immediately for `always_confirm`, `confirm_timeout` and
`default_lifetime`. Loaded keys keep their expiration times and per-key
confirmation requirements. The default lifetime applies only to new keys.
An open confirmation keeps its deadline. A queued request uses the shorter
of the time remaining on its original deadline and the new timeout when its
prompt opens.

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

- `version` must be `1`.
- `backend.type` accepts `windows-openssh` or `embedded`.
- With `windows-openssh`, `backend.pipe` accepts a short name or a full
  `\\.\pipe\...` path, and `backend.connect_timeout` must be a positive Go
  duration. The default is `5s` for establishing a connection. Each connected
  request has a separate two-minute limit for reads, writes and interactive
  approval by the external agent. Closing **Manage keys** cancels its pending
  pipe request. Quitting OmniSSHAgent cancels all pending backend requests.
- With `embedded`, `backend.pipe` and `backend.connect_timeout` are ignored.
  They may remain in the file so switching back preserves the external backend
  settings. OmniSSHAgent exposes the fixed `\\.\pipe\openssh-ssh-agent` pipe.
- `backend.always_confirm` (optional, default `false`, `embedded` mode only)
  requires interactive confirmation on every signing request even when a key
  was added without the confirm constraint.
- `backend.confirm_timeout` (optional, default `1m0s`, `embedded` mode only)
  must be a positive Go duration up to `10m`; confirmation prompts auto-deny
  when the timeout expires. Note that a pending confirmation requested over the
  Pageant interface blocks the Pageant message thread (and calling Pageant
  client) until answered or timed out.
- `backend.default_lifetime` (optional, default empty / no default, `embedded`
  mode only) sets a fallback key TTL when a key is added without an explicit
  lifetime. Explicit per-key lifetimes always take precedence (this is a
  fallback, not a maximum cap).
- `backend.audit_log` (optional, default `false`, `embedded` mode only) writes
  metadata-only signing audit events as JSON Lines to
  `%LOCALAPPDATA%\OmniSSHAgent\logs\audit.jsonl` (size-rotated at 5 MiB with up
  to 3 backups). The file is created and enforced with a protected Windows DACL
  granting access only to `SYSTEM` and the current Windows user; if protection
  or rotation fails, audit writes fail closed and emit a rate-limited warning.
  Recorded fields are strictly bounded to timestamp, outcome, key algorithm and
  SHA-256 fingerprint, inferred action kind (`ssh-auth`/`sshsig`/`unknown`) and
  allowlisted category (`git`/`file`/`other`), transport, caller PID + source
  (`openssh_pipe_os` vs. `pageant_window_unverified`), executable path, and
  timestamp-verified contextual parent lineage. SSH usernames, arbitrary
  namespaces, key comments, raw payloads, signatures, private keys, passphrases,
  and process command lines are never written. Note that parent-process lineage
  is contextual evidence (Windows allows explicit parent PID spoofing by
  same-user processes), and a same-user process can modify or delete local log
  files.
- Note on downgrading: older OmniSSHAgent releases reject unknown `config.toml`
  fields, so embedded-only fields (`always_confirm`, `confirm_timeout`,
  `default_lifetime`, `audit_log`) are omitted from the default
  `windows-openssh` config.
- `interfaces.*.enabled` independently enables each compatibility interface.
- The Pageant and Cygwin/MSYS2 Boolean settings can also be changed from the
  notification-area menu or the Settings dialog.
- `tray.show_sign_notifications` is reserved for a future feature and has no
  effect in the current release.
- An empty Cygwin path resolves to
  `%USERPROFILE%\.ssh\omnisshagent-cygwin.sock`; an override must be absolute.
- `logging.level` accepts `debug`, `info`, `warn`, or `error`.

## Embedded backend

In an existing configuration, change `type` under `[backend]` and leave the
other sections intact. A complete example follows.

```toml
version = 1

[backend]
type = "embedded"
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

Save the change, quit and relaunch OmniSSHAgent. From Settings or the tray,
open **Manage keys** and verify the active agent before importing a key.
Unsaved backend edits, a saved change awaiting restart, or settings that
cannot be verified disable **Add** and **Remove**. **Refresh** reads the
active agent. External agents may require their own key manager for changes.

The embedded keyring is process-local and ephemeral:

- keys are never persisted or automatically reloaded;
- `ssh-add`, KeePassXC add/remove, Pageant, and Cygwin/MSYS2 requests use the
  same in-memory backend;
- lifetime constraints are supported (with optional `backend.default_lifetime`
  fallback);
- keys with unsupported constraint extensions are rejected;
- confirm-before-use constraints (`SSH_AGENT_CONSTRAIN_CONFIRM`, e.g. KeePassXC
  "Require user confirmation" or `ssh-add -c`) prompt via a native Win32
  Allow/Deny dialog with inferred action details, caller attribution, and an
  auto-deny timeout (protects against unintended background reuse, not a
  malicious same-user process on the same desktop); and
- lock and unlock use the SSH agent keyring behavior (locking invalidates any
  outstanding confirmation prompt).

Only one process can own the standard OpenSSH Named Pipe. OmniSSHAgent does not
stop or disable the Windows OpenSSH Authentication Agent. If another agent owns
the pipe, the OpenSSH interface reports a startup failure and the application
state becomes **Degraded** while unrelated enabled interfaces continue.

Diagnostic commands:

```powershell
OmniSSHAgent-console.exe version
OmniSSHAgent-console.exe config-path
OmniSSHAgent-console.exe check-config
OmniSSHAgent-console.exe check-config --config C:\path\to\config.toml
```
