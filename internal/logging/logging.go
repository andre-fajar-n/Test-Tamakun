// Package logging configures the structured logger used across the
// email campaign sender.
package logging

import (
	"io"
	"log/slog"
	"os"
)

// Options configures logger construction.
type Options struct {
	// Level sets the minimum level that will be logged. Defaults to
	// slog.LevelInfo if left as the zero value.
	Level slog.Level
	// Writer is where log output is written. Defaults to os.Stdout.
	Writer io.Writer
	// AddSource, when true, includes the source file/line of each log call.
	AddSource bool
}

// New returns a *slog.Logger backed by a JSON handler, suitable as the
// application-wide logger. It is also set as the slog default logger.
func New(opts Options) *slog.Logger {
	w := opts.Writer
	if w == nil {
		w = os.Stdout
	}

	handler := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:     opts.Level,
		AddSource: opts.AddSource,
	})

	logger := slog.New(handler)
	slog.SetDefault(logger)
	return logger
}
