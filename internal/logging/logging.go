// Package logging sets up DeBrowser's structured logging: three
// categorized JSON Lines streams under data/logs/ — run, operation
// and error — each with its own day retention and a shared total
// capacity policy (see system.go and capacity.go); run records are
// mirrored to stderr for development. Log files never contain
// browser cookies, credentials or proxy subscription URLs.
package logging

import "log/slog"

// ParseLevel converts a config log level string into a slog.Level.
// Unknown values fall back to info level.
func ParseLevel(value string) slog.Level {
	switch value {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
