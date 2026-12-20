//go:build windows

package openssh

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

type Dialer func(context.Context, string) (io.ReadWriteCloser, error)

// Approval prompts in external agents may take much longer than dialing.
const defaultRequestTimeout = 2 * time.Minute

type Client struct {
	ctx            context.Context
	requestTimeout time.Duration
	pipePath       string
	timeout        time.Duration
	dial           Dialer
}

func New(pipePath string, timeout time.Duration) *Client {
	return NewWithDialer(pipePath, timeout, func(ctx context.Context, path string) (io.ReadWriteCloser, error) {
		return winio.DialPipeContext(ctx, path)
	})
}

func NewWithDialer(pipePath string, timeout time.Duration, dial Dialer) *Client {
	return &Client{
		ctx: context.Background(), pipePath: NormalizePipePath(pipePath), dial: dial,
		timeout: timeout, requestTimeout: defaultRequestTimeout,
	}
}

func NormalizePipePath(path string) string {
	const prefix = `\\.\pipe\`
	if len(path) >= len(prefix) && strings.EqualFold(path[:len(prefix)], prefix) {
		return path
	}
	return prefix + path
}

func (c *Client) WithContext(ctx context.Context) backend.Backend {
	scoped := *c
	scoped.ctx = ctx
	return &scoped
}

// Each operation owns one connection. Closing it interrupts both pending
// reads and writes, including a peer that accepted but never replied.
func request[T any](c *Client, op string, perform func(agent.ExtendedAgent) (T, error)) (T, error) {
	var zero T
	if err := c.ctx.Err(); err != nil {
		return zero, err
	}
	dialCtx, cancelDial := context.WithTimeout(c.ctx, c.timeout)
	conn, err := c.dial(dialCtx, c.pipePath)
	cancelDial()
	if err != nil {
		if c.ctx.Err() != nil {
			return zero, c.ctx.Err()
		}
		kind := backend.ErrorUnavailable
		if errors.Is(err, context.DeadlineExceeded) {
			kind = backend.ErrorTimeout
		}
		return zero, &backend.Error{Kind: kind, Operation: "connect", Err: err}
	}
	ctx, cancel := context.WithTimeout(c.ctx, c.requestTimeout)
	defer cancel()
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	defer closeConn()
	stop := context.AfterFunc(ctx, closeConn)
	defer stop()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	result, err := perform(agent.NewClient(conn))
	if err != nil && ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return zero, &backend.Error{Kind: backend.ErrorTimeout, Operation: op, Err: ctx.Err()}
		}
		return zero, ctx.Err()
	}
	return result, err
}

func (c *Client) change(op string, perform func(agent.ExtendedAgent) error) error {
	_, err := request(c, op, func(a agent.ExtendedAgent) (struct{}, error) {
		return struct{}{}, perform(a)
	})
	return err
}

func (c *Client) List() ([]*agent.Key, error) {
	return request(c, "list", agent.ExtendedAgent.List)
}

func (c *Client) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return request(c, "sign", func(a agent.ExtendedAgent) (*ssh.Signature, error) {
		return a.Sign(key, data)
	})
}

func (c *Client) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	return request(c, "sign", func(a agent.ExtendedAgent) (*ssh.Signature, error) {
		return a.SignWithFlags(key, data, flags)
	})
}

func (c *Client) Add(key agent.AddedKey) error {
	return c.change("add", func(a agent.ExtendedAgent) error { return a.Add(key) })
}

func (c *Client) Remove(key ssh.PublicKey) error {
	return c.change("remove", func(a agent.ExtendedAgent) error { return a.Remove(key) })
}

func (c *Client) RemoveAll() error {
	return c.change("remove all", agent.ExtendedAgent.RemoveAll)
}

func (c *Client) Lock(passphrase []byte) error {
	return c.change("lock", func(a agent.ExtendedAgent) error { return a.Lock(passphrase) })
}

func (c *Client) Unlock(passphrase []byte) error {
	return c.change("unlock", func(a agent.ExtendedAgent) error { return a.Unlock(passphrase) })
}

func (c *Client) Signers() ([]ssh.Signer, error) {
	return backend.SignersFor(c)
}

func (c *Client) Extension(extensionType string, contents []byte) ([]byte, error) {
	return request(c, "extension", func(a agent.ExtendedAgent) ([]byte, error) {
		return a.Extension(extensionType, contents)
	})
}
