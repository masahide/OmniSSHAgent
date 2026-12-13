// audit.go defines the strictly bounded, metadata-only AuditEvent schema,
// fixed SSHSIG category allowlist, and Auditor interface for journaling SSH
// agent signing requests without persisting signing data or secrets.

package backend

import (
	"strings"
	"time"
)

// AuditOutcome classifies the result of an SSH agent signing request.
type AuditOutcome string

const (
	AuditAllowed     AuditOutcome = "allowed"
	AuditAutoAllowed AuditOutcome = "auto_allowed"
	AuditDenied      AuditOutcome = "denied"
	AuditTimeout     AuditOutcome = "timeout"
	AuditCanceled    AuditOutcome = "canceled"
	AuditLocked      AuditOutcome = "locked"
	AuditExpired     AuditOutcome = "expired"
	AuditKeyNotFound AuditOutcome = "key_not_found"
	AuditError       AuditOutcome = "error"
)

// AuditEvent records strictly bounded metadata about an SSH signing request.
// To uphold the repository rule against logging signing data or sensitive
// wire strings, it intentionally omits SSH usernames, arbitrary SSHSIG
// namespaces, arbitrary key comments, raw payloads, signatures, session IDs,
// private keys, passphrases, and process command lines.
type AuditEvent struct {
	Timestamp              time.Time     `json:"timestamp"`
	Outcome                AuditOutcome  `json:"outcome"`
	KeyType                string        `json:"key_type,omitempty"`
	Fingerprint            string        `json:"fingerprint,omitempty"`
	ActionKind             string        `json:"action_kind,omitempty"`
	ActionCategory         string        `json:"action_category,omitempty"`
	ActionHostBound        bool          `json:"action_host_bound,omitempty"`
	Transport              string        `json:"transport,omitempty"`
	CallerPID              uint32        `json:"caller_pid,omitempty"`
	CallerPIDSource        string        `json:"caller_pid_source,omitempty"`
	CallerProcess          string        `json:"caller_process,omitempty"`
	CallerExecutable       string        `json:"caller_executable,omitempty"`
	CallerAncestryVerified bool          `json:"caller_ancestry_verified,omitempty"`
	CallerParents          []ProcessInfo `json:"caller_parents,omitempty"`
	ConfirmRequired        bool          `json:"confirm_required"`
	ConfirmDurationMs      int64         `json:"confirm_duration_ms,omitempty"`
}

// ClassifySSHSigNamespace maps an arbitrary SSHSIG namespace to a small fixed
// allowlist so arbitrary signing-derived strings are never written to disk.
func ClassifySSHSigNamespace(namespace string) string {
	switch strings.ToLower(strings.TrimSpace(namespace)) {
	case "":
		return ""
	case "git":
		return "git"
	case "file":
		return "file"
	default:
		return "other"
	}
}

// Sanitize returns a copy of e with all display fields sanitized.
func (e AuditEvent) Sanitize() AuditEvent {
	e.KeyType = SanitizeDisplayString(e.KeyType, 64)
	e.Fingerprint = SanitizeDisplayString(e.Fingerprint, 128)
	e.ActionKind = SanitizeDisplayString(e.ActionKind, 32)
	e.ActionCategory = ClassifySSHSigNamespace(e.ActionCategory)
	e.Transport = SanitizeDisplayString(e.Transport, 64)
	e.CallerPIDSource = SanitizeDisplayString(e.CallerPIDSource, 64)
	e.CallerProcess = SanitizeDisplayString(e.CallerProcess, 128)
	e.CallerExecutable = SanitizeDisplayString(e.CallerExecutable, 260)
	if len(e.CallerParents) > 0 {
		parents := make([]ProcessInfo, len(e.CallerParents))
		for i, p := range e.CallerParents {
			parents[i] = ProcessInfo{
				PID:            p.PID,
				Name:           SanitizeDisplayString(p.Name, 128),
				ExecutablePath: SanitizeDisplayString(p.ExecutablePath, 260),
			}
		}
		e.CallerParents = parents
	}
	return e
}

// Auditor persists metadata-only signing audit events.
type Auditor interface {
	LogAudit(AuditEvent)
}

// AuditorFunc adapts a function into an Auditor.
type AuditorFunc func(AuditEvent)

func (f AuditorFunc) LogAudit(e AuditEvent) {
	f(e)
}
