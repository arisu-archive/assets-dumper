package downloader

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/arisu-archive/assets-dumper/internal/atomicfile"
	"github.com/arisu-archive/assets-dumper/internal/logging"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

const (
	// DefaultMaxRetries is the default number of retry attempts after an initial transient failure.
	DefaultMaxRetries = 3
	// DefaultRetryBackoff is the initial backoff delay before the first retry.
	DefaultRetryBackoff = 200 * time.Millisecond

	maxRetryBackoff = 5 * time.Second
	copyBufferSize  = 32 * 1024
)

var (
	// ErrNilSource indicates a nil resourceapi.ResourceSource was supplied.
	ErrNilSource = errors.New("resource source must not be nil")
	// ErrInvalidConcurrency indicates a non-positive concurrency limit.
	ErrInvalidConcurrency = errors.New("max concurrency must be greater than zero")
	// ErrHashMismatch indicates the downloaded content did not match the manifest hash.
	ErrHashMismatch = errors.New("downloaded file hash mismatch")
	// ErrSizeMismatch indicates the downloaded byte count did not match expected size.
	ErrSizeMismatch = errors.New("downloaded file size mismatch")
)

// FileStatus describes the outcome of processing a single resource.
type FileStatus string

const (
	// FileStatusDownloaded indicates the file was downloaded, verified, and atomically committed.
	FileStatusDownloaded FileStatus = "downloaded"
	// FileStatusSkipped indicates an existing local file already matched the manifest hash.
	FileStatusSkipped FileStatus = "skipped"
	// FileStatusFailed indicates downloading or verifying the file failed.
	FileStatusFailed FileStatus = "failed"
)

// FileEvent reports the final outcome for a single resource.
type FileEvent struct {
	Resource resourceapi.Resource
	Status   FileStatus
	Bytes    int64
	Attempts int
	Err      error
}

// ProgressEvent reports streaming download progress for a single resource.
// Total is -1 when neither the HTTP response nor manifest declares a positive size.
type ProgressEvent struct {
	Path    string
	Written int64
	Total   int64
	Done    bool
	Err     error
}

// Option configures a Downloader instance.
type Option func(*Downloader) error

// WithMaxRetries sets the maximum number of retry attempts for transient failures.
// A value of 0 disables retries (1 total attempt). Negative values are rejected.
func WithMaxRetries(n int) Option {
	return func(d *Downloader) error {
		if n < 0 {
			return fmt.Errorf("max retries must be non-negative: %d", n)
		}
		d.maxRetries = n
		return nil
	}
}

// WithRetryBackoff sets the base exponential backoff delay between retries.
// A value of 0 retries immediately without sleeping. Negative values are rejected.
func WithRetryBackoff(base time.Duration) Option {
	return func(d *Downloader) error {
		if base < 0 {
			return fmt.Errorf("retry backoff must be non-negative: %s", base)
		}
		d.retryBackoff = base
		return nil
	}
}

// WithOnFile registers a callback invoked once per processed resource.
// Because downloads execute concurrently, fn must be safe for concurrent invocation.
func WithOnFile(fn func(FileEvent)) Option {
	return func(d *Downloader) error {
		d.onFile = fn
		return nil
	}
}

// WithOnProgress registers a callback invoked as bytes stream for each attempt.
// Because downloads execute concurrently, fn must be safe for concurrent invocation.
func WithOnProgress(fn func(ProgressEvent)) Option {
	return func(d *Downloader) error {
		d.onProgress = fn
		return nil
	}
}

// WithSkipCached skips downloading resources whose existing destination file
// already matches the manifest size and checksum.
func WithSkipCached(skip bool) Option {
	return func(d *Downloader) error {
		d.skipCached = skip
		return nil
	}
}

// Downloader concurrently downloads, verifies, and atomically writes resources
// from a resourceapi.ResourceSource.
type Downloader struct {
	source         resourceapi.ResourceSource
	maxConcurrency int
	maxRetries     int
	retryBackoff   time.Duration
	skipCached     bool
	onFile         func(FileEvent)
	onProgress     func(ProgressEvent)
}

