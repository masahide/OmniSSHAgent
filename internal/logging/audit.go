//go:build windows

// audit.go implements the opt-in, size-rotated JSONL audit logger for
// metadata-only SSH signing events with fail-closed error handling.

package logging

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/masahide/OmniSSHAgent/internal/backend"
)

const (
	AuditFileName          = "audit.jsonl"
	DefaultAuditMaxBytes   = 5 * 1024 * 1024
	DefaultAuditMaxBackups = 3
	auditErrorLogInterval  = 1 * time.Minute
)

// AuditLogger writes strictly metadata-only SSH signing audit events as JSON Lines
// into a size-rotated file protected by an explicit ACL (SYSTEM + current user on Windows).
// If file protection or rotation fails, AuditLogger fails closed (does not write
// unprotected or unbounded data) and emits a rate-limited generic warning to errLogger.
type AuditLogger struct {
	dir        string
	maxBytes   int64
	maxBackups int
	errLogger  *slog.Logger

	mu           sync.Mutex
	enabled      bool
	file         io.WriteCloser
	size         int64
	needsNewline bool
	lastErrTime  time.Time
}

var _ backend.Auditor = (*AuditLogger)(nil)

func NewAuditLogger(dir string, enabled bool, errLogger *slog.Logger) *AuditLogger {
	return NewAuditLoggerWithLimits(dir, enabled, DefaultAuditMaxBytes, DefaultAuditMaxBackups, errLogger)
}

func NewAuditLoggerWithLimits(dir string, enabled bool, maxBytes int64, maxBackups int, errLogger *slog.Logger) *AuditLogger {
	if maxBytes <= 0 {
		maxBytes = DefaultAuditMaxBytes
	}
	if maxBackups < 0 {
		maxBackups = 0
	}
	return &AuditLogger{
		dir:        dir,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		errLogger:  errLogger,
		enabled:    enabled,
	}
}

func (a *AuditLogger) Path() string {
	return filepath.Join(a.dir, AuditFileName)
}

func (a *AuditLogger) LogAudit(evt backend.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.enabled || a.dir == "" {
		return
	}

	clean := evt.Sanitize()
	if clean.Timestamp.IsZero() {
		clean.Timestamp = time.Now().UTC()
	} else {
		clean.Timestamp = clean.Timestamp.UTC()
	}
	line, err := json.Marshal(clean)
	if err != nil {
		a.reportErrorLocked("marshal audit event", err)
		return
	}
	line = append(line, '\n')
	if int64(len(line)) > a.maxBytes {
		a.reportErrorLocked("write audit log", errors.New("audit entry exceeds file size limit"))
		return
	}

	if err := a.ensureOpenLocked(); err != nil {
		a.reportErrorLocked("open audit log", err)
		return
	}
	needed := int64(len(line))
	if a.needsNewline {
		needed++
	}
	if a.size > a.maxBytes-needed {
		if err := a.rotateLocked(); err != nil {
			a.reportErrorLocked("rotate audit log", err)
			return
		}
	}
	if a.needsNewline {
		line = append([]byte{'\n'}, line...)
	}
	n, err := a.file.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err != nil {
		// Recheck the real size and final byte before the next event.
		_ = a.closeFileLocked()
		a.reportErrorLocked("write audit log", err)
		return
	}
	a.size += int64(n)
	a.needsNewline = false
}

func (a *AuditLogger) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.enabled = false
	return a.closeFileLocked()
}

func (a *AuditLogger) closeFileLocked() error {
	if a.file == nil {
		return nil
	}
	err := a.file.Close()
	a.file = nil
	a.size = 0
	a.needsNewline = false
	return err
}

func (a *AuditLogger) ensureOpenLocked() error {
	if a.file != nil {
		return nil
	}
	if err := os.MkdirAll(a.dir, 0700); err != nil {
		return err
	}
	f, err := openProtectedAuditFile(a.Path())
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	// A complete unterminated line and an interrupted write both need a
	// separator. Inspect only the final byte and preserve all prior contents.
	if info.Size() != 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err != nil {
			_ = f.Close()
			return err
		}
		a.needsNewline = last[0] != '\n'
	}
	a.file = f
	a.size = info.Size()
	return nil
}

func (a *AuditLogger) rotateLocked() error {
	if err := a.closeFileLocked(); err != nil {
		return err
	}
	base := a.Path()
	if a.maxBackups == 0 {
		if err := os.Remove(base); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return a.ensureOpenLocked()
	}
	// os.Remove can delete an empty directory. Check the whole backup chain
	// before removing the oldest file or moving any existing backups.
	for i := 1; i <= a.maxBackups; i++ {
		info, err := os.Lstat(fmt.Sprintf("%s.%d", base, i))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("audit backup must be a regular file")
		}
	}
	oldest := fmt.Sprintf("%s.%d", base, a.maxBackups)
	if err := os.Remove(oldest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for i := a.maxBackups - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", base, i)
		dst := fmt.Sprintf("%s.%d", base, i+1)
		if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(base, fmt.Sprintf("%s.1", base)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return a.ensureOpenLocked()
}

func (a *AuditLogger) reportErrorLocked(op string, err error) {
	if a.errLogger == nil {
		return
	}
	now := time.Now()
	if !a.lastErrTime.IsZero() && now.Sub(a.lastErrTime) < auditErrorLogInterval {
		return
	}
	a.lastErrTime = now
	// Log only the generic operational error, never the audit event contents.
	a.errLogger.Warn("audit logging unavailable", "operation", op, "error", err)
}
