package cli

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbauerster/mpb/v8"

	"github.com/arisu-archive/assets-dumper/pkg/downloader"
)

func newTestAppWithLogBuf() (*app, *bytes.Buffer) {
	var logBuf bytes.Buffer
	return &app{
		logger: newStderrLogger(&logBuf, true),
	}, &logBuf
}

func TestRunTimedSuccessAndFastCompletion(t *testing.T) {
	t.Parallel()

	instance, logBuf := newTestAppWithLogBuf()
	testCmd := &cobra.Command{Use: "test"}

	wrapped := instance.runTimed("fast-command", func(*cobra.Command, []string) error {
		return nil
	})
	require.NoError(t, wrapped(testCmd, []string{}))
	assert.Contains(t, logBuf.String(), `msg="fast-command completed after`)
}

func TestRunTimedOrdinaryErrorAndNilCommand(t *testing.T) {
	t.Parallel()

	t.Run("ordinary error preserves timing format and wrapped cause", func(t *testing.T) {
		t.Parallel()
		instance, _ := newTestAppWithLogBuf()
		expectedErr := errors.New("test error")
		wrapped := instance.runTimed("test-command", func(*cobra.Command, []string) error {
			return expectedErr
		})

		err := wrapped(&cobra.Command{Use: "test"}, []string{})
		require.ErrorIs(t, err, expectedErr)
		assert.Contains(t, err.Error(), "test-command failed after")
		assert.Contains(t, err.Error(), "test error")
	})

	t.Run("nil command is handled gracefully on error and success", func(t *testing.T) {
		t.Parallel()
		instance, logBuf := newTestAppWithLogBuf()
		expectedErr := errors.New("nil-cmd error")
		wrappedErr := instance.runTimed("test-command", func(*cobra.Command, []string) error {
			return expectedErr
		})
		err := wrappedErr(nil, []string{})
		require.ErrorIs(t, err, expectedErr)
		assert.Contains(t, err.Error(), "test-command failed after")

		wrappedOK := instance.runTimed("nil-ok-command", func(*cobra.Command, []string) error {
			return nil
		})
		require.NoError(t, wrappedOK(nil, []string{}))
		assert.Contains(t, logBuf.String(), `msg="nil-ok-command completed after`)
	})
}

