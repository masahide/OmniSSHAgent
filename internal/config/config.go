package config

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const (
	ApplicationName       = "OmniSSHAgent"
	SchemaVersion         = 1
	BackendWindowsOpenSSH = "windows-openssh"
	BackendEmbedded       = "embedded"
	DefaultBackendPipe    = "openssh-ssh-agent"
	DefaultConnectTimeout = 5 * time.Second
	DefaultConfirmTimeout = 60 * time.Second
	MaxConfirmTimeout     = 10 * time.Minute
)

type Config struct {
	Version    int             `toml:"version"`
	Backend    BackendConfig   `toml:"backend"`
	Interfaces InterfaceConfig `toml:"interfaces"`
	Tray       TrayConfig      `toml:"tray"`
	Logging    LoggingConfig   `toml:"logging"`
}

type BackendConfig struct {
	Type            string `toml:"type"`
	Pipe            string `toml:"pipe"`
	ConnectTimeout  string `toml:"connect_timeout"`
	AlwaysConfirm   bool   `toml:"always_confirm,omitempty"`
	ConfirmTimeout  string `toml:"confirm_timeout,omitempty"`
	DefaultLifetime string `toml:"default_lifetime,omitempty"`
	AuditLog        bool   `toml:"audit_log,omitempty"`
}

type InterfaceConfig struct {
	Pageant PageantConfig `toml:"pageant"`
	Cygwin  CygwinConfig  `toml:"cygwin"`
}

type PageantConfig struct {
	Enabled bool `toml:"enabled"`
}

type CygwinConfig struct {
	Enabled    bool   `toml:"enabled"`
	SocketPath string `toml:"socket_path"`
}

type TrayConfig struct {
	ShowSignNotifications bool `toml:"show_sign_notifications"`
}

type LoggingConfig struct {
	Level string `toml:"level"`
}

type RuntimeConfig struct {
	ConfigPath            string
	LogDirectory          string
	BackendType           string
	BackendPipePath       string
	ConnectTimeout        time.Duration
	AlwaysConfirm         bool
	ConfirmTimeout        time.Duration
	DefaultLifetime       time.Duration
	AuditLog              bool
	CygwinPath            string
	PageantEnabled        bool
	CygwinEnabled         bool
	ShowSignNotifications bool
	LogLevel              slog.Level
}

func Default() Config {
	return Config{
		Version: SchemaVersion,
		Backend: BackendConfig{
			Type:           BackendWindowsOpenSSH,
			Pipe:           DefaultBackendPipe,
			ConnectTimeout: DefaultConnectTimeout.String(),
		},
		Interfaces: InterfaceConfig{
			Pageant: PageantConfig{Enabled: true},
			Cygwin:  CygwinConfig{Enabled: true},
		},
		Tray:    TrayConfig{ShowSignNotifications: false},
		Logging: LoggingConfig{Level: "info"},
	}
}

func Decode(r io.Reader) (Config, error) {
	var cfg Config
	decoder := toml.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode configuration: %w", err)
	}
	return cfg, nil
}

func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open configuration: %w", err)
	}
	defer f.Close()
	return Decode(f)
}

