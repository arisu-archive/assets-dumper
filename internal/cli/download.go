package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbauerster/mpb/v8"
	"github.com/vbauerster/mpb/v8/decor"

	"github.com/arisu-archive/assets-dumper/pkg/downloader"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
)

const (
	defaultDownloadConcurrency = 10
	progressBarWidth           = 64
	progressRefreshRate        = 100 * time.Millisecond
)

type downloadOptions struct {
	server         string
	output         string
	filter         string
	version        string
	patchVersion   string
	maxConcurrency int
}

func (a *app) newDownloadCommand() *cobra.Command {
	var opts downloadOptions

	cmd := &cobra.Command{
		Aliases: []string{"d", "dl"},
		Use:     "download",
		Short:   "Download assets from a server",
		Example: "assets-dumper download --server global --output ./output --filter '**/*.png'",
		Args:    cobra.NoArgs,
		RunE: a.runTimed("download", func(cobraCmd *cobra.Command, _ []string) error {
			return a.runDownload(cobraCmd, opts)
		}),
	}

	cmd.Flags().StringVarP(&opts.server, "server", "s", "", "server to download from (global|gl|japan|jp)")
	cmd.Flags().StringVarP(&opts.output, "output", "o", "", "directory to download assets into")
	cmd.Flags().StringVarP(&opts.filter, "filter", "f", "**", "doublestar glob filter for asset paths")
	cmd.Flags().StringVar(&opts.version, "version", "", "game version to download (must be paired with --patch)")
	cmd.Flags().StringVar(&opts.patchVersion, "patch", "", "patch version to download (must be paired with --version)")
	cmd.Flags().IntVarP(
		&opts.maxConcurrency,
		"max-concurrency",
		"c",
		defaultDownloadConcurrency,
		"maximum number of concurrent downloads",
	)
	markRequiredFlags(cmd, "server", "output")
	cmd.MarkFlagsRequiredTogether("version", "patch")

	return cmd
}

