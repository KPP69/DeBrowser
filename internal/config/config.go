// Package config resolves the runtime configuration: the portable
// directory layout (see internal/paths) plus process-level options.
//
// DeBrowser is portable-first. The application root is the directory
// containing the executable; data is never placed in %APPDATA% or
// %LOCALAPPDATA%. Two environment overrides exist for development and
// automated tests only:
//
//	DEBROWSER_APP_ROOT  use this directory as the application root
//	DEBROWSER_LOG_LEVEL debug|info|warn|error (default info)
package config

import (
	"fmt"
	"strings"

	"github.com/KPP69/DeBrowser/internal/paths"
)

// EnvAppRoot overrides the executable directory (development/tests).
const EnvAppRoot = "DEBROWSER_APP_ROOT"

// Config is the resolved startup configuration.
type Config struct {
	Layout   paths.Layout
	LogLevel string
}

// Parse resolves and validates startup configuration without touching the
// filesystem. Callers that participate in single-instance locking should call
// Parse, acquire the lock, and only then call cfg.Layout.Ensure().
func Parse(getenv func(string) string) (Config, error) {
	logLevel := "info"
	if lv := strings.ToLower(strings.TrimSpace(getenv("DEBROWSER_LOG_LEVEL"))); lv != "" {
		switch lv {
		case "debug", "info", "warn", "error":
			logLevel = lv
		default:
			return Config{}, fmt.Errorf("invalid DEBROWSER_LOG_LEVEL %q", lv)
		}
	}
	root := strings.TrimSpace(getenv(EnvAppRoot))
	if root == "" {
		exeDir, err := paths.ExecutableDir()
		if err != nil {
			return Config{}, err
		}
		root = exeDir
	}
	layout, err := paths.Resolve(root)
	if err != nil {
		return Config{}, err
	}
	return Config{Layout: layout, LogLevel: logLevel}, nil
}

// Load parses and validates configuration and then ensures the portable
// directory layout exists and is writable. Validation always completes before
// any filesystem writes occur.
func Load(getenv func(string) string) (Config, error) {
	cfg, err := Parse(getenv)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Layout.Ensure(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}
