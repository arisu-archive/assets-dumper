package downloader_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/pkg/downloader"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

type fakeSource struct {
	downloadFn func(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error)
}

func (*fakeSource) ListResources(_ context.Context, _ string) ([]resourceapi.Resource, error) {
	return nil, nil
}

func (f *fakeSource) DownloadResource(ctx context.Context, resourcePath string) (io.ReadCloser, int64, error) {
	return f.downloadFn(ctx, resourcePath)
}

type errorReader struct {
	prefix []byte
	err    error
}

func (r *errorReader) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		return n, nil
	}
	return 0, r.err
}

type fragmentedEOFReader struct {
	data []byte
	sent bool
}

func (r *fragmentedEOFReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, io.EOF
	}
	r.sent = true
	n := copy(p, r.data)
	return n, io.EOF
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func crc32Hex(s string) string {
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(s)))
}

func runBoundedDownload(
	t *testing.T,
	dl *downloader.Downloader,
	resources []resourceapi.Resource,
	dir string,
) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- dl.Download(context.Background(), resources, dir)
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Download did not complete within 2s")
		return nil
	}
}

func TestNewValidation(t *testing.T) {
	t.Parallel()

	src := &fakeSource{}

	d, err := downloader.New(nil, 2)
	assert.Nil(t, d)
	require.ErrorIs(t, err, downloader.ErrNilSource)

	for _, badConcurrency := range []int{0, -1, -100} {
		dl, concErr := downloader.New(src, badConcurrency)
		assert.Nil(t, dl)
		require.ErrorIs(t, concErr, downloader.ErrInvalidConcurrency, "concurrency=%d", badConcurrency)
	}

	_, err = downloader.New(src, 2, downloader.WithMaxRetries(-1))
	require.Error(t, err)

	_, err = downloader.New(src, 2, downloader.WithRetryBackoff(-time.Millisecond))
	require.Error(t, err)

	var zero downloader.Downloader
	require.ErrorIs(t, zero.Download(context.Background(), nil, t.TempDir()), downloader.ErrNilSource)
}

func TestWithMaxRetriesMaxIntDoesNotOverflow(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var calls atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			calls.Add(1)
			return io.NopCloser(strings.NewReader("expected")), 8, nil
		},
	}

	var events []downloader.FileEvent
	dl, err := downloader.New(
		src,
		2,
		downloader.WithMaxRetries(math.MaxInt),
		downloader.WithRetryBackoff(0),
		downloader.WithOnFile(func(ev downloader.FileEvent) { events = append(events, ev) }),
	)
	require.NoError(t, err)

	res := resourceapi.Resource{
		Path:          "asset.bin",
		Size:          8,
		Hash:          md5Hex("expected"),
		HashAlgorithm: resourceapi.HashAlgorithmMD5,
	}
	require.NoError(t, dl.Download(context.Background(), []resourceapi.Resource{res}, dir))
	assert.Equal(t, int32(1), calls.Load())
	require.Len(t, events, 1)
	assert.Equal(t, downloader.FileStatusDownloaded, events[0].Status)
	assert.Equal(t, 1, events[0].Attempts)

	got, readErr := os.ReadFile(filepath.Join(dir, "asset.bin"))
	require.NoError(t, readErr)
	assert.Equal(t, "expected", string(got))
}

