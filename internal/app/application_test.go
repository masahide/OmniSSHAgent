package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/interfaces"
	"github.com/masahide/OmniSSHAgent/internal/testutil"
)

type sink struct{ state State }

func (s *sink) SetState(state State) { s.state = state }

type stubbornComponent struct{}

func (stubbornComponent) Name() string                { return "stubborn" }
func (stubbornComponent) Start(context.Context) error { select {} }

type panicComponent struct{}

func (panicComponent) Name() string                { return "panic" }
func (panicComponent) Start(context.Context) error { panic("boom") }
func (panicComponent) Ready() <-chan error         { return make(chan error) }

// exitComponent reports ready and then runs exit.
type exitComponent struct {
	name string
	exit func(context.Context) error
}

func (c exitComponent) Name() string                    { return c.name }
func (c exitComponent) Start(ctx context.Context) error { return c.exit(ctx) }
func (c exitComponent) Ready() <-chan error {
	ready := make(chan error, 1)
	ready <- nil
	return ready
}

type orderedStopComponent struct {
	name      string
	delay     time.Duration
	ready     chan error
	stopped   chan string
	readyOnce sync.Once
}

func newOrderedStopComponent(name string, delay time.Duration, stopped chan string) *orderedStopComponent {
	return &orderedStopComponent{name: name, delay: delay, ready: make(chan error, 1), stopped: stopped}
}

func (c *orderedStopComponent) Name() string        { return c.name }
func (c *orderedStopComponent) Ready() <-chan error { return c.ready }
func (c *orderedStopComponent) Start(ctx context.Context) error {
	c.readyOnce.Do(func() { c.ready <- nil })
	<-ctx.Done()
	time.Sleep(c.delay)
	c.stopped <- c.name
	return nil
}

