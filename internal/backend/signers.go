package backend

import (
	"fmt"
	"io"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// SignersFor binds signers to the backend, including its caller and context.
// The connection used to list external keys may already be closed by the
// time Sign runs. Embedded keys must still pass the current policy checks.
func SignersFor(b Backend) ([]ssh.Signer, error) {
	keys, err := b.List()
	if err != nil {
		return nil, err
	}
	signers := make([]ssh.Signer, 0, len(keys))
	for _, key := range keys {
		signers = append(signers, &backendSigner{backend: b, pub: key})
	}
	return signers, nil
}

type backendSigner struct {
	backend Backend
	pub     ssh.PublicKey
}

var _ ssh.AlgorithmSigner = (*backendSigner)(nil)

func (s *backendSigner) PublicKey() ssh.PublicKey { return s.pub }

func (s *backendSigner) Sign(_ io.Reader, data []byte) (*ssh.Signature, error) {
	return s.backend.Sign(s.pub, data)
}

func (s *backendSigner) SignWithAlgorithm(random io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	if algorithm == "" || algorithm == s.pub.Type() {
		return s.Sign(random, data)
	}
	if key, err := ssh.ParsePublicKey(s.pub.Marshal()); err == nil {
		if cert, ok := key.(*ssh.Certificate); ok && algorithm == cert.Key.Type() {
			return s.Sign(random, data)
		}
	}
	var flags agent.SignatureFlags
	switch algorithm {
	case ssh.KeyAlgoRSASHA256:
		flags = agent.SignatureFlagRsaSha256
	case ssh.KeyAlgoRSASHA512:
		flags = agent.SignatureFlagRsaSha512
	default:
		return nil, fmt.Errorf("agent: unsupported signature algorithm %q", algorithm)
	}
	return s.backend.SignWithFlags(s.pub, data, flags)
}
