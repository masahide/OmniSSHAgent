package interfaces

import "context"

// Component is a long-running compatibility interface.
// Start returns only after startup fails or the component stops.
type Component interface {
	Name() string
	Start(context.Context) error
}

// ReadyComponent reports whether its externally visible resources were
// prepared successfully. The channel yields exactly one startup result.
type ReadyComponent interface {
	Component
	Ready() <-chan error
}

// FailureReporter can report a terminal listener error before Start returns
// from draining clients. It sends at most one error and stays silent during
// normal shutdown. Start still owns all cleanup.
type FailureReporter interface {
	Component
	Failed() <-chan error
}
