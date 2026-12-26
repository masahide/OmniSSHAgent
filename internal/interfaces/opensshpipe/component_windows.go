//go:build windows

package opensshpipe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"

	"github.com/Microsoft/go-winio"
	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/windows"
)

const StandardPipePath = `\\.\pipe\openssh-ssh-agent`

type Component struct {
	backend   backend.Backend
	pipePath  string
	logger    *slog.Logger
	ready     chan error
	readyOnce sync.Once
	failed    chan error
}

func New(b backend.Backend, logger *slog.Logger) *Component {
	return newWithPipePath(b, StandardPipePath, logger)
}

func newWithPipePath(b backend.Backend, pipePath string, logger *slog.Logger) *Component {
	return &Component{
		backend:  b,
		pipePath: pipePath,
		logger:   logger,
		ready:    make(chan error, 1),
		failed:   make(chan error, 1),
	}
}

func (c *Component) Name() string          { return "openssh" }
func (c *Component) Ready() <-chan error   { return c.ready }
func (c *Component) Failed() <-chan error  { return c.failed }
func (c *Component) reportReady(err error) { c.readyOnce.Do(func() { c.ready <- err }) }

func (c *Component) Start(ctx context.Context) (resultErr error) {
	defer func() {
		if resultErr != nil {
			c.reportReady(resultErr)
		}
	}()

	securityDescriptor, err := pipeSecurityDescriptor()
	if err != nil {
		return err
	}
	listener, err := winio.ListenPipe(c.pipePath, &winio.PipeConfig{
		SecurityDescriptor: securityDescriptor,
	})
	if err != nil {
		return fmt.Errorf("listen on OpenSSH Named Pipe %s: %w", c.pipePath, err)
	}
	return c.serve(ctx, listener)
}

func (c *Component) serve(ctx context.Context, listener net.Listener) error {
	runCtx, cancel := context.WithCancel(ctx)
	var clients sync.WaitGroup
	defer func() {
		cancel()
		_ = listener.Close()
		clients.Wait()
	}()
	go func() {
		<-runCtx.Done()
		_ = listener.Close()
	}()

	c.reportReady(nil)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			failure := fmt.Errorf("accept OpenSSH Named Pipe client: %w", err)
			c.failed <- failure
			return failure
		}
		clients.Add(1)
		go func() {
			defer clients.Done()
			c.handle(runCtx, conn)
		}()
	}
}

func (c *Component) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	caller := callerFromPipe(conn)
	stopCloser := make(chan struct{})
	closerDone := make(chan struct{})
	go func() {
		defer close(closerDone)
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopCloser:
		}
	}()

	err := agent.ServeAgent(backend.WithCaller(c.backend, caller), conn)
	close(stopCloser)
	<-closerDone
	if err != nil && !errors.Is(err, io.EOF) && ctx.Err() == nil && c.logger != nil {
		c.logger.Warn("OpenSSH Named Pipe client request failed", "error", err)
	}
}

func callerFromPipe(conn net.Conn) backend.CallerInfo {
	caller := backend.CallerInfo{Transport: "OpenSSH Pipe", PIDSource: backend.PIDSourceNone}
	fdConn, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return caller
	}
	handle := fdConn.Fd()
	if handle == 0 {
		return caller
	}
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(windows.Handle(handle), &pid); err == nil && pid != 0 {
		caller.PID = pid
		caller.PIDSource = backend.PIDSourceOpenSSHPipeOS
	}
	return caller
}

func pipeSecurityDescriptor() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("get current user SID: %w", err)
	}
	if user.User.Sid == nil {
		return "", errors.New("get current user SID: token has no user SID")
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;" + user.User.Sid.String() + ")", nil
}
