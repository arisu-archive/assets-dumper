package downloader

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/vbauerster/mpb/v8"
	"github.com/vbauerster/mpb/v8/decor"
	"golang.org/x/sync/errgroup"

	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

// Downloader is a struct that contains a client and a max concurrency.
type Downloader struct {
	client         resourceapi.Client
	maxConcurrency int
}

// New creates a new Downloader.
func New(client resourceapi.Client, maxConcurrency int) *Downloader {
	return &Downloader{
		client:         client,
		maxConcurrency: maxConcurrency,
	}
}

// DownloadAll downloads all resources in parallel.
func (d *Downloader) DownloadAll(ctx context.Context, files []string, outputDir string) error {
	p := mpb.New(
		mpb.WithWidth(64),
		mpb.WithRefreshRate(100*time.Millisecond),
	)

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(d.maxConcurrency)
	for _, normalizedPath := range files {
		g.Go(func() error {
			return d.download(ctx, normalizedPath, outputDir, p)
		})
	}

	if err := g.Wait(); err != nil {
		return fmt.Errorf("failed to download resources: %w", err)
	}
	return nil
}

// download downloads a resource and writes it atomically to the output directory.
func (d *Downloader) download(ctx context.Context, resourcePath, outputDir string, p *mpb.Progress) error {
	fullPath := filepath.Join(outputDir, resourcePath)

	reader, size, err := d.client.DownloadResource(ctx, resourcePath)
	if err != nil {
		return fmt.Errorf("failed to get resource %s: %w", resourcePath, err)
	}
	defer reader.Close()

	dir := filepath.Dir(fullPath)
	if makeErr := os.MkdirAll(dir, 0o755); makeErr != nil {
		return fmt.Errorf("failed to create directory for %s: %w", resourcePath, makeErr)
	}

	if info, statErr := os.Stat(fullPath); statErr == nil && info.IsDir() {
		return fmt.Errorf("failed to create file %s: target is a directory", fullPath)
	}

	bar := createProgressBar(p, resourcePath, size)
	written, writeErr := writeFileAtomically(fullPath, resourcePath, bar.ProxyReader(reader), size)
	if writeErr != nil {
		bar.Abort(true)
		return writeErr
	}

	if size <= 0 {
		bar.SetTotal(written, true)
	}
	bar.Wait()
	slog.DebugContext(ctx, "wrote resource", "path", fullPath)
	return nil
}

func writeFileAtomically(fullPath, resourcePath string, reader io.Reader, expectedSize int64) (int64, error) {
	tmpFile, err := os.CreateTemp(filepath.Dir(fullPath), ".download-*.tmp")
	if err != nil {
		return 0, fmt.Errorf("failed to create file %s: %w", fullPath, err)
	}
	tmpPath := tmpFile.Name()
	closed := false
	committed := false
	defer func() {
		if !closed {
			_ = tmpFile.Close()
		}
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	written, copyErr := io.Copy(tmpFile, reader)
	if copyErr != nil {
		return written, fmt.Errorf("failed to write resource %s: %w", resourcePath, copyErr)
	}
	if expectedSize > 0 && written != expectedSize {
		if written < expectedSize {
			return written, fmt.Errorf(
				"failed to write resource %s: wrote %d of %d bytes: %w",
				resourcePath,
				written,
				expectedSize,
				io.ErrUnexpectedEOF,
			)
		}
		return written, fmt.Errorf(
			"failed to write resource %s: wrote %d bytes, expected %d",
			resourcePath,
			written,
			expectedSize,
		)
	}

	closed = true
	if closeErr := tmpFile.Close(); closeErr != nil {
		return written, fmt.Errorf("failed to close temp file for %s: %w", resourcePath, closeErr)
	}

	if renameErr := os.Rename(tmpPath, fullPath); renameErr != nil {
		return written, fmt.Errorf("failed to commit resource %s: %w", fullPath, renameErr)
	}
	committed = true
	return written, nil
}

// createProgressBar creates a progress bar for a resource download.
func createProgressBar(p *mpb.Progress, resourcePath string, size int64) *mpb.Bar {
	return p.AddBar(size,
		mpb.BarFillerClearOnComplete(),
		mpb.PrependDecorators(
			decor.OnComplete(
				decor.Name(fmt.Sprintf("Downloading: %s", resourcePath), decor.WC{C: decor.DindentRight}),
				fmt.Sprintf("Completed: %s", resourcePath),
			),
			decor.OnComplete(
				decor.AverageETA(decor.ET_STYLE_GO),
				"",
			),
		),
		mpb.AppendDecorators(
			decor.CountersKibiByte("% .2f / % .2f"),
		),
	)
}
