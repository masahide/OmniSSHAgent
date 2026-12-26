# Configuration

The default file is `%APPDATA%\OmniSSHAgent\config.toml`. Unknown fields are
rejected. Restart OmniSSHAgent to pick up direct file edits, changes to
interfaces, the backend type, external pipe settings or log level.

When the embedded agent is running, **Apply** and **OK** immediately apply
edits you make in **Settings** to `always_confirm`, `confirm_timeout` and
`default_lifetime`. If you edit the timeout directly in the file and then
change the log level in **Settings**, the running timeout stays the same.
**Manage keys** keeps **Add** and **Remove** disabled while the saved and
running policies differ. Loaded keys keep their expiration times and per-key
confirmation requirements. The default lifetime applies only to new keys.
An open confirmation keeps its deadline. A queued request uses the shorter
of the time remaining on its original deadline and the new timeout when its
prompt opens.

## Editing while Settings is open

**Apply** merges your edits with the latest file. If another editor switches
the backend while you are editing options specific to the previous backend,
Settings keeps your input and stops before saving. Review those options
before closing the dialog. Cancel and reopen Settings to load the new backend.

If the file changes during a save, Settings retries the merge once before
replacement. If the file changes again, your unsaved edits stay in the
dialog. Review them and use **Apply** or **OK** to retry against the latest
file. If another editor already saved part of your signing policy, the
retry saves the remaining edits without applying the editor's policy
to the running agent.

If Windows has already replaced `config.toml` when a conflict is detected,
Settings gives the path to the displaced file in a
`.config-recovery-*` folder. The running signing policy and **Start with
Windows** registration are unchanged. The same file protection applies
when a failed registration change requires restoring the previous file.

If **Start with Windows** fails after Settings writes the file, Settings
tries to restore the previous version. A newer edit or a read-only file can
prevent that rollback. There may be no separate recovery copy.

A failed save or registration leaves the running signing policy unchanged.
If another editor already saved your choice for **Always confirm**, the
checkbox can still show that choice even when Settings could not write
the file, skipped the write or restored the editor's version.

When a signing policy edit fails, Settings reports any difference between
the saved and running policies in the error and in the dialog. If Settings
cannot verify `config.toml`, the controls may show outdated values. The
notice still tells you whether the running embedded agent requires
confirmation for every signature. If a later **Apply** or **OK** cannot
read or validate the file, Settings updates the notice and keeps your
unsaved edits. Check the file and use **Apply** to try again.

The notice remains while the policies differ, even if you reopen Settings
or submit an unchanged **Apply** or **OK**.
Changing only the log level or **Start with Windows** leaves the policy
pending.

Compare `config.toml` with the recovery copy if one is shown. After
multiple conflicts, the warning points to the most recently displaced
version, even if the last edit only changed the log level. Review earlier
copies too if they may contain changes you want to keep. The warning
clears when the saved and running policies agree. To load the reviewed
file, restart OmniSSHAgent. Restarting clears the embedded keyring.

A replacement can fail after Windows has moved the previous file aside.
Settings tries to put it back without overwriting a newer save. If a copy
remains, subsequent signing policy warnings point to that copy even though
the attempted replacement failed. When automatic restoration succeeds,
the previous recovery path still applies.

If you see a **Settings saved** warning, the changes have already been
committed. Settings and the tray use the same last confirmed registration
state if the new read fails. Reopen Settings to check the current values.

