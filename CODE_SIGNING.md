# Code signing policy

**OmniSSHAgent releases are currently unsigned.** We are preparing an application
to the [SignPath Foundation](https://signpath.org/). No certificate has been
granted to this project. The SHA-256 files on the
[release page](https://github.com/masahide/OmniSSHAgent/releases) let you check
that your download matches the published file. A checksum alone does not
authenticate the publisher.

If approved, the following credit will apply only to releases explicitly
identified as signed through the program.

> Free code signing provided by [SignPath.io](https://signpath.io/),
> certificate by [SignPath Foundation](https://signpath.org/).

## Responsibilities

The following roles are proposed for the signing program. Signing approval
will be required for every release submitted to SignPath.

| Role | Maintainer | Responsibility |
| --- | --- | --- |
| Committer | [@masahide](https://github.com/masahide) | Maintains the source and release workflow. |
| Reviewer | [@masahide](https://github.com/masahide) | Reviews changes from contributors before merging, including build scripts and dependencies. |
| Signing approver | [@masahide](https://github.com/masahide) | Checks the release tag, commit, build and files, then manually approves each signing request. |

All team members must use multi-factor authentication on GitHub and SignPath.
Contributing a change does not grant permission to request or approve signatures.

## Scope and release checks

Only Windows x64 and ARM64 executables built from this project's source by
the [release workflow](.github/workflows/release.yml) on GitHub-hosted runners
are eligible. We do not sign local builds, third-party binaries or files
submitted by users.

Before approving a request, the approver must check that the build comes from
the reviewed release commit, all checks passed, and both executables identify
the product as `OmniSSHAgent` with the version from the release tag. Once
signing is enabled, the workflow must verify the signatures and generate
checksums from the final signed files before publication. A failed signing
request must stop publication.

## Privacy policy

OmniSSHAgent has no telemetry, crash reporting or background update checks.
It does not send information to remote systems unless the user or operator
requests it. It connects local SSH clients to the selected agent. The
Cygwin/MSYS2 listener uses IPv4 loopback only. An external agent, such as
Windows OpenSSH, controls its own key storage and retention.

The embedded agent keeps loaded keys in memory until removed, expired or the
process exits. OmniSSHAgent does not save private keys or passphrases or log
SSH agent payloads or signing data. Configuration and diagnostic logs remain
on the PC. [Uninstalling](README.md#uninstall) leaves those files in place by
default.

When you run the [installation or update command](README.md#install), it
contacts GitHub to download the script, executable and checksum. The
uninstall command also downloads its script from GitHub. These requests are
covered by the [GitHub General Privacy Statement](https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement).
