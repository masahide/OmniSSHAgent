package backend

import (
	"context"

	"golang.org/x/crypto/ssh/agent"
)

// Backend is the protocol-level contract used by compatibility interfaces.
type Backend interface {
	agent.ExtendedAgent
}

// WithContext scopes blocking operations to a caller's lifetime without
// changing the shared backend used by other clients.
func WithContext(b Backend, ctx context.Context) Backend {
	if scoped, ok := b.(interface{ WithContext(context.Context) Backend }); ok {
		return scoped.WithContext(ctx)
	}
	return b
}