// EffectiveConfirmTimeout resolves the embedded agent's confirmation timeout
// independently of other settings. An empty value selects the default.
func (b BackendConfig) EffectiveConfirmTimeout() (time.Duration, error) {
	raw := strings.TrimSpace(b.ConfirmTimeout)
	if raw == "" {
		return DefaultConfirmTimeout, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout <= 0 || timeout > MaxConfirmTimeout {
		return 0, fmt.Errorf("backend.confirm_timeout must be a positive duration up to %s", MaxConfirmTimeout)
	}
	return timeout, nil
}

// EffectiveDefaultLifetime resolves the embedded key lifetime. An empty
// value means that there is no default expiration.
func (b BackendConfig) EffectiveDefaultLifetime() (time.Duration, error) {
	raw := strings.TrimSpace(b.DefaultLifetime)
	if raw == "" {
		return 0, nil
	}
	lifetime, err := time.ParseDuration(raw)
	if err != nil || lifetime <= 0 {
		return 0, fmt.Errorf("backend.default_lifetime must be a positive duration")
	}
	return lifetime, nil
}

func Validate(cfg Config, configPath, logDirectory, userProfile string) (RuntimeConfig, error) {
	if cfg.Version != SchemaVersion {
		return RuntimeConfig{}, fmt.Errorf("unsupported version %d", cfg.Version)
	}
	var pipe string
	timeout := DefaultConnectTimeout
	confirmTimeout := DefaultConfirmTimeout
	var defaultLifetime time.Duration
	switch cfg.Backend.Type {
	case BackendWindowsOpenSSH:
		pipe = strings.TrimSpace(cfg.Backend.Pipe)
		if pipe == "" {
			return RuntimeConfig{}, fmt.Errorf("backend.pipe must not be empty")
		}
		if !strings.HasPrefix(strings.ToLower(pipe), `\\.\pipe\`) {
			if strings.ContainsAny(pipe, `\/`) {
				return RuntimeConfig{}, fmt.Errorf("backend.pipe must be a pipe name or \\\\.\\pipe\\ path")
			}
			pipe = `\\.\pipe\` + pipe
		}
		parsed, err := time.ParseDuration(cfg.Backend.ConnectTimeout)
		if err != nil || parsed <= 0 {
			return RuntimeConfig{}, fmt.Errorf("backend.connect_timeout must be a positive duration")
		}
		timeout = parsed
	case BackendEmbedded:
		// The embedded backend always exposes the standard OpenSSH pipe and
		// does not make outbound backend connections. External pipe fields are
		// intentionally ignored so users can switch modes without erasing them.
		var err error
		confirmTimeout, err = cfg.Backend.EffectiveConfirmTimeout()
		if err != nil {
			return RuntimeConfig{}, err
		}
		defaultLifetime, err = cfg.Backend.EffectiveDefaultLifetime()
		if err != nil {
			return RuntimeConfig{}, err
		}
	case "":
		fallthrough
	default:
		return RuntimeConfig{}, fmt.Errorf("unsupported backend.type %q", cfg.Backend.Type)
	}
	cygwinPath := cfg.Interfaces.Cygwin.SocketPath
	if cygwinPath == "" {
		if userProfile == "" {
			return RuntimeConfig{}, fmt.Errorf("USERPROFILE is unavailable")
		}
		cygwinPath = filepath.Join(userProfile, ".ssh", "omnisshagent-cygwin.sock")
	} else if !filepath.IsAbs(cygwinPath) {
		return RuntimeConfig{}, fmt.Errorf("interfaces.cygwin.socket_path must be absolute")
	}
	var level slog.Level
	switch strings.ToLower(cfg.Logging.Level) {
	case "debug":
		level = slog.LevelDebug
	case "info":
		level = slog.LevelInfo
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return RuntimeConfig{}, fmt.Errorf("logging.level must be debug, info, warn, or error")
	}
	return RuntimeConfig{
		ConfigPath:            configPath,
		LogDirectory:          logDirectory,
		BackendType:           cfg.Backend.Type,
		BackendPipePath:       pipe,
		ConnectTimeout:        timeout,
		AlwaysConfirm:         cfg.Backend.AlwaysConfirm,
		ConfirmTimeout:        confirmTimeout,
		DefaultLifetime:       defaultLifetime,
		AuditLog:              cfg.Backend.Type == BackendEmbedded && cfg.Backend.AuditLog,
		CygwinPath:            filepath.Clean(cygwinPath),
		PageantEnabled:        cfg.Interfaces.Pageant.Enabled,
		CygwinEnabled:         cfg.Interfaces.Cygwin.Enabled,
		ShowSignNotifications: cfg.Tray.ShowSignNotifications,
		LogLevel:              level,
	}, nil
}