## Example configuration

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
- `backend.audit_log` (optional, default `false`, `embedded` mode only) enables
  the [signing audit log](#signing-audit-log) after restart.
- Note on downgrading: older OmniSSHAgent releases reject unknown `config.toml`
  fields, so embedded-only fields (`always_confirm`, `confirm_timeout`,
  `default_lifetime`, `audit_log`) are omitted from the default
  `windows-openssh` config.
- `interfaces.*.enabled` independently enables each compatibility interface.
- The Pageant and Cygwin/MSYS2 Boolean settings can also be changed from the
  notification-area menu or the Settings dialog.
- `tray.show_sign_notifications` is reserved for a future feature and has no
  effect in the current release.
- An empty Cygwin `socket_path` resolves to
  `%USERPROFILE%\.ssh\omnisshagent-cygwin.sock`. Use an absolute file path
  in a directory you control on a volume with persistent Windows ACLs.
  The descriptor and its `.owner` marker contain a connection nonce.
  OmniSSHAgent grants only the current user and `SYSTEM` access from creation,
  including while the files have temporary names. The Cygwin interface
  cannot start if it cannot verify these permissions.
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

### Signing audit log

Set `audit_log = true` under `[backend]` or use **Log signing metadata to
audit.jsonl** in **Settings**. Restart OmniSSHAgent after turning logging on
or off. Restarting clears the embedded keyring. Turning logging off leaves
existing logs in place.

The first recorded request creates `%LOCALAPPDATA%\OmniSSHAgent\logs\audit.jsonl`.
Each line is one JSON object. The active file rotates at 5 MiB and keeps up
to three backups (`.1` through `.3`). The Windows access list grants access
only to the current user and `SYSTEM`. If the file cannot be protected or
rotated, the agent skips the entry and logs a warning at most once a minute.
An audit failure does not change the signing decision.

If a viewer blocks renaming any generation, rotation pauses without shifting
the files. Close the viewer to let the next event retry. The oldest backup
is retained until the new log has been reopened for writing and its access
list verified. If verification or removal of the oldest backup fails, the
logger attempts to restore all previous generations.

If another file takes the active name or the new log acquires unexpected
contents during rotation, the running agent leaves that file untouched.
Subsequent events can resume the rotation only if the original empty file
is back in place, or if the name is free when creation had been blocked.
Skipped entries are not replayed. After an interrupted write, the next event
starts on a new line. An incomplete earlier line may still need to be
skipped by the reader.

On a normal exit, OmniSSHAgent makes one last attempt to complete a pending
rotation. If the viewer has closed, the agent verifies the new log before
retiring the oldest backup. If rotation is still blocked, the agent records
a shutdown error and leaves the staged backup intact. Follow the recovery
steps below before restarting.

When restoring logs, quit OmniSSHAgent first. Restore the files with their
original permissions if possible. For a contents-only restore, keep the files
in a directory accessible only to you and `SYSTEM`. Use regular files named
`audit.jsonl`, `audit.jsonl.1`, `audit.jsonl.2` and `audit.jsonl.3`. The agent
applies and checks the protected permissions on the active log when it opens
and on each backup before rotation. If a warning persists, close viewers,
check write permissions and replace any links with standalone files before
retrying. Before restarting, set aside any unrelated files and preserve
`audit.jsonl.rotating` separately if present. The next session treats an
existing regular `audit.jsonl` as a log.

Each entry includes the UTC time, outcome, SHA-256 key fingerprint and
whether confirmation was required. When available it also includes the key
algorithm, confirmation duration, interface, process name and PID, and up to
four parent process names and PIDs. The inferred action is `ssh-auth`,
`sshsig` or `unknown`. SSH authentication can be marked host-bound. SSHSIG
namespaces match `git` and `file` exactly. Every other nonempty namespace is
recorded as `other`.

Windows supplies the OpenSSH pipe client PID. A Pageant window PID is
unverified, and the Cygwin interface supplies no caller PID. A parent is
listed only when its creation time can be checked against its child's.
Treat this as context. It does not prove who requested a signature, and a
process running as the same user can modify or delete the log.

The confirmation dialog can show the caller's executable path. The audit
file excludes paths, command lines, SSH usernames, key comments, arbitrary
namespaces, request data, signatures, private keys and passphrases.

## Diagnostics

```powershell
OmniSSHAgent-console.exe version
OmniSSHAgent-console.exe config-path
OmniSSHAgent-console.exe check-config
OmniSSHAgent-console.exe check-config --config C:\path\to\config.toml
```
