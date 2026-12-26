// caller.go defines caller attribution, inferred SSH signing action parsing,
// display-string sanitization, and optional backend capability interfaces
// (Confirmer, CallerAwareBackend, MetadataLister) used by compatibility
// adapters and the embedded backend.

package backend

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh/agent"
)

const (
	ActionUnknown = "unknown"
	ActionSSHAuth = "ssh-auth"
	ActionSSHSig  = "sshsig"

	PIDSourceNone                    = "none"
	PIDSourceOpenSSHPipeOS           = "openssh_pipe_os"
	PIDSourcePageantWindowUnverified = "pageant_window_unverified"

	sshMsgUserAuthRequest = 50
	maxDisplayLen         = 256
)

var sshSigMagic = []byte("SSHSIG")

// SanitizeDisplayString removes NUL bytes, control characters, Unicode line/paragraph
// separators, and Unicode format/BiDi override characters from untrusted wire strings,
// and truncates overlong values so UI controls cannot be spoofed or broken.
func SanitizeDisplayString(s string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = maxDisplayLen
	}
	var b strings.Builder
	b.Grow(min(len(s), maxLen))
	count := 0
	for _, r := range s {
		if r == 0 || r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if count >= maxLen {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// ProcessInfo identifies a local process in a caller's parent chain.
type ProcessInfo struct {
	PID            uint32 `json:"pid"`
	Name           string `json:"name,omitempty"`
	ExecutablePath string `json:"executable_path,omitempty"`
}

// CallerInfo describes the local client requesting an agent operation.
type CallerInfo struct {
	Transport        string
	PID              uint32
	PIDSource        string
	ProcessName      string
	ExecutablePath   string
	AncestryVerified bool
	Parents          []ProcessInfo
}

// Summary formats caller metadata for display in confirmation prompts.
func (c CallerInfo) Summary() string {
	transport := SanitizeDisplayString(c.Transport, 64)
	name := SanitizeDisplayString(c.ProcessName, 128)
	exePath := SanitizeDisplayString(c.ExecutablePath, 260)
	pidQual := ""
	if c.PID != 0 && c.PIDSource != PIDSourceOpenSSHPipeOS {
		pidQual = ", unverified"
	}

	var base string
	switch {
	case name != "" && c.PID != 0 && transport != "":
		base = fmt.Sprintf("%s (PID %d%s) via %s", name, c.PID, pidQual, transport)
	case name != "" && c.PID != 0:
		base = fmt.Sprintf("%s (PID %d%s)", name, c.PID, pidQual)
	case c.PID != 0 && transport != "":
		base = fmt.Sprintf("PID %d%s via %s", c.PID, pidQual, transport)
	case c.PID != 0:
		base = fmt.Sprintf("PID %d%s", c.PID, pidQual)
	case transport != "":
		base = transport
	default:
		base = "Unknown client"
	}
	if exePath != "" && exePath != name {
		base = fmt.Sprintf("%s [%s]", base, exePath)
	}
	if len(c.Parents) > 0 {
		var chain []string
		for _, p := range c.Parents {
			pName := SanitizeDisplayString(p.Name, 64)
			if pName != "" {
				chain = append(chain, pName)
			} else if p.PID != 0 {
				chain = append(chain, fmt.Sprintf("PID %d", p.PID))
			}
		}
		if len(chain) > 0 {
			base = fmt.Sprintf("%s <- %s", base, strings.Join(chain, " <- "))
		}
	}
	return base
}

// ActionInfo describes the inferred signing payload (SSH auth vs. SSHSIG).
type ActionInfo struct {
	Kind      string
	Username  string
	Namespace string
	HostBound bool
}

// Summary formats the inferred action for display in confirmation prompts.
func (a ActionInfo) Summary() string {
	switch a.Kind {
	case ActionSSHAuth:
		user := SanitizeDisplayString(a.Username, 128)
		if user != "" {
			if a.HostBound {
				return fmt.Sprintf("SSH authentication as %q (host-bound)", user)
			}
			return fmt.Sprintf("SSH authentication as %q", user)
		}
		return "SSH authentication"
	case ActionSSHSig:
		ns := SanitizeDisplayString(a.Namespace, 128)
		if ns != "" {
			return fmt.Sprintf("SSH signature (namespace: %q)", ns)
		}
		return "SSH signature"
	default:
		return "SSH signature request"
	}
}

// ConfirmRequest holds all context presented to the user before signing.
type ConfirmRequest struct {
	Key         *agent.Key
	Fingerprint string
	Caller      CallerInfo
	Action      ActionInfo
	Timeout     time.Duration
}

// Confirmer prompts the user to approve or deny a signing request.
type Confirmer interface {
	Confirm(ctx context.Context, req ConfirmRequest) (bool, error)
}

// ConfirmerFunc adapts a function into a Confirmer.
type ConfirmerFunc func(ctx context.Context, req ConfirmRequest) (bool, error)

func (f ConfirmerFunc) Confirm(ctx context.Context, req ConfirmRequest) (bool, error) {
	return f(ctx, req)
}

// CallerAwareBackend can attach per-connection caller metadata to a Backend.
type CallerAwareBackend interface {
	Backend
	WithCaller(caller CallerInfo) Backend
}

// WithCaller returns a Backend view bound to caller if b supports it.
func WithCaller(b Backend, caller CallerInfo) Backend {
	if aware, ok := b.(CallerAwareBackend); ok {
		return aware.WithCaller(caller)
	}
	return b
}

// KeyMetadata holds constraint metadata for a key loaded in an embedded backend.
type KeyMetadata struct {
	Key              *agent.Key
	KeyBlob          []byte
	Fingerprint      string
	Comment          string
	ConfirmBeforeUse bool
	ExpiresAt        time.Time
}

// MetadataLister is optionally implemented by backends that track key constraints.
type MetadataLister interface {
	ListMetadata() ([]KeyMetadata, error)
}

// PolicyConfig holds runtime-adjustable confirmation and lifetime policies.
type PolicyConfig struct {
	AlwaysConfirm   bool
	ConfirmTimeout  time.Duration
	DefaultLifetime time.Duration
}

// PolicyUpdater is optionally implemented by backends that support live policy updates.
type PolicyUpdater interface {
	UpdatePolicy(PolicyConfig)
}

// ParseSignData inspects an SSH agent signing payload to infer whether it is
// an SSH user authentication request or an SSHSIG (e.g. git/file signing) blob.
func ParseSignData(data []byte) ActionInfo {
	if info, ok := parseSSHSig(data); ok {
		return info
	}
	if info, ok := parseSSHUserAuth(data); ok {
		return info
	}
	return ActionInfo{Kind: ActionUnknown}
}

func parseSSHSig(data []byte) (ActionInfo, bool) {
	if !bytes.HasPrefix(data, sshSigMagic) {
		return ActionInfo{}, false
	}
	rest := data[len(sshSigMagic):]
	namespace, rest, ok := readSSHString(rest)
	if !ok {
		return ActionInfo{}, false
	}
	// reserved
	if _, rest, ok = readSSHString(rest); !ok {
		return ActionInfo{}, false
	}
	// hash_algorithm
	if _, rest, ok = readSSHString(rest); !ok {
		return ActionInfo{}, false
	}
	// H(message)
	if _, rest, ok = readSSHString(rest); !ok {
		return ActionInfo{}, false
	}
	if len(rest) != 0 {
		return ActionInfo{}, false
	}
	return ActionInfo{
		Kind:      ActionSSHSig,
		Namespace: string(namespace),
	}, true
}

func parseSSHUserAuth(data []byte) (ActionInfo, bool) {
	sessionID, rest, ok := readSSHString(data)
	if !ok || len(sessionID) == 0 || len(rest) < 1 {
		return ActionInfo{}, false
	}
	if rest[0] != sshMsgUserAuthRequest {
		return ActionInfo{}, false
	}
	rest = rest[1:]
	username, rest, ok := readSSHString(rest)
	if !ok {
		return ActionInfo{}, false
	}
	service, rest, ok := readSSHString(rest)
	if !ok || string(service) != "ssh-connection" {
		return ActionInfo{}, false
	}
	method, rest, ok := readSSHString(rest)
	if !ok {
		return ActionInfo{}, false
	}
	methodStr := string(method)
	hostBound := false
	switch methodStr {
	case "publickey":
	case "publickey-hostbound-v00@openssh.com":
		hostBound = true
	default:
		return ActionInfo{}, false
	}
	if len(rest) < 1 || rest[0] != 1 {
		return ActionInfo{}, false
	}
	rest = rest[1:]
	// algorithm
	if _, rest, ok = readSSHString(rest); !ok {
		return ActionInfo{}, false
	}
	// public key blob
	if _, rest, ok = readSSHString(rest); !ok {
		return ActionInfo{}, false
	}
	if hostBound {
		if _, rest, ok = readSSHString(rest); !ok {
			return ActionInfo{}, false
		}
	}
	if len(rest) != 0 {
		return ActionInfo{}, false
	}
	return ActionInfo{
		Kind:      ActionSSHAuth,
		Username:  string(username),
		HostBound: hostBound,
	}, true
}

func readSSHString(b []byte) ([]byte, []byte, bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := binary.BigEndian.Uint32(b[:4])
	b = b[4:]
	if uint64(n) > uint64(len(b)) {
		return nil, nil, false
	}
	return b[:n], b[n:], true
}
