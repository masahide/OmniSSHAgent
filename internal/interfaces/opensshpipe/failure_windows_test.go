//go:build windows

package opensshpipe

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/app"
	"github.com/masahide/OmniSSHAgent/internal/backend"
	"github.com/masahide/OmniSSHAgent/internal/backend/embedded"
	"github.com/masahide/OmniSSHAgent/internal/interfaces"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Drive the real accept and client loops with a connection owned by the test.
type controlledPipe struct {
	*Component
	incoming chan net.Conn
	fail     chan struct{}
	closed   chan struct{}
	once     sync.Once
}

func (p *controlledPipe) Start(ctx context.Context) error { return p.serve(ctx, p) }
func (p *controlledPipe) Addr() net.Addr                  { return nil }
func (p *controlledPipe) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}
func (p *controlledPipe) Accept() (net.Conn, error) {
	select {
	case conn := <-p.incoming:
		return conn, nil
	case <-p.fail:
		return nil, errors.New("test accept failure")
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

type stateChanges []app.State

func (s *stateChanges) SetState(state app.State) { *s = append(*s, state) }

type otherListener struct{ stopped bool }

func (l *otherListener) Name() string { return "other" }
func (l *otherListener) Start(ctx context.Context) error {
	<-ctx.Done()
	l.stopped = true
	return nil
}

func TestPipeListenerFailure(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		pending, shutdownEarly, requestError bool
	}{
		{name: "idle"},
		{name: "pending confirmation", pending: true},
		{name: "shutdown during pending confirmation", pending: true, shutdownEarly: true},
		{name: "ordinary request failure", requestError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				b, err := embedded.NewWithOptions(embedded.Options{
					Confirmer: backend.ConfirmerFunc(func(ctx context.Context, _ backend.ConfirmRequest) (bool, error) {
						close(entered)
						select {
						case <-release:
							return true, nil
						case <-ctx.Done():
							return false, ctx.Err()
						}
					}),
				})
				if err != nil {
					t.Fatal(err)
				}
				var logs bytes.Buffer
				logger := slog.New(slog.NewTextHandler(&logs, nil))
				p := &controlledPipe{Component: New(b, logger), incoming: make(chan net.Conn), fail: make(chan struct{}), closed: make(chan struct{})}
				other := &otherListener{}
				var states stateChanges
				a := app.New([]interfaces.Component{p, other}, &states, logger)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				a.Run(ctx)
				synctest.Wait()
				if a.State() != app.StateRunning {
					t.Fatal("listener did not start")
				}

				if tc.pending || tc.requestError {
					pub, priv, err := ed25519.GenerateKey(rand.Reader)
					if err != nil {
						t.Fatal(err)
					}
					key, err := ssh.NewPublicKey(pub)
					if err != nil {
						t.Fatal(err)
					}
					server, client := net.Pipe()
					defer client.Close()
					p.incoming <- server
					remote := agent.NewClient(client)
					if tc.pending {
						if err := b.Add(agent.AddedKey{PrivateKey: priv, ConfirmBeforeUse: true}); err != nil {
							t.Fatal(err)
						}
						go func() { _, _ = remote.Sign(key, nil) }()
						<-entered
					} else {
						if _, err := remote.Sign(key, nil); err == nil {
							t.Fatal("expected a missing key")
						}
						if _, err := remote.List(); err != nil {
							t.Fatalf("request failure stopped the connection: %v", err)
						}
					}
				}

				want := []app.State{app.StateRunning}
				if !tc.requestError {
					close(p.fail)
					synctest.Wait()
					want = append(want, app.StateDegraded)
					if a.State() != app.StateDegraded || !slices.Equal(states, want) || strings.Count(logs.String(), "component=openssh") != 1 {
						t.Errorf("before releasing handlers: state=%s transitions=%v diagnostics=%s", a.State(), states, logs.String())
					}
					if other.stopped {
						t.Error("stopped the healthy listener")
					}
					if keys, err := b.List(); err != nil || tc.pending && len(keys) != 1 {
						t.Error("shared backend became unavailable")
					}
				}
				if tc.shutdownEarly {
					short, stop := context.WithTimeout(t.Context(), time.Second)
					defer stop()
					if err := a.Shutdown(short); !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("lost track of pending handler: %v", err)
					}
				}
				unblock()
				synctest.Wait()
				if err := a.Shutdown(t.Context()); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(states, want) || strings.Count(logs.String(), "component=openssh") != len(want)-1 {
					t.Fatalf("after cleanup: transitions=%v diagnostics=%s", states, logs.String())
				}
			})
		})
	}
}