// New creates a Downloader backed by source with the given concurrency limit.
// It fails immediately if source is nil or maxConcurrency <= 0.
func New(source resourceapi.ResourceSource, maxConcurrency int, opts ...Option) (*Downloader, error) {
	if source == nil {
		return nil, ErrNilSource
	}
	if maxConcurrency <= 0 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidConcurrency, maxConcurrency)
	}

	d := &Downloader{
		source:         source,
		maxConcurrency: maxConcurrency,
		maxRetries:     DefaultMaxRetries,
		retryBackoff:   DefaultRetryBackoff,
	}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(d); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Download downloads all resources concurrently into outputDir using os.Root-confined
// atomic writes, streaming checksum verification, and automatic retries on transient errors.
func (d *Downloader) Download(ctx context.Context, resources []resourceapi.Resource, outputDir string) error {
	if d.source == nil {
		return ErrNilSource
	}
	if d.maxConcurrency <= 0 {
		return fmt.Errorf("%w: got %d", ErrInvalidConcurrency, d.maxConcurrency)
	}
	if len(resources) == 0 {
		return nil
	}

	tracker := atomicfile.NewCollisionTracker(len(resources))
	for _, res := range resources {
		cleanPath, pathErr := atomicfile.ValidateRelativePath(res.Path)
		if pathErr != nil {
			return fmt.Errorf("validate resource path %q: %w", res.Path, pathErr)
		}
		if colErr := tracker.Add(cleanPath, res.Path); colErr != nil {
			return fmt.Errorf("validate resource destinations: %w", colErr)
		}
	}

	root, err := atomicfile.OpenRoot(outputDir)
	if err != nil {
		return fmt.Errorf("open output directory %q: %w", outputDir, err)
	}
	defer root.Close()

	g, groupCtx := errgroup.WithContext(ctx)
	g.SetLimit(d.maxConcurrency)
	for _, res := range resources {
		g.Go(func() error {
			return d.processResource(groupCtx, root, res)
		})
	}

	if waitErr := g.Wait(); waitErr != nil {
		return fmt.Errorf("download resources: %w", waitErr)
	}
	return nil
}

func (d *Downloader) processResource(ctx context.Context, root *os.Root, res resourceapi.Resource) error {
	if err := ctx.Err(); err != nil {
		d.emitFile(FileEvent{Resource: res, Status: FileStatusFailed, Err: err})
		return fmt.Errorf("download %s: %w", res.Path, err)
	}

	if d.skipCached && isCachedInRoot(root, res) {
		logging.FromContext(ctx).DebugContext(ctx, "resource cached, skipping", "path", res.Path)
		d.emitFile(FileEvent{Resource: res, Status: FileStatusSkipped, Bytes: res.Size})
		return nil
	}

	var lastErr error
	var lastBytes int64
	attempts := 0

	for attempt := 1; ; attempt++ {
		if attempt > 1 {
			if waitErr := waitRetryBackoff(ctx, d.retryBackoff, attempt-1); waitErr != nil {
				d.emitFile(FileEvent{
					Resource: res,
					Status:   FileStatusFailed,
					Bytes:    lastBytes,
					Attempts: attempts,
					Err:      waitErr,
				})
				return fmt.Errorf("download %s: %w", res.Path, waitErr)
			}
		}

		attempts = attempt
		written, err := d.downloadAttempt(ctx, root, res)
		lastBytes = written
		if err == nil {
			logging.FromContext(ctx).DebugContext(
				ctx,
				"wrote resource",
				"path", res.Path,
				"bytes", written,
				"attempts", attempts,
			)
			d.emitFile(FileEvent{
				Resource: res,
				Status:   FileStatusDownloaded,
				Bytes:    written,
				Attempts: attempts,
			})
			return nil
		}

		lastErr = err
		if !isRetryableError(ctx, err) || attempt-1 >= d.maxRetries {
			break
		}
		logging.FromContext(ctx).DebugContext(
			ctx,
			"retrying resource download",
			"path", res.Path,
			"attempt", attempt,
			"err", err,
		)
	}

	d.emitFile(FileEvent{
		Resource: res,
		Status:   FileStatusFailed,
		Bytes:    lastBytes,
		Attempts: attempts,
		Err:      lastErr,
	})
	return lastErr
}

