package logging

import (
	"context"
	"log/slog"
)

type loggerContextKey struct{}

// WithLogger returns a child context carrying logger.
// If ctx is nil, context.Background() is used.
// If logger is nil, ctx is returned unchanged.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerContextKey{}, logger)
}

// FromContext returns the *slog.Logger attached to ctx via WithLogger,
// or slog.Default() when ctx is nil or carries no logger.
func FromContext(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if logger, ok := ctx.Value(loggerContextKey{}).(*slog.Logger); ok && logger != nil {
			return logger
		}
	}
	return slog.Default()
}