func TestRunTimedDelayedExecutionPanicAndArgsForwarding(t *testing.T) {
	t.Parallel()

	t.Run("records delayed execution duration", func(t *testing.T) {
		t.Parallel()
		instance, logBuf := newTestAppWithLogBuf()
		sleepDuration := 100 * time.Millisecond
		start := time.Now()

		wrapped := instance.runTimed("slow-command", func(*cobra.Command, []string) error {
			time.Sleep(sleepDuration)
			return nil
		})
		require.NoError(t, wrapped(&cobra.Command{Use: "test"}, []string{}))
		assert.GreaterOrEqual(t, time.Since(start), sleepDuration)
		assert.Contains(t, logBuf.String(), `msg="slow-command completed after`)
	})

	t.Run("recovers panics into timed error", func(t *testing.T) {
		t.Parallel()
		instance, _ := newTestAppWithLogBuf()
		wrapped := instance.runTimed("panic-command", func(*cobra.Command, []string) error {
			panic("unexpected panic")
		})
		err := wrapped(&cobra.Command{Use: "test"}, []string{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "panic-command failed after")
		assert.Contains(t, err.Error(), "unexpected panic")
	})

	t.Run("forwards non-empty args verbatim", func(t *testing.T) {
		t.Parallel()
		instance, logBuf := newTestAppWithLogBuf()
		var capturedArgs []string
		wrapped := instance.runTimed("arg-command", func(_ *cobra.Command, args []string) error {
			capturedArgs = args
			return nil
		})

		expectedArgs := []string{"arg1", "arg2"}
		require.NoError(t, wrapped(&cobra.Command{Use: "test"}, expectedArgs))
		assert.Equal(t, expectedArgs, capturedArgs)
		assert.Contains(t, logBuf.String(), `msg="arg-command completed after`)
	})
}

func TestProgressTrackerNeverMarksFailedChecksumCompleted(t *testing.T) {
	t.Parallel()

	t.Run("failed checksum attempt aborts without rendering Completed", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		tracker := newProgressTrackerWithOptions(
			&stderr,
			mpb.WithAutoRefresh(),
			mpb.WithRefreshRate(5*time.Millisecond),
		)

		tracker.onProgress(downloader.ProgressEvent{Path: "bad.bin", Written: 0, Total: 4})
		tracker.onProgress(downloader.ProgressEvent{Path: "bad.bin", Written: 4, Total: 4})
		time.Sleep(25 * time.Millisecond)
		tracker.onProgress(downloader.ProgressEvent{
			Path:    "bad.bin",
			Written: 4,
			Total:   4,
			Done:    true,
			Err:     downloader.ErrHashMismatch,
		})
		tracker.close(true)

		assert.NotContains(t, stderr.String(), "Completed: bad.bin")
	})

	t.Run("failed unknown-size checksum attempt aborts without rendering Completed", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		tracker := newProgressTrackerWithOptions(
			&stderr,
			mpb.WithAutoRefresh(),
			mpb.WithRefreshRate(5*time.Millisecond),
		)

		tracker.onProgress(downloader.ProgressEvent{Path: "unknown.bin", Written: 0, Total: -1})
		tracker.onProgress(downloader.ProgressEvent{Path: "unknown.bin", Written: 4, Total: -1})
		time.Sleep(25 * time.Millisecond)
		tracker.onProgress(downloader.ProgressEvent{
			Path:    "unknown.bin",
			Written: 4,
			Total:   -1,
			Done:    true,
			Err:     downloader.ErrHashMismatch,
		})
		tracker.close(true)

		assert.NotContains(t, stderr.String(), "Completed: unknown.bin")
	})

	t.Run("successful verified download renders Completed", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		tracker := newProgressTrackerWithOptions(
			&stderr,
			mpb.WithAutoRefresh(),
			mpb.WithRefreshRate(5*time.Millisecond),
		)

		tracker.onProgress(downloader.ProgressEvent{Path: "good.bin", Written: 0, Total: 4})
		tracker.onProgress(downloader.ProgressEvent{Path: "good.bin", Written: 4, Total: 4})
		tracker.onProgress(downloader.ProgressEvent{Path: "good.bin", Written: 4, Total: 4, Done: true})
		tracker.close(false)

		assert.Contains(t, stderr.String(), "Completed: good.bin")
	})
}

func TestProgressTrackerUnknownSizeBehavior(t *testing.T) {
	t.Parallel()

	t.Run("unknown-size download shows received bytes without fabricated total", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		tracker := newProgressTrackerWithOptions(
			&stderr,
			mpb.WithAutoRefresh(),
			mpb.WithRefreshRate(5*time.Millisecond),
		)

		tracker.onProgress(downloader.ProgressEvent{Path: "stream.bin", Written: 64, Total: -1})
		time.Sleep(25 * time.Millisecond)
		tracker.onProgress(downloader.ProgressEvent{Path: "stream.bin", Written: 512, Total: -1, Done: true})
		tracker.close(false)

		rendered := stderr.String()
		assert.Contains(t, rendered, "64.00 b")
		assert.NotContains(t, rendered, "65.00 b")
		assert.Contains(t, rendered, "Completed: stream.bin")
		assert.Contains(t, rendered, "512.00 b / 512.00 b")
	})

	t.Run("failed unknown-size at zero bytes aborts without rendering Completed", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		tracker := newProgressTrackerWithOptions(
			&stderr,
			mpb.WithAutoRefresh(),
			mpb.WithRefreshRate(5*time.Millisecond),
		)

		tracker.onProgress(downloader.ProgressEvent{Path: "zero.bin", Written: 0, Total: -1})
		time.Sleep(15 * time.Millisecond)
		tracker.onProgress(downloader.ProgressEvent{
			Path:    "zero.bin",
			Written: 0,
			Total:   -1,
			Done:    true,
			Err:     errors.New("connection reset"),
		})
		tracker.close(true)

		assert.NotContains(t, stderr.String(), "Completed: zero.bin")
	})
}
