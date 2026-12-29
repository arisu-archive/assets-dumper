package logging_test

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/arisu-archive/assets-dumper/internal/logging"
)

func setDefaultLogger(t *testing.T, logger *slog.Logger) {
	t.Helper()
	prevDefault := slog.Default()
	prevLogWriter := log.Writer()
	prevLogFlags := log.Flags()
	prevLogPrefix := log.Prefix()
	t.Cleanup(func() {
		slog.SetDefault(prevDefault)
		log.SetOutput(prevLogWriter)
		log.SetFlags(prevLogFlags)
		log.SetPrefix(prevLogPrefix)
	})
	slog.SetDefault(logger)
}

func TestFromContextFallsBackToCurrentDefaultLogger(t *testing.T) {
	var firstBuf, secondBuf bytes.Buffer

	first := slog.New(slog.NewTextHandler(&firstBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	setDefaultLogger(t, first)
	assert.Same(t, first, logging.FromContext(context.Background()))
	//nolint:staticcheck // Explicitly verifying nil context fallback behavior.
	assert.Same(t, first, logging.FromContext(nil))

	second := slog.New(slog.NewTextHandler(&secondBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	setDefaultLogger(t, second)
	assert.Same(t, second, logging.FromContext(context.Background()))
}

func TestWithLoggerOverridesContextWithoutMutatingDefault(t *testing.T) {
	var defaultBuf, scopedBuf bytes.Buffer
	defaultLogger := slog.New(slog.NewTextHandler(&defaultBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	setDefaultLogger(t, defaultLogger)

	scopedLogger := slog.New(slog.NewTextHandler(&scopedBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := logging.WithLogger(context.Background(), scopedLogger)

	assert.Same(t, scopedLogger, logging.FromContext(ctx))
	assert.Same(t, defaultLogger, slog.Default())
	assert.Same(t, scopedLogger, logging.FromContext(logging.WithLogger(ctx, nil)))

	logging.FromContext(ctx).DebugContext(ctx, "scoped message")
	assert.Contains(t, scopedBuf.String(), "scoped message")
	assert.Empty(t, defaultBuf.String())
}