func TestDownloadSuccessAndHooks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var calls atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			calls.Add(1)
			return io.NopCloser(strings.NewReader("test data")), 9, nil
		},
	}

	var mu sync.Mutex
	var fileEvents []downloader.FileEvent
	var progressDone int

	dl, err := downloader.New(
		src,
		3,
		downloader.WithRetryBackoff(0),
		downloader.WithOnFile(func(ev downloader.FileEvent) {
			mu.Lock()
			fileEvents = append(fileEvents, ev)
			mu.Unlock()
		}),
		downloader.WithOnProgress(func(ev downloader.ProgressEvent) {
			if ev.Done && ev.Err == nil {
				mu.Lock()
				progressDone++
				mu.Unlock()
			}
		}),
	)
	require.NoError(t, err)

	require.NoError(t, dl.Download(context.Background(), nil, dir))
	assert.Zero(t, calls.Load())

	files := []resourceapi.Resource{
		{Path: "file1.txt", Size: 9, Hash: md5Hex("test data"), HashAlgorithm: resourceapi.HashAlgorithmMD5},
		{
			Path:          "dir/file2.txt",
			Size:          9,
			Hash:          strings.ToUpper(crc32Hex("test data")),
			HashAlgorithm: resourceapi.HashAlgorithmCRC32,
		},
		{Path: "nohash.txt", Size: 9},
	}
	require.NoError(t, dl.Download(context.Background(), files, dir))

	assert.Equal(t, int32(3), calls.Load())
	assert.Len(t, fileEvents, 3)
	assert.Equal(t, 3, progressDone)
	for _, ev := range fileEvents {
		assert.Equal(t, downloader.FileStatusDownloaded, ev.Status)
		assert.Equal(t, int64(9), ev.Bytes)
		assert.Equal(t, 1, ev.Attempts)
		require.NoError(t, ev.Err)
	}

	for _, res := range files {
		data, readErr := os.ReadFile(filepath.Join(dir, res.Path))
		require.NoError(t, readErr)
		assert.Equal(t, "test data", string(data))
	}
}

type hashTestCase struct {
	name      string
	algo      resourceapi.HashAlgorithm
	goodHash  string
	body      string
	origBody  string
	wantMatch bool
}

func runHashCase(t *testing.T, tc hashTestCase) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "asset.bin")
	require.NoError(t, os.WriteFile(target, []byte(tc.origBody), 0o600))

	var attempts atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			attempts.Add(1)
			return io.NopCloser(strings.NewReader(tc.body)), int64(len(tc.body)), nil
		},
	}
	dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
	require.NoError(t, err)

	res := resourceapi.Resource{
		Path:          "asset.bin",
		Size:          int64(len(tc.body)),
		Hash:          tc.goodHash,
		HashAlgorithm: tc.algo,
	}
	err = dl.Download(context.Background(), []resourceapi.Resource{res}, dir)

	if tc.wantMatch {
		require.NoError(t, err)
		assert.Equal(t, int32(1), attempts.Load())
		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, tc.body, string(got))
	} else {
		require.ErrorIs(t, err, downloader.ErrHashMismatch)
		assert.Equal(t, int32(4), attempts.Load())
		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, tc.origBody, string(got))
	}

	entries, dirErr := os.ReadDir(dir)
	require.NoError(t, dirErr)
	require.Len(t, entries, 1)
	assert.Equal(t, "asset.bin", entries[0].Name())
}

func TestStreamingHashVerification(t *testing.T) {
	t.Parallel()

	cases := []hashTestCase{
		{
			name:      "MD5 rejects same-length corrupted bytes",
			algo:      resourceapi.HashAlgorithmMD5,
			goodHash:  md5Hex("expected"),
			body:      "expecteX",
			origBody:  "original",
			wantMatch: false,
		},
		{
			name:      "CRC32 rejects same-length corrupted bytes",
			algo:      resourceapi.HashAlgorithmCRC32,
			goodHash:  crc32Hex("expected"),
			body:      "expecteX",
			origBody:  "original",
			wantMatch: false,
		},
		{
			name:      "uppercase MD5 accepted case-insensitively",
			algo:      resourceapi.HashAlgorithmMD5,
			goodHash:  strings.ToUpper(md5Hex("expected")),
			body:      "expected",
			origBody:  "original",
			wantMatch: true,
		},
		{
			name:      "uppercase CRC32 accepted case-insensitively",
			algo:      resourceapi.HashAlgorithmCRC32,
			goodHash:  strings.ToUpper(crc32Hex("expected")),
			body:      "expected",
			origBody:  "original",
			wantMatch: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runHashCase(t, tc)
		})
	}
}

