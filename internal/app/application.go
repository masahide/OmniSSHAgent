package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/masahide/OmniSSHAgent/internal/interfaces"
)

type StateSink interface {
	SetState(State)
}

type Application struct {
	components []interfaces.Component
	sink       StateSink
	logger     *slog.Logger
	mu         sync.RWMutex
	state      State
	cancel     context.CancelFunc
	done       chan struct{}
	shutdown   sync.Once
}

func New(components []interfaces.Component, sink StateSink, logger *slog.Logger) *Application {
	return &Application{components: components, sink: sink, logger: logger, state: StateDegraded, done: make(chan struct{})}
}

func (a *Application) State() State {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state
}

func (a *Application) Run(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	type result struct {
		index int
		err   error
	}
	var wg sync.WaitGroup
	startup := make(chan result, len(a.components))
	exits := make(chan result, len(a.components))
	for i, component := range a.components {
		wg.Go(func() {
			stopped := make(chan error, 1)
			go func() {
				defer func() {
					if recover() != nil {
						// Panic values can contain request data.
						stopped <- errors.New("component panicked")
					}
				}()
				stopped <- component.Start(ctx)
			}()
			var startupErr error
			if ready, ok := component.(interfaces.ReadyComponent); ok {
				select {
				case startupErr = <-ready.Ready():
				case err := <-stopped:
					// Ready and stopped can both be readable. Even a nil
					// return means this listener is no longer available.
					if err == nil {
						err = errors.New("component stopped during startup")
					}
					startup <- result{i, err}
					return
				case <-ctx.Done():
					startupErr = ctx.Err()
				}
			}
			startup <- result{i, startupErr}
			var failed <-chan error
			if reporter, ok := component.(interfaces.FailureReporter); ok {
				failed = reporter.Failed()
			}
			var err error
			select {
			case err = <-stopped:
			case err = <-failed:
				// Report only the first failure. Keep this worker in the
				// shutdown wait group until the component finishes cleanup.
				defer func() { <-stopped }()
			}
			if startupErr == nil && ctx.Err() == nil {
				exits <- result{i, err}
			}
		})
	}
	go func() { wg.Wait(); close(exits) }()

	statuses := make([]ComponentStatus, len(a.components))
	for range a.components {
		r := <-startup
		name := a.components[r.index].Name()
		statuses[r.index] = ComponentStatus{Name: name, Enabled: true, Running: r.err == nil, Error: r.err}
		if r.err != nil && a.logger != nil && ctx.Err() == nil {
			a.logger.Warn("component startup failed", "component", name, "error", r.err)
		}
	}
	if ctx.Err() == nil {
		a.setState(Aggregate(nil, statuses))
	}

	// Publish exits in one place after startup. Concurrent failures must not
	// call the sink concurrently or let a late Running overwrite Degraded.
	go func() {
		defer close(a.done)
		for r := range exits {
			status := &statuses[r.index]
			status.Running, status.Error = false, r.err
			if a.logger != nil {
				a.logger.Error("component stopped unexpectedly", "component", status.Name, "error", r.err)
			}
			if state := Aggregate(nil, statuses); state != a.State() {
				a.setState(state)
			}
		}
	}()
}

func (a *Application) SetConfigurationError() { a.setState(StateConfigurationError) }

func (a *Application) setState(state State) {
	a.mu.Lock()
	a.state = state
	a.mu.Unlock()
	if a.logger != nil {
		a.logger.Info("application state changed", "state", state)
	}
	if a.sink != nil {
		a.sink.SetState(state)
	}
}

func (a *Application) Shutdown(ctx context.Context) error {
	a.shutdown.Do(func() {
		if a.cancel != nil {
			a.cancel()
		}
	})
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("shutdown components: %w", ctx.Err())
	}
}
