// audit.go defines the strictly bounded, metadata-only AuditEvent schema,
// fixed SSHSIG category allowlist, and Auditor interface for journaling SSH
// agent signing requests without persisting signing data or secrets.

package backend

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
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
// private keys, passphrases, process paths and command lines.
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
	CallerAncestryVerified bool          `json:"caller_ancestry_verified,omitempty"`
	CallerParents          []ProcessInfo `json:"caller_parents,omitempty"`
	ConfirmRequired        bool          `json:"confirm_required"`
	ConfirmDurationMs      int64         `json:"confirm_duration_ms,omitempty"`
}

// ClassifySSHSigNamespace maps an arbitrary SSHSIG namespace to a small fixed
// allowlist so arbitrary signing-derived strings are never written to disk.
// Matching is exact, as in OpenSSH's verifier: only the literal "git" and
// "file" labels get their own category; every other nonempty namespace is
// reported as "other".
func ClassifySSHSigNamespace(namespace string) string {
	switch namespace {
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

// Sanitize restricts persisted fields to known values. In particular, the
// key format of a rejected request can be an arbitrary client-supplied string.
func (e AuditEvent) Sanitize() AuditEvent {
	switch e.Outcome {
	case AuditAllowed, AuditAutoAllowed, AuditDenied, AuditTimeout, AuditCanceled, AuditLocked, AuditExpired, AuditKeyNotFound, AuditError:
	default:
		e.Outcome = AuditError
	}
	switch e.KeyType {
	case ssh.KeyAlgoRSA, ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoSKECDSA256, ssh.KeyAlgoSKED25519, ssh.InsecureKeyAlgoDSA,
		ssh.CertAlgoRSAv01, ssh.CertAlgoED25519v01, ssh.CertAlgoECDSA256v01, ssh.CertAlgoECDSA384v01,
		ssh.CertAlgoECDSA521v01, ssh.CertAlgoSKECDSA256v01, ssh.CertAlgoSKED25519v01, ssh.InsecureCertAlgoDSAv01:
	default:
		e.KeyType = ""
	}
	encoded, ok := strings.CutPrefix(e.Fingerprint, "SHA256:")
	if !ok || len(encoded) != base64.RawStdEncoding.EncodedLen(sha256.Size) {
		e.Fingerprint = ""
	} else if digest, err := base64.RawStdEncoding.Strict().DecodeString(encoded); err != nil || len(digest) != sha256.Size {
		e.Fingerprint = ""
	}
	switch e.ActionKind {
	case ActionSSHSig:
		e.ActionCategory = ClassifySSHSigNamespace(e.ActionCategory)
		e.ActionHostBound = false
	case ActionSSHAuth:
		e.ActionCategory = ""
	default:
		e.ActionKind, e.ActionCategory, e.ActionHostBound = ActionUnknown, "", false
	}
	switch e.Transport {
	case "OpenSSH Pipe", "Pageant", "Cygwin/MSYS2":
	default:
		e.Transport = ""
	}
	switch e.CallerPIDSource {
	case PIDSourceOpenSSHPipeOS, PIDSourcePageantWindowUnverified, PIDSourceNone:
	default:
		e.CallerPIDSource = ""
	}
	e.CallerProcess = auditProcessName(e.CallerProcess)
	if !e.CallerAncestryVerified || len(e.CallerParents) == 0 {
		e.CallerAncestryVerified = false
		e.CallerParents = nil
		return e
	}
	parents := make([]ProcessInfo, min(len(e.CallerParents), maxCallerParents))
	for i := range parents {
		p := e.CallerParents[i]
		parents[i] = ProcessInfo{PID: p.PID, Name: auditProcessName(p.Name)}
	}
	e.CallerParents = parents
	return e
}

func auditProcessName(name string) string {
	return SanitizeDisplayString(name[strings.LastIndexAny(name, "/\\")+1:], 128)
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