func TestNonEmptyHashWithEmptyAlgorithmFailsClosed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "asset.bin")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0o600))

	var calls atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			calls.Add(1)
			return io.NopCloser(strings.NewReader("corrupt!")), 8, nil
		},
	}

	var events []downloader.FileEvent
	dl, err := downloader.New(
		src,
		2,
		downloader.WithRetryBackoff(0),
		downloader.WithOnFile(func(ev downloader.FileEvent) { events = append(events, ev) }),
	)
	require.NoError(t, err)

	res := resourceapi.Resource{
		Path:          "asset.bin",
		Size:          8,
		Hash:          md5Hex("expected"),
		HashAlgorithm: resourceapi.HashAlgorithmNone,
	}
	err = dl.Download(context.Background(), []resourceapi.Resource{res}, dir)
	require.ErrorIs(t, err, resourceapi.ErrUnsupportedHashAlgorithm)
	assert.Zero(t, calls.Load())
	require.Len(t, events, 1)
	assert.Equal(t, downloader.FileStatusFailed, events[0].Status)
	assert.Equal(t, 1, events[0].Attempts)

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, "original", string(got))

	entries, dirErr := os.ReadDir(dir)
	require.NoError(t, dirErr)
	require.Len(t, entries, 1)
	assert.Equal(t, "asset.bin", entries[0].Name())
}

func TestRetryOnTransientErrors(t *testing.T) {
	t.Parallel()

	transientErrors := []error{
		&resourceapi.HTTPStatusError{StatusCode: http.StatusServiceUnavailable, Target: "a.bin"},
		&resourceapi.HTTPStatusError{StatusCode: http.StatusTooManyRequests, Target: "a.bin"},
		errors.New("connection reset by peer"),
	}

	for _, firstErr := range transientErrors {
		dir := t.TempDir()
		var attempts atomic.Int32
		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				if attempts.Add(1) == 1 {
					return nil, 0, firstErr
				}
				return io.NopCloser(strings.NewReader("recovered")), 9, nil
			},
		}

		var gotEvent downloader.FileEvent
		dl, err := downloader.New(
			src,
			2,
			downloader.WithRetryBackoff(0),
			downloader.WithOnFile(func(ev downloader.FileEvent) { gotEvent = ev }),
		)
		require.NoError(t, err)

		res := resourceapi.Resource{
			Path:          "a.bin",
			Size:          9,
			Hash:          md5Hex("recovered"),
			HashAlgorithm: resourceapi.HashAlgorithmMD5,
		}
		require.NoError(t, dl.Download(context.Background(), []resourceapi.Resource{res}, dir))
		assert.Equal(t, int32(2), attempts.Load())
		assert.Equal(t, downloader.FileStatusDownloaded, gotEvent.Status)
		assert.Equal(t, 2, gotEvent.Attempts)

		got, readErr := os.ReadFile(filepath.Join(dir, "a.bin"))
		require.NoError(t, readErr)
		assert.Equal(t, "recovered", string(got))
	}
}

func TestRetryMidStreamDrop(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var attempts atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			if attempts.Add(1) == 1 {
				return io.NopCloser(&errorReader{
					prefix: []byte("partial"),
					err:    errors.New("reset"),
				}), 9, nil
			}
			return io.NopCloser(strings.NewReader("full-body")), 9, nil
		},
	}

	dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
	require.NoError(t, err)

	res := resourceapi.Resource{
		Path:          "stream.bin",
		Size:          9,
		Hash:          md5Hex("full-body"),
		HashAlgorithm: resourceapi.HashAlgorithmMD5,
	}
	require.NoError(t, dl.Download(context.Background(), []resourceapi.Resource{res}, dir))
	assert.Equal(t, int32(2), attempts.Load())

	entries, dirErr := os.ReadDir(dir)
	require.NoError(t, dirErr)
	require.Len(t, entries, 1)
	assert.Equal(t, "stream.bin", entries[0].Name())
}