func (a *app) runDownload(cmd *cobra.Command, opts downloadOptions) error {
	ctx := cmd.Context()
	if opts.maxConcurrency <= 0 {
		return fmt.Errorf("%w: got %d", downloader.ErrInvalidConcurrency, opts.maxConcurrency)
	}

	server := resourceapi.GetServer(opts.server)
	if !server.IsValid() {
		return fmt.Errorf("%w: %s", ErrInvalidServer, opts.server)
	}

	client, err := a.newClient(server)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}

	rel, err := client.Resolve(ctx, resourceapi.Target{
		Version:      opts.version,
		PatchVersion: opts.patchVersion,
	})
	if err != nil {
		return fmt.Errorf("resolve release: %w", err)
	}

	rawFiles, err := rel.ListResources(ctx, opts.filter)
	if err != nil {
		return fmt.Errorf("list resources: %w", err)
	}
	if len(rawFiles) == 0 {
		a.logger.DebugContext(ctx, "no resources to download")
		return nil
	}

	files := make([]resourceapi.Resource, len(rawFiles))
	for i, res := range rawFiles {
		res.Path = strings.ReplaceAll(res.Path, `\`, "/")
		files[i] = res
	}

	tracker := newProgressTracker(cmd.ErrOrStderr())
	dl, err := downloader.New(
		rel,
		opts.maxConcurrency,
		downloader.WithSkipCached(true),
		downloader.WithOnProgress(tracker.onProgress),
		downloader.WithOnFile(func(ev downloader.FileEvent) {
			a.onDownloadFile(ctx, ev)
		}),
	)
	if err != nil {
		tracker.close(true)
		return fmt.Errorf("create downloader: %w", err)
	}

	dlErr := dl.Download(ctx, files, opts.output)
	tracker.close(dlErr != nil)
	if dlErr != nil {
		return fmt.Errorf("download resources: %w", dlErr)
	}
	return nil
}

func (a *app) onDownloadFile(ctx context.Context, ev downloader.FileEvent) {
	switch ev.Status {
	case downloader.FileStatusSkipped:
		a.logger.DebugContext(ctx, "resource cached, skipping", "path", ev.Resource.Path)
	case downloader.FileStatusDownloaded:
		a.logger.DebugContext(
			ctx,
			"downloaded resource",
			"path", ev.Resource.Path,
			"bytes", ev.Bytes,
			"attempts", ev.Attempts,
		)
	case downloader.FileStatusFailed:
		a.logger.DebugContext(
			ctx,
			"failed resource download",
			"path", ev.Resource.Path,
			"attempts", ev.Attempts,
			"error", ev.Err,
		)
	default:
		a.logger.DebugContext(ctx, "resource download status", "path", ev.Resource.Path, "status", ev.Status)
	}
}

type barState struct {
	bar   *mpb.Bar
	total int64
}

type progressTracker struct {
	progress *mpb.Progress
	mu       sync.Mutex
	closed   bool
	bars     map[string]*barState
}

func newProgressTracker(errOut io.Writer) *progressTracker {
	return newProgressTrackerWithOptions(errOut)
}

func newProgressTrackerWithOptions(errOut io.Writer, extraOpts ...mpb.ContainerOption) *progressTracker {
	opts := make([]mpb.ContainerOption, 0, 3+len(extraOpts))
	opts = append(
		opts,
		mpb.WithOutput(errOut),
		mpb.WithWidth(progressBarWidth),
		mpb.WithRefreshRate(progressRefreshRate),
	)
	opts = append(opts, extraOpts...)
	p := mpb.New(opts...)
	return &progressTracker{
		progress: p,
		bars:     make(map[string]*barState),
	}
}

func (t *progressTracker) onProgress(ev downloader.ProgressEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.closed {
		return
	}

	state, exists := t.bars[ev.Path]
	if !exists {
		if ev.Done && ev.Err != nil {
			return
		}
		// Start with total=0 so mpb stays in dynamic-total mode; keep known totals
		// below completion and guard decorators on !Aborted so Abort(true) never renders "Completed:".
		bar := t.progress.AddBar(
			0,
			mpb.BarFillerClearOnComplete(),
			mpb.PrependDecorators(
				decor.OnAbort(
					decor.OnComplete(
						decor.Name(fmt.Sprintf("Downloading: %s", ev.Path), decor.WC{C: decor.DindentRight}),
						fmt.Sprintf("Completed: %s", ev.Path),
					),
					"",
				),
				decor.OnAbort(
					decor.OnComplete(decor.AverageETA(decor.ET_STYLE_GO), ""),
					"",
				),
			),
			mpb.AppendDecorators(byteCounterDecorator()),
		)
		state = &barState{bar: bar}
		t.bars[ev.Path] = state
	}

	if ev.Done {
		delete(t.bars, ev.Path)
		if ev.Err != nil {
			state.bar.Abort(true)
			return
		}
		finalTotal := max(ev.Written, ev.Total)
		if finalTotal < 0 {
			finalTotal = 0
		}
		state.bar.SetCurrent(ev.Written)
		state.bar.SetTotal(finalTotal, true)
		return
	}

	t.updateInFlightBar(state, ev)
}

func byteCounterDecorator() decor.Decorator {
	return decor.Any(func(s decor.Statistics) string {
		if s.Total <= 0 && (!s.Completed || s.Aborted) {
			return fmt.Sprintf("% .2f", decor.SizeB1024(s.Current))
		}
		return fmt.Sprintf("% .2f / % .2f", decor.SizeB1024(s.Current), decor.SizeB1024(s.Total))
	})
}

func (*progressTracker) updateInFlightBar(state *barState, ev downloader.ProgressEvent) {
	inFlightCurrent := max(ev.Written, 0)
	inFlightTotal := max(ev.Total, 0)
	if inFlightTotal > 0 && inFlightCurrent >= inFlightTotal {
		inFlightCurrent = inFlightTotal - 1
	}

	if inFlightTotal != state.total {
		state.bar.SetTotal(inFlightTotal, false)
		state.total = inFlightTotal
	}
	state.bar.SetCurrent(inFlightCurrent)
}

func (t *progressTracker) close(hadErr bool) {
	t.mu.Lock()
	t.closed = true
	for path, state := range t.bars {
		state.bar.Abort(true)
		delete(t.bars, path)
	}
	t.mu.Unlock()

	if hadErr {
		t.progress.Shutdown()
		return
	}
	t.progress.Wait()
}
