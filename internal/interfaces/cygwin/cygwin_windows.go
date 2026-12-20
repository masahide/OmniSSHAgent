//go:build windows

package cygwin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/windows"
)

type Component struct {
	backend          backend.Backend
	path             string
	handshakeTimeout time.Duration
	logger           *slog.Logger
	ready            chan error
	readyOnce        sync.Once
}

func New(b backend.Backend, path string, timeout time.Duration, logger *slog.Logger) *Component {
	return &Component{backend: b, path: path, handshakeTimeout: timeout, logger: logger, ready: make(chan error, 1)}
}
func (c *Component) Name() string          { return "cygwin" }
func (c *Component) Ready() <-chan error   { return c.ready }
func (c *Component) reportReady(err error) { c.readyOnce.Do(func() { c.ready <- err }) }

func (c *Component) Start(ctx context.Context) (resultErr error) {
	defer func() {
		if resultErr != nil {
			c.reportReady(resultErr)
		}
	}()
	if err := c.prepareExisting(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0700); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen on loopback: %w", err)
	}
	defer listener.Close()
	nonce := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("create nonce: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	files, err := c.writeFiles(port, nonce)
	if err != nil {
		return err
	}
	defer func() {
		if err := removePair(c.path, files); err != nil && c.logger != nil {
			c.logger.Warn("Cygwin socket cleanup skipped or incomplete", "error", err)
		}
	}()
	c.reportReady(nil)

	go func() {
		<-ctx.Done()
		listener.Close()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept Cygwin client: %w", err)
		}
		go c.handle(ctx, conn, nonce)
	}
}

func (c *Component) handle(ctx context.Context, conn net.Conn, nonce []byte) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(c.handshakeTimeout))
	got := make([]byte, 16)
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, nonce) {
		return
	}
	if _, err := conn.Write(nonce); err != nil {
		return
	}
	pidData := make([]byte, 12)
	if _, err := io.ReadFull(conn, pidData); err != nil {
		return
	}
	binary.LittleEndian.PutUint32(pidData[:4], uint32(os.Getpid()))
	if _, err := conn.Write(pidData); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()
	err := agent.ServeAgent(backend.WithCaller(c.backend, backend.CallerInfo{Transport: "Cygwin/MSYS2"}), conn)
	close(done)
	if err != nil && !errors.Is(err, io.EOF) && c.logger != nil {
		c.logger.Warn("Cygwin client request failed", "error", err)
	}
}

func nonceText(nonce []byte) string {
	parts := make([]string, 0, 4)
	for i := 0; i < 16; i += 4 {
		parts = append(parts, hex.EncodeToString([]byte{nonce[i+3], nonce[i+2], nonce[i+1], nonce[i]}))
	}
	return strings.Join(parts, "-")
}

func parseSocketNonce(value string) ([]byte, bool) {
	fields := strings.Fields(value)
	if len(fields) != 4 || fields[0] != "!<socket" || fields[2] != "s" {
		return nil, false
	}
	port, err := strconv.ParseUint(strings.TrimPrefix(fields[1], ">"), 10, 16)
	if err != nil || port == 0 || !strings.HasPrefix(fields[1], ">") {
		return nil, false
	}
	words := strings.Split(fields[3], "-")
	if len(words) != 4 {
		return nil, false
	}
	out := make([]byte, 0, 16)
	for _, word := range words {
		b, err := hex.DecodeString(word)
		if err != nil || len(b) != 4 {
			return nil, false
		}
		out = append(out, b[3], b[2], b[1], b[0])
	}
	return out, true
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// ERROR_INVALID_PARAMETER is returned for a PID that no longer exists.
		// Any other error (notably access denied) cannot prove staleness, so
		// preserve the files.
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	return true
}