func TestTerminalSourceFailures(t *testing.T) {
	t.Parallel()

	t.Run("terminal source error on absent target leaves directory empty", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		srcErr := errors.New("download error")
		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return nil, 0, srcErr
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "file1.txt"}}, dir)
		require.ErrorIs(t, err, srcErr)
		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		assert.Empty(t, entries)
	})

	t.Run("terminal source error preserves existing target and leaves no temp files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "existing.txt")
		require.NoError(t, os.WriteFile(target, []byte("keep-original"), 0o600))

		srcErr := errors.New("upstream unavailable")
		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return nil, 0, srcErr
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "existing.txt"}}, dir)
		require.ErrorIs(t, err, srcErr)

		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, "keep-original", string(got))

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		require.Len(t, entries, 1)
		assert.Equal(t, "existing.txt", entries[0].Name())
	})
}

func TestTerminalStreamReadFailures(t *testing.T) {
	t.Parallel()

	t.Run("immediate zero-byte reader error leaves no target or temp file behind", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		readErr := errors.New("immediate read failure")
		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return io.NopCloser(&errorReader{err: readErr}), 9, nil
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "zero.bin"}}, dir)
		require.ErrorIs(t, err, readErr)

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		assert.Empty(t, entries)
	})

	t.Run("terminal partial stream read error on absent target leaves no target or temp file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		readErr := errors.New("stream broken")
		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return io.NopCloser(&errorReader{prefix: []byte("partial"), err: readErr}), 100, nil
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "absent.bin"}}, dir)
		require.ErrorIs(t, err, readErr)

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		assert.Empty(t, entries)
	})

	t.Run("terminal partial stream read error preserves existing target and leaves no temp file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "existing.txt")
		require.NoError(t, os.WriteFile(target, []byte("original-content"), 0o600))

		resetErr := errors.New("connection reset")
		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return io.NopCloser(&errorReader{prefix: []byte("partial-bytes"), err: resetErr}), 100, nil
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "existing.txt"}}, dir)
		require.ErrorIs(t, err, resetErr)

		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, "original-content", string(got))

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		require.Len(t, entries, 1)
		assert.Equal(t, "existing.txt", entries[0].Name())
	})
}

func TestNoRetryOn403And404(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		dir := t.TempDir()
		var attempts atomic.Int32
		src := &fakeSource{
			downloadFn: func(_ context.Context, p string) (io.ReadCloser, int64, error) {
				attempts.Add(1)
				return nil, 0, &resourceapi.HTTPStatusError{StatusCode: status, Target: p}
			},
		}

		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "missing.zip"}}, dir)
		require.ErrorIs(t, err, resourceapi.ErrResourceNotFound)
		assert.Equal(t, int32(1), attempts.Load(), "status=%d must not retry", status)

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		assert.Empty(t, entries)
	}
}

func TestNoRetryOnContextCancel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "existing.bin")
	require.NoError(t, os.WriteFile(target, []byte("keep-me"), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			attempts.Add(1)
			cancel()
			return io.NopCloser(&errorReader{prefix: []byte("half"), err: context.Canceled}), 100, nil
		},
	}

	dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
	require.NoError(t, err)

	err = dl.Download(ctx, []resourceapi.Resource{{Path: "existing.bin"}}, dir)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), attempts.Load())

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, "keep-me", string(got))

	entries, dirErr := os.ReadDir(dir)
	require.NoError(t, dirErr)
	require.Len(t, entries, 1)
	assert.Equal(t, "existing.bin", entries[0].Name())
}

