package backend

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClassifySSHSigNamespaceExactMatch(t *testing.T) {
	cases := map[string]string{
		"":         "",
		"git":      "git",
		"file":     "file",
		"other-ns": "other",
		"Git":      "other",
		"GIT":      "other",
		"git ":     "other",
		" git":     "other",
		"FILE":     "other",
		"File":     "other",
		" file":    "other",
		"file\n":   "other",
		"git@host": "other",
	}
	for ns, want := range cases {
		if got := ClassifySSHSigNamespace(ns); got != want {
			t.Fatalf("ClassifySSHSigNamespace(%q)=%q, want %q", ns, got, want)
		}
		e := AuditEvent{Outcome: AuditAllowed, ActionKind: ActionSSHSig, ActionCategory: ns}
		if got := e.Sanitize().ActionCategory; got != want {
			t.Fatalf("persisted category for %q=%q, want %q", ns, got, want)
		}
	}
	e := AuditEvent{Outcome: AuditAllowed, ActionKind: ActionSSHAuth, ActionCategory: "git"}
	if got := e.Sanitize().ActionCategory; got != "" {
		t.Fatalf("non-SSHSIG action kept category %q", got)
	}
}

func TestAuditMetadataAllowlist(t *testing.T) {
	const untrusted = "unrecognized-value"
	e := AuditEvent{
		Outcome: untrusted, KeyType: untrusted, Fingerprint: "SHA256:" + untrusted,
		ActionKind: untrusted, ActionCategory: untrusted, ActionHostBound: true,
		Transport: untrusted, CallerPIDSource: untrusted,
		CallerParents: []ProcessInfo{{PID: 1, Name: untrusted}},
	}
	clean := e.Sanitize()
	data, err := json.Marshal(clean)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), untrusted) || clean.Outcome != AuditError || clean.ActionKind != ActionUnknown || clean.ActionHostBound {
		t.Fatal("unrecognized metadata reached the audit record")
	}
	e.Fingerprint = "SHA256:" + strings.Repeat("A", 42) + "\n"
	if e.Sanitize().Fingerprint != "" {
		t.Fatal("accepted a short digest padded with a line break")
	}
	for _, ns := range []string{"git", "file", "other"} {
		e.ActionKind = ActionSSHSig
		e.ActionCategory = ns
		if got := e.Sanitize().ActionCategory; got != ns {
			t.Fatalf("category=%s, want %s", got, ns)
		}
	}
	e.CallerAncestryVerified = true
	e.CallerParents = make([]ProcessInfo, maxCallerParents+2)
	if got := len(e.Sanitize().CallerParents); got != maxCallerParents {
		t.Fatalf("got %d parents, want %d", got, maxCallerParents)
	}
}