func TestApplicationDegradedAndShutdown(t *testing.T) {
	stateSink := &sink{}
	components := []interfaces.Component{
		&testutil.Component{ComponentName: "ok"},
		&testutil.Component{ComponentName: "bad", StartError: errors.New("conflict")},
	}
	a := New(components, stateSink, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.Run(context.Background())
	if a.State() != StateDegraded {
		t.Fatal(a.State())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownIsIdempotent(t *testing.T) {
	a := New([]interfaces.Component{&testutil.Component{ComponentName: "ok"}}, &sink{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.Run(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownTimeout(t *testing.T) {
	a := New([]interfaces.Component{stubbornComponent{}}, &sink{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.Run(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := a.Shutdown(ctx); err == nil {
		t.Fatal("expected timeout")
	}
}

func TestComponentPanicBecomesDegraded(t *testing.T) {
	a := New([]interfaces.Component{panicComponent{}}, &sink{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.Run(context.Background())
	if a.State() != StateDegraded {
		t.Fatal(a.State())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestComponentExitAfterReadyBecomesDegraded(t *testing.T) {
	var fail chan struct{}
	exits := map[string]func(context.Context) error{
		"error": func(context.Context) error { <-fail; return errors.New("accept failed") },
		"nil":   func(context.Context) error { <-fail; return nil },
		"panic": func(context.Context) error { <-fail; panic("boom") },
	}
	for name, exit := range exits {
		synctest.Test(t, func(t *testing.T) {
			fail = make(chan struct{})
			healthyStopped := false
			healthy := exitComponent{"healthy", func(ctx context.Context) error {
				<-ctx.Done()
				healthyStopped = true
				return nil
			}}
			stateSink := &sink{}
			var logs bytes.Buffer
			a := New([]interfaces.Component{exitComponent{"broken", exit}, healthy}, stateSink, slog.New(slog.NewTextHandler(&logs, nil)))
			a.Run(t.Context())
			synctest.Wait()
			if a.State() != StateRunning {
				t.Fatalf("%s: state before the exit=%s", name, a.State())
			}

			close(fail)
			synctest.Wait()
			if a.State() != StateDegraded || stateSink.state != StateDegraded {
				t.Fatalf("%s: state=%s sink=%s", name, a.State(), stateSink.state)
			}
			if !strings.Contains(logs.String(), "component=broken") {
				t.Fatalf("%s: the log does not name the component: %s", name, logs.String())
			}
			if healthyStopped {
				t.Fatalf("%s: the healthy component stopped", name)
			}
			if err := a.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestComponentExitDuringStartupStaysDegraded(t *testing.T) {
	for range 200 {
		synctest.Test(t, func(t *testing.T) {
			stateSink := &sink{}
			broken := exitComponent{"broken", func(context.Context) error { return errors.New("accept failed") }}
			a := New([]interfaces.Component{broken, &testutil.Component{ComponentName: "ok"}}, stateSink, slog.New(slog.DiscardHandler))
			a.Run(t.Context())
			synctest.Wait()
			if a.State() != StateDegraded || stateSink.state != StateDegraded {
				t.Fatalf("state=%s sink=%s", a.State(), stateSink.state)
			}
			if err := a.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestShutdownIsNotAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stateSink := &sink{}
		// Closing the listener for the shutdown can end Accept with an error.
		closing := exitComponent{"closing", func(ctx context.Context) error { <-ctx.Done(); return errors.New("listener closed") }}
		a := New([]interfaces.Component{closing}, stateSink, slog.New(slog.DiscardHandler))
		a.Run(t.Context())
		if err := a.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		if a.State() != StateRunning || stateSink.state != StateRunning {
			t.Fatalf("state=%s sink=%s", a.State(), stateSink.state)
		}
	})
}

func TestShutdownDuringFailure(t *testing.T) {
	for range 200 {
		fail := make(chan struct{})
		broken := exitComponent{"broken", func(context.Context) error { <-fail; return errors.New("accept failed") }}
		a := New([]interfaces.Component{broken, &testutil.Component{ComponentName: "ok"}}, &sink{}, slog.New(slog.DiscardHandler))
		a.Run(context.Background())
		go close(fail)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		for range 2 {
			if err := a.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestConfigurationErrorDoesNotStartComponents(t *testing.T) {
	component := &testutil.Component{ComponentName: "must-not-start"}
	stateSink := &sink{}
	a := New([]interfaces.Component{component}, stateSink, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.SetConfigurationError()
	if component.Started.Load() {
		t.Fatal("component started in configuration error mode")
	}
	if a.State() != StateConfigurationError || stateSink.state != StateConfigurationError {
		t.Fatalf("state=%s sink=%s", a.State(), stateSink.state)
	}
}

func TestPageantCygwinTrayStopInAnyOrder(t *testing.T) {
	orders := [][]string{
		{"pageant", "cygwin", "tray"},
		{"pageant", "tray", "cygwin"},
		{"cygwin", "pageant", "tray"},
		{"cygwin", "tray", "pageant"},
		{"tray", "pageant", "cygwin"},
		{"tray", "cygwin", "pageant"},
	}
	for _, order := range orders {
		checkShutdown := func(t *testing.T) {
			stopped := make(chan string, 3)
			delayByName := map[string]time.Duration{
				order[0]: 0,
				order[1]: 10 * time.Millisecond,
				order[2]: 20 * time.Millisecond,
			}
			components := []interfaces.Component{
				newOrderedStopComponent("pageant", delayByName["pageant"], stopped),
				newOrderedStopComponent("cygwin", delayByName["cygwin"], stopped),
				newOrderedStopComponent("tray", delayByName["tray"], stopped),
			}
			application := New(components, &sink{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			application.Run(context.Background())
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := application.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			var actual []string
			for range 3 {
				actual = append(actual, <-stopped)
			}
			for index, name := range order {
				if actual[index] != name {
					t.Fatalf("stop order=%v, want %v", actual, order)
				}
			}
		}
		t.Run(order[0]+"-"+order[1]+"-"+order[2], func(t *testing.T) {
			// Advance the test clock only when all components are blocked.
			// A busy Windows scheduler can otherwise reorder the timers.
			synctest.Test(t, checkShutdown)
		})
	}
}