func TestCancelInsideOnProgressAbortsCommit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "asset.bin")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0o600))

	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			attempts.Add(1)
			return io.NopCloser(&fragmentedEOFReader{data: []byte("expected")}), 8, nil
		},
	}

	var mu sync.Mutex
	var fileEvents []downloader.FileEvent
	dl, err := downloader.New(
		src,
		2,
		downloader.WithRetryBackoff(0),
		downloader.WithOnProgress(func(ev downloader.ProgressEvent) {
			if ev.Written == 8 && !ev.Done {
				cancel()
			}
		}),
		downloader.WithOnFile(func(ev downloader.FileEvent) {
			mu.Lock()
			fileEvents = append(fileEvents, ev)
			mu.Unlock()
		}),
	)
	require.NoError(t, err)

	res := resourceapi.Resource{
		Path:          "asset.bin",
		Size:          8,
		Hash:          md5Hex("expected"),
		HashAlgorithm: resourceapi.HashAlgorithmMD5,
	}
	err = dl.Download(ctx, []resourceapi.Resource{res}, dir)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), attempts.Load())
	require.Len(t, fileEvents, 1)
	assert.Equal(t, downloader.FileStatusFailed, fileEvents[0].Status)
	require.ErrorIs(t, fileEvents[0].Err, context.Canceled)

	got, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, "original", string(got))

	entries, dirErr := os.ReadDir(dir)
	require.NoError(t, dirErr)
	require.Len(t, entries, 1)
	assert.Equal(t, "asset.bin", entries[0].Name())
}

func TestShortCleanEOFAndUnknownLengthBounded(t *testing.T) {
	t.Parallel()

	t.Run("short clean EOF completes quickly, preserves target, leaves no temp files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "archive.zip")
		require.NoError(t, os.WriteFile(target, []byte("original"), 0o600))

		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return io.NopCloser(strings.NewReader("abc")), 8, nil
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithMaxRetries(0))
		require.NoError(t, err)

		err = runBoundedDownload(t, dl, []resourceapi.Resource{{Path: "archive.zip"}}, dir)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)

		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, "original", string(got))

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		require.Len(t, entries, 1)
		assert.Equal(t, "archive.zip", entries[0].Name())
	})

	t.Run("unknown ContentLength replaces target atomically and leaves no temp files", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "unknown.bin")
		require.NoError(t, os.WriteFile(target, []byte("original"), 0o600))

		src := &fakeSource{
			downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
				return io.NopCloser(&fragmentedEOFReader{data: []byte("abc")}), -1, nil
			},
		}
		dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
		require.NoError(t, err)

		err = runBoundedDownload(t, dl, []resourceapi.Resource{{Path: "unknown.bin"}}, dir)
		require.NoError(t, err)

		got, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, "abc", string(got))

		entries, dirErr := os.ReadDir(dir)
		require.NoError(t, dirErr)
		require.Len(t, entries, 1)
		assert.Equal(t, "unknown.bin", entries[0].Name())
	})
}

func TestZeroAndLargeFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	largeData := strings.Repeat("A", 100_000)

	src := &fakeSource{
		downloadFn: func(_ context.Context, p string) (io.ReadCloser, int64, error) {
			switch p {
			case "empty.txt":
				return io.NopCloser(strings.NewReader("")), 0, nil
			case "large.txt":
				return io.NopCloser(strings.NewReader(largeData)), int64(len(largeData)), nil
			default:
				return nil, 0, resourceapi.ErrResourceNotFound
			}
		},
	}
	dl, err := downloader.New(src, 3, downloader.WithRetryBackoff(0))
	require.NoError(t, err)

	resources := []resourceapi.Resource{
		{Path: "empty.txt"},
		{
			Path:          "large.txt",
			Size:          int64(len(largeData)),
			Hash:          md5Hex(largeData),
			HashAlgorithm: resourceapi.HashAlgorithmMD5,
		},
	}
	require.NoError(t, dl.Download(context.Background(), resources, dir))

	infoEmpty, err := os.Stat(filepath.Join(dir, "empty.txt"))
	require.NoError(t, err)
	assert.Zero(t, infoEmpty.Size())

	infoLarge, err := os.Stat(filepath.Join(dir, "large.txt"))
	require.NoError(t, err)
	assert.Equal(t, int64(len(largeData)), infoLarge.Size())
}

func TestFilesystemPathAndCaseCollisionErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "is-dir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "blocked-dir"), []byte("x"), 0o600))

	var calls atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			calls.Add(1)
			return io.NopCloser(strings.NewReader("data")), 4, nil
		},
	}
	dl, err := downloader.New(src, 2, downloader.WithRetryBackoff(0))
	require.NoError(t, err)

	// Case-insensitive destination collision fails preflight with zero downloads or writes.
	collisionDir := t.TempDir()
	err = dl.Download(context.Background(), []resourceapi.Resource{
		{Path: "packs/Pack1.zip"},
		{Path: "packs/pack1.zip"},
	}, collisionDir)
	require.ErrorIs(t, err, atomicfile.ErrDestinationCollision)
	assert.Zero(t, calls.Load())
	colEntries, dirErr := os.ReadDir(collisionDir)
	require.NoError(t, dirErr)
	assert.Empty(t, colEntries)

	err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "../escape.txt"}}, dir)
	require.ErrorIs(t, err, atomicfile.ErrUnsafePath)
	assert.Zero(t, calls.Load())

	err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "is-dir"}}, dir)
	require.ErrorIs(t, err, atomicfile.ErrTargetIsDirectory)
	assert.Equal(t, int32(1), calls.Load())

	err = dl.Download(context.Background(), []resourceapi.Resource{{Path: "blocked-dir/file.txt"}}, dir)
	require.Error(t, err)
	assert.Equal(t, int32(2), calls.Load())
}

func TestWithSkipCached(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cached.bin"), []byte("good-bytes"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stale.bin"), []byte("old-bytes!"), 0o600))

	var downloaded []string
	var mu sync.Mutex
	src := &fakeSource{
		downloadFn: func(_ context.Context, p string) (io.ReadCloser, int64, error) {
			mu.Lock()
			downloaded = append(downloaded, p)
			mu.Unlock()
			return io.NopCloser(strings.NewReader("new-bytes!")), 10, nil
		},
	}

	var statuses sync.Map
	dl, err := downloader.New(
		src,
		2,
		downloader.WithSkipCached(true),
		downloader.WithRetryBackoff(0),
		downloader.WithOnFile(func(ev downloader.FileEvent) {
			statuses.Store(ev.Resource.Path, ev.Status)
		}),
	)
	require.NoError(t, err)

	resources := []resourceapi.Resource{
		{
			Path:          "cached.bin",
			Size:          10,
			Hash:          md5Hex("good-bytes"),
			HashAlgorithm: resourceapi.HashAlgorithmMD5,
		},
		{
			Path:          "stale.bin",
			Size:          10,
			Hash:          md5Hex("new-bytes!"),
			HashAlgorithm: resourceapi.HashAlgorithmMD5,
		},
	}
	require.NoError(t, dl.Download(context.Background(), resources, dir))
	assert.Equal(t, []string{"stale.bin"}, downloaded)

	v1, ok := statuses.Load("cached.bin")
	require.True(t, ok)
	assert.Equal(t, downloader.FileStatusSkipped, v1)
	v2, ok := statuses.Load("stale.bin")
	require.True(t, ok)
	assert.Equal(t, downloader.FileStatusDownloaded, v2)
}

func TestMaxConcurrencyLimit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	resources := make([]resourceapi.Resource, 20)
	for i := range 20 {
		resources[i] = resourceapi.Resource{Path: fmt.Sprintf("file%d.txt", i)}
	}

	var active atomic.Int32
	var peak atomic.Int32
	src := &fakeSource{
		downloadFn: func(_ context.Context, _ string) (io.ReadCloser, int64, error) {
			cur := active.Add(1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			active.Add(-1)
			return io.NopCloser(strings.NewReader("ok")), 2, nil
		},
	}

	dl, err := downloader.New(src, 5, downloader.WithRetryBackoff(0))
	require.NoError(t, err)

	require.NoError(t, dl.Download(context.Background(), resources, dir))
	assert.LessOrEqual(t, peak.Load(), int32(5))
}