func (d *Downloader) downloadAttempt(ctx context.Context, root *os.Root, res resourceapi.Resource) (int64, error) {
	var hasher hash.Hash
	if res.Hash != "" {
		h, hashErr := res.HashAlgorithm.NewHash()
		if hashErr != nil {
			return 0, fmt.Errorf("init %s hasher for %s: %w", res.HashAlgorithm, res.Path, hashErr)
		}
		hasher = h
	}

	reader, contentLength, err := d.source.DownloadResource(ctx, res.Path)
	if err != nil {
		return 0, wrapSourceError(res.Path, err)
	}
	defer reader.Close()

	pending, err := atomicfile.Create(root, res.Path)
	if err != nil {
		return 0, fmt.Errorf("create temp file for %s: %w", res.Path, err)
	}
	defer func() {
		_ = pending.Abort()
	}()

	progressTotal := chooseProgressTotal(contentLength, res.Size)
	d.emitProgress(ProgressEvent{Path: res.Path, Written: 0, Total: progressTotal})

	written, err := d.streamAndVerify(ctx, attemptSpec{
		res:           res,
		contentLength: contentLength,
		progressTotal: progressTotal,
		pending:       pending,
		hasher:        hasher,
		src:           reader,
	})
	d.emitFinalProgress(res.Path, written, progressTotal, err)
	return written, err
}

type attemptSpec struct {
	res           resourceapi.Resource
	contentLength int64
	progressTotal int64
	pending       *atomicfile.Pending
	hasher        hash.Hash
	src           io.Reader
}

func (d *Downloader) streamAndVerify(ctx context.Context, spec attemptSpec) (int64, error) {
	written, err := d.streamToPending(ctx, streamSpec{
		path:          spec.res.Path,
		progressTotal: spec.progressTotal,
		dst:           spec.pending.File(),
		hasher:        spec.hasher,
		src:           spec.src,
	})
	if err != nil {
		return written, err
	}
	if verifyErr := verifyDownload(spec.res, spec.contentLength, written, spec.hasher); verifyErr != nil {
		return written, verifyErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return written, fmt.Errorf("commit resource %s: %w", spec.res.Path, ctxErr)
	}
	if commitErr := spec.pending.Commit(); commitErr != nil {
		return written, fmt.Errorf("commit resource %s: %w", spec.res.Path, commitErr)
	}
	return written, nil
}

func (d *Downloader) emitFinalProgress(path string, written, progressTotal int64, err error) {
	total := progressTotal
	if err == nil && total <= 0 {
		total = written
	}
	d.emitProgress(ProgressEvent{
		Path:    path,
		Written: written,
		Total:   total,
		Done:    true,
		Err:     err,
	})
}

type streamSpec struct {
	path          string
	progressTotal int64
	dst           io.Writer
	hasher        hash.Hash
	src           io.Reader
}

func (d *Downloader) streamToPending(ctx context.Context, spec streamSpec) (int64, error) {
	buf := make([]byte, copyBufferSize)
	var written int64

	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return written, fmt.Errorf("write resource %s: %w", spec.path, ctxErr)
		}

		n, readErr := spec.src.Read(buf)
		if n > 0 {
			nw, writeErr := writeStreamChunk(spec, buf[:n])
			written += int64(nw)
			if writeErr != nil {
				return written, writeErr
			}
			d.emitProgress(ProgressEvent{
				Path:    spec.path,
				Written: written,
				Total:   spec.progressTotal,
			})
		}

		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return written, nil
		}
		return written, classifyReadError(ctx, spec.path, readErr)
	}
}

func writeStreamChunk(spec streamSpec, chunk []byte) (int, error) {
	nw, err := spec.dst.Write(chunk)
	if err != nil {
		return nw, fmt.Errorf("write resource %s: %w", spec.path, err)
	}
	if nw != len(chunk) {
		return nw, fmt.Errorf("write resource %s: %w", spec.path, io.ErrShortWrite)
	}
	if spec.hasher != nil {
		_, _ = spec.hasher.Write(chunk)
	}
	return nw, nil
}

