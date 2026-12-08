// Package config loads and validates CLI startup settings for scheduler.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
)

const (
	// DefaultJobsPath is the default path to the jobs YAML file.
	DefaultJobsPath = "configs/jobs.yml"
	// DefaultShutdownTimeout bounds how long shutdown waits for running jobs.
	DefaultShutdownTimeout = 30 * time.Second
	// DefaultWebPort is the loopback port of the web interface.
	DefaultWebPort = 8899
)

var (
	// ErrInvalidShutdownTimeout indicates a non-positive -shutdown-timeout flag.
	ErrInvalidShutdownTimeout = errors.New("usage: -shutdown-timeout must be greater than zero")
	// ErrInvalidLogLevel indicates an unsupported -log-level flag.
	ErrInvalidLogLevel = errors.New("usage: -log-level must be debug, info, warn or error")
	// ErrInvalidWebPort indicates a -web-port outside the port range.
	ErrInvalidWebPort = errors.New("usage: -web-port must be between 0 (off) and 65535")
)

// Config holds the validated startup settings of the application.
type Config struct {
	JobsPath        string
	ShutdownTimeout time.Duration
	LogLevel        slog.Level
	WebPort         int // 0 turns the web interface off
}

// Load parses CLI flags from args, writing usage messages to stderr.
func Load(args []string, stderr io.Writer) (Config, error) {
	fs := flag.NewFlagSet("scheduler", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jobsPath := fs.String("config", DefaultJobsPath, "path to the jobs YAML file")
	shutdownTimeout := fs.Duration("shutdown-timeout", DefaultShutdownTimeout, "how long to wait for running jobs on shutdown (must be > 0)")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn or error")
	webPort := fs.Int("web-port", DefaultWebPort, "port of the web interface on 127.0.0.1; 0 turns it off")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if *shutdownTimeout <= 0 {
		return Config{}, fmt.Errorf("%w, got %s", ErrInvalidShutdownTimeout, *shutdownTimeout)
	}
	if *webPort < 0 || *webPort > 65535 {
		return Config{}, fmt.Errorf("%w, got %d", ErrInvalidWebPort, *webPort)
	}
	level, err := parseLogLevel(*logLevel)
	if err != nil {
		return Config{}, err
	}
	return Config{
		JobsPath:        *jobsPath,
		ShutdownTimeout: *shutdownTimeout,
		LogLevel:        level,
		WebPort:         *webPort,
	}, nil
}

func parseLogLevel(name string) (slog.Level, error) {
	switch strings.ToLower(name) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("%w, got %q", ErrInvalidLogLevel, name)
}