func classifyReadError(ctx context.Context, path string, err error) error {
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return fmt.Errorf("read resource %s: %w", path, err)
	}
	return &transientError{err: fmt.Errorf("read resource %s: %w", path, err)}
}

func verifyDownload(res resourceapi.Resource, contentLength, written int64, hasher hash.Hash) error {
	if err := checkExpectedSize(res.Path, contentLength, written); err != nil {
		return err
	}
	if err := checkExpectedSize(res.Path, res.Size, written); err != nil {
		return err
	}
	if hasher != nil {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !res.VerifyHash(actual) {
			return &transientError{
				err: fmt.Errorf(
					"%w for %s (%s): got %s, expected %s",
					ErrHashMismatch,
					res.Path,
					res.HashAlgorithm,
					actual,
					res.Hash,
				),
			}
		}
	}
	return nil
}

func checkExpectedSize(path string, expected, written int64) error {
	if expected <= 0 || written == expected {
		return nil
	}
	if written < expected {
		return &transientError{
			err: fmt.Errorf(
				"write resource %s: wrote %d of %d bytes: %w",
				path,
				written,
				expected,
				io.ErrUnexpectedEOF,
			),
		}
	}
	return &transientError{
		err: fmt.Errorf(
			"write resource %s: wrote %d bytes, expected %d: %w",
			path,
			written,
			expected,
			ErrSizeMismatch,
		),
	}
}

func isCachedInRoot(root *os.Root, res resourceapi.Resource) bool {
	if !res.HasHash() {
		return false
	}
	info, err := root.Stat(res.Path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if res.Size > 0 && info.Size() != res.Size {
		return false
	}
	f, err := root.Open(res.Path)
	if err != nil {
		return false
	}
	defer f.Close()

	actual, err := res.HashAlgorithm.ComputeReader(f)
	if err != nil {
		return false
	}
	return res.VerifyHash(actual)
}

func (d *Downloader) emitFile(ev FileEvent) {
	if d.onFile != nil {
		d.onFile(ev)
	}
}

func (d *Downloader) emitProgress(ev ProgressEvent) {
	if d.onProgress != nil {
		d.onProgress(ev)
	}
}

func chooseProgressTotal(contentLength, manifestSize int64) int64 {
	if contentLength > 0 {
		return contentLength
	}
	if manifestSize > 0 {
		return manifestSize
	}
	return -1
}

type transientError struct {
	err error
}

func (e *transientError) Error() string {
	return e.err.Error()
}

func (e *transientError) Unwrap() error {
	return e.err
}

func wrapSourceError(path string, err error) error {
	wrapped := fmt.Errorf("get resource %s: %w", path, err)
	if errors.Is(err, context.Canceled) || errors.Is(err, resourceapi.ErrResourceNotFound) {
		return wrapped
	}
	var httpErr *resourceapi.HTTPStatusError
	if errors.As(err, &httpErr) {
		if httpErr.Retryable() {
			return &transientError{err: wrapped}
		}
		return wrapped
	}
	return &transientError{err: wrapped}
}

func isRetryableError(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, resourceapi.ErrResourceNotFound) {
		return false
	}
	if errors.Is(err, atomicfile.ErrUnsafePath) ||
		errors.Is(err, atomicfile.ErrTargetIsDirectory) ||
		errors.Is(err, atomicfile.ErrDestinationCollision) ||
		errors.Is(err, resourceapi.ErrUnsupportedHashAlgorithm) {
		return false
	}
	var httpErr *resourceapi.HTTPStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Retryable()
	}
	var te *transientError
	return errors.As(err, &te)
}

func waitRetryBackoff(ctx context.Context, base time.Duration, retryNum int) error {
	if base <= 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("retry canceled: %w", err)
		}
		return nil
	}

	delay := base
	for range retryNum - 1 {
		if delay >= maxRetryBackoff/2 {
			delay = maxRetryBackoff
			break
		}
		delay *= 2
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("retry canceled: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
